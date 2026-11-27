// Package web is the browser front end.
//
// It works like the live view: one worker goroutine owns the device (the
// protocol is half-duplex and has no request ids), polls the small STATE
// reply, and fetches a capture only when the capture generation moves. Any
// number of pages watch it over Server-Sent Events, and send writes as small
// JSON requests that the worker runs between polls. Every write is answered
// with the device's state read back, so the page shows what the instrument
// did, not what was asked.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/s00500/openscope-cli/internal/broker"
	"github.com/s00500/openscope-cli/internal/device"
	"github.com/s00500/openscope-cli/internal/params"
	"github.com/s00500/openscope-cli/internal/proto"
)

//go:embed static
var staticFiles embed.FS

// Instrument is what the server needs from an open OpenScope (Device in
// production, a fake in tests).
type Instrument interface {
	device.Scope
	// ScreenPNG captures the LCD as a PNG, each pixel scale x scale, with a
	// note on how it was taken.
	ScreenPNG(scale int) ([]byte, string, error)
}

// Options for the server.
type Options struct {
	// Open opens the device. The server calls it until it succeeds, so the
	// page can be up before the scope is plugged in.
	Open func() (Instrument, error)
	// PollInterval is the STATE poll period (default 60 ms).
	PollInterval time.Duration
	// AnyHost answers requests for any host name. Leave it off when listening
	// on loopback: the check keeps DNS-rebinding pages away from the API.
	AnyHost bool
	// Logf reports connection changes (default: silent).
	Logf func(format string, args ...any)
	// Broker, when set, is the socket other openscope commands reach the
	// device through while this server holds it (see package broker).
	Broker net.Listener
	// URL is the page's address, told to those commands.
	URL string
}

// Server is the web UI for one device.
type Server struct {
	opt  Options
	hub  *hub
	sess *session
	wake chan struct{}
	mux  *http.ServeMux

	lastLink string       // worker only
	port     atomic.Value // string: the device node in use, "" while none is open
}

// New builds a server. Run its worker with Run, or use Serve for both.
func New(opt Options) *Server {
	if opt.PollInterval <= 0 {
		opt.PollInterval = 60 * time.Millisecond
	}
	if opt.Logf == nil {
		opt.Logf = func(string, ...any) {}
	}
	s := &Server{opt: opt, hub: newHub(), sess: newSession(), wake: make(chan struct{}, 1), mux: http.NewServeMux()}
	s.hub.publish("hello", newHello(), true)
	s.hub.publish("link", linkView{Error: "connecting"}, true)

	static, _ := fs.Sub(staticFiles, "static")
	files := http.FileServerFS(static)
	s.mux.Handle("GET /", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	}))
	s.mux.HandleFunc("GET /api/events", s.handleEvents)
	s.mux.HandleFunc("POST /api/set", s.handleSet)
	s.mux.HandleFunc("POST /api/action", s.handleAction)
	s.mux.HandleFunc("POST /api/press", s.handlePress)
	s.mux.HandleFunc("POST /api/screenshot", s.handleScreenshot)
	return s
}

// Handler is the HTTP side: the page, its event stream and the API.
func (s *Server) Handler() http.Handler { return s.guard(s.mux) }

// Serve runs the worker and serves HTTP on ln until ctx ends.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// Request contexts end with ctx, so open event streams close on
		// shutdown instead of holding it up.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	worker := make(chan struct{})
	go func() {
		defer close(worker)
		s.Run(ctx)
	}()
	brokered := make(chan struct{})
	go func() {
		defer close(brokered)
		if s.opt.Broker != nil {
			if err := broker.Serve(ctx, s.opt.Broker, s, "web", s.opt.URL); err != nil {
				s.opt.Logf("broker: %v", err)
			}
		}
	}()
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()

	var err error
	select {
	case <-ctx.Done():
	case err = <-served:
	}
	cancel()
	sctx, scancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer scancel()
	_ = srv.Shutdown(sctx)
	<-brokered
	<-worker
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

// Do runs a call from another openscope process on the worker, between
// the page's requests and polls (broker.Host).
func (s *Server) Do(ctx context.Context, fn func(device.Scope) error) error {
	c := broker.NewCall(fn)
	if err := s.sess.push(&op{kind: opCall, call: c}); err != nil {
		return err
	}
	s.kick()
	return c.Wait(ctx)
}

// Note shows a write another openscope process made: the state it read
// back at once, and a result line tagged "cli:" (broker.Host). It runs on
// the worker.
func (s *Server) Note(w broker.Write) {
	if w.State != nil {
		s.sess.setState(*w.State)
		s.publishState()
	}
	s.sess.mu.Lock()
	mode := s.sess.st.Int(proto.KeyMode, -1)
	s.sess.mu.Unlock()
	s.result(w.Err == nil, "cli: "+noteText(w, mode))
}

// noteText says what a CLI write did, in the words the page uses for its
// own writes. mode is the device's mode as last read.
func noteText(w broker.Write, mode int) string {
	switch w.Kind {
	case "param":
		p, ok := params.ByKey(w.Key)
		switch {
		case !ok:
		case w.Err != nil:
			return writeError(p, mode, w.Err)
		case w.State != nil:
			return describe(*w.State, p, w.Value)
		}
	case "mode":
		if w.Err == nil && w.State != nil {
			return "device in " + proto.ModeName(w.State.Int(proto.KeyMode, -1)) + " mode"
		}
	}
	return w.String()
}

// Port is the device node in use, "" while none is open (broker.Host).
func (s *Server) Port() string {
	p, _ := s.port.Load().(string)
	return p
}

// kick wakes the worker early (a request is queued, or a page connected).
func (s *Server) kick() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// guard refuses requests a page on another site could make through the
// user's browser: a foreign Host (DNS rebinding) when listening on loopback,
// and any cross-origin or non-JSON write. A JSON body cannot be sent cross
// origin without a CORS preflight, which this server never grants.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' blob: data:; frame-ancestors 'none'")
		if !s.opt.AnyHost && !loopbackHost(r.Host) {
			jsonError(w, http.StatusForbidden, "this server answers only to localhost; start it with --addr to serve other names")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if o := r.Header.Get("Origin"); o != "" && !sameOrigin(o, r.Host) {
				jsonError(w, http.StatusForbidden, "cross-origin request refused")
				return
			}
			if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
				jsonError(w, http.StatusUnsupportedMediaType, "send JSON (Content-Type: application/json)")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func loopbackHost(hostport string) bool {
	h := hostport
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		h = host
	}
	h = strings.Trim(h, "[]")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func sameOrigin(origin, host string) bool {
	u, err := url.Parse(origin)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && strings.EqualFold(u.Host, host)
}

func jsonError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		jsonError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return false
	}
	return true
}

// handleEvents streams the device to one page: the kept events first, then
// everything as it happens.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		jsonError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	ch, replay := s.hub.join()
	defer s.hub.leave(ch)
	s.kick()

	if _, err := io.WriteString(w, "retry: 1000\n\n"); err != nil {
		return
	}
	for _, m := range replay {
		if _, err := w.Write(m); err != nil {
			return
		}
	}
	fl.Flush()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case m, ok := <-ch:
			if !ok {
				return // fell behind: the page reconnects and replays
			}
			if _, err := w.Write(m); err != nil {
				return
			}
			fl.Flush()
		case <-ping.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			fl.Flush()
		}
	}
}

type setRequest struct {
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
	Step  int             `json:"step"`
}

// rawText accepts a JSON string, number or bool as the text a user would
// type on the command line.
func rawText(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", errors.New("missing value")
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil
	}
	return string(raw), nil
}

// handleSet queues a write: {"name": "sg.freq", "value": "1k"} sets a value
// (parsed like `openscope set`), {"name": "timebase", "step": 1} moves it from
// where it is heading. {"name": "mode", "value": "meter"} switches mode.
func (s *Server) handleSet(w http.ResponseWriter, r *http.Request) {
	var req setRequest
	if !decode(w, r, &req) {
		return
	}
	if strings.EqualFold(strings.TrimSpace(req.Name), "mode") {
		text, err := rawText(req.Value)
		var m byte
		if err == nil {
			m, err = proto.ModeByName(text)
		}
		if err != nil {
			jsonError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := s.sess.push(&op{kind: opMode, arg: m}); err != nil {
			jsonError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		s.kick()
		writeJSON(w, http.StatusOK, map[string]string{"name": "mode", "target": proto.ModeName(int(m))})
		return
	}

	p, ok := params.Find(req.Name)
	switch {
	case !ok:
		jsonError(w, http.StatusBadRequest, fmt.Sprintf("unknown setting %q", req.Name))
		return
	case !p.Writable():
		jsonError(w, http.StatusBadRequest, p.Name+" is read-only")
		return
	}
	var target float64
	var err error
	if req.Step != 0 {
		target, err = s.sess.step(p, req.Step)
	} else {
		var text string
		if text, err = rawText(req.Value); err == nil {
			if target, err = p.Parse(text); err == nil {
				err = s.sess.set(p.Key, target)
			}
		}
	}
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, errBusy) {
			code = http.StatusServiceUnavailable
		}
		jsonError(w, code, err.Error())
		return
	}
	s.publishState()
	s.kick()
	writeJSON(w, http.StatusOK, map[string]string{"name": p.Name, "target": p.Format(asValue(p, target))})
}

var actions = map[string]byte{"meter-reset": proto.ActMeterReset, "save": proto.ActSettingsSave}

func (s *Server) handleAction(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
	}
	if !decode(w, r, &req) {
		return
	}
	a, ok := actions[strings.ToLower(req.Action)]
	if !ok {
		jsonError(w, http.StatusBadRequest, fmt.Sprintf("unknown action %q: meter-reset or save", req.Action))
		return
	}
	s.queue(w, &op{kind: opAction, arg: a})
}

func (s *Server) handlePress(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Button string `json:"button"`
	}
	if !decode(w, r, &req) {
		return
	}
	id, err := proto.ButtonID(req.Button)
	if err == nil && id == proto.Buttons["POWER"] {
		err = errors.New("POWER is not injectable (its handler reads the pin directly for the 3 s hold)")
	}
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.queue(w, &op{kind: opPress, arg: id})
}

func (s *Server) queue(w http.ResponseWriter, o *op) {
	if err := s.sess.push(o); err != nil {
		jsonError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	s.kick()
	writeJSON(w, http.StatusOK, map[string]bool{"queued": true})
}

// handleScreenshot answers with the LCD as a PNG once the worker has taken
// it. On a running scope that can mean pausing RUN for a moment.
func (s *Server) handleScreenshot(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Scale int `json:"scale"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Scale < 1 || req.Scale > 4 {
		req.Scale = 2
	}
	o := &op{kind: opShot, scale: req.Scale, done: make(chan shotResult, 1)}
	if err := s.sess.push(o); err != nil {
		jsonError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	s.kick()
	select {
	case res := <-o.done:
		if res.err != nil {
			jsonError(w, http.StatusBadGateway, "screenshot: "+res.err.Error())
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "no-store")
		if res.note != "" {
			w.Header().Set("X-Openscope-Note", res.note)
		}
		_, _ = w.Write(res.png)
	case <-r.Context().Done():
	case <-time.After(60 * time.Second):
		jsonError(w, http.StatusGatewayTimeout, "screenshot: the device did not finish within 60 s")
	}
}

// publishState sends the state and the pending targets. It holds the session
// lock while publishing, so two snapshots can never reach a page out of
// order.
func (s *Server) publishState() {
	s.sess.mu.Lock()
	defer s.sess.mu.Unlock()
	if s.sess.has {
		s.hub.publish("state", newState(s.sess.st, s.sess.want), true)
	}
}

func (s *Server) result(ok bool, msg string) {
	s.hub.publish("result", resultView{ok, msg}, false)
}

func (s *Server) noWave(reason string) {
	s.hub.publish("nowave", noWaveView{reason}, true)
}
