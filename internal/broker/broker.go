// Package broker lets several openscope processes share one scope.
//
// The serial port is opened exclusively (the protocol has no request ids, so
// a second reader would steal replies). Whichever process holds it for a long
// time, `openscope web` or `openscope live`, also listens on a private Unix
// socket. Every other openscope command finds that socket and sends its
// device calls there; the owner runs them on the goroutine that owns the
// port, between its own polls, so nothing ever interleaves on the wire.
//
// The socket is HTTP with small JSON bodies, one POST per device call. It
// lives in the user's cache directory (or $OPENSCOPE_SOCKET), in a 0700
// directory with the socket itself 0600: only this user can reach it.
package broker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/s00500/openscope-cli/internal/device"
	"github.com/s00500/openscope-cli/internal/link"
	"github.com/s00500/openscope-cli/internal/params"
	"github.com/s00500/openscope-cli/internal/proto"
)

// SocketEnv overrides the socket path.
const SocketEnv = "OPENSCOPE_SOCKET"

// SocketPath is where the owner listens: $OPENSCOPE_SOCKET, else
// <user cache dir>/openscope/openscope.sock.
func SocketPath() string {
	if p := os.Getenv(SocketEnv); p != "" {
		return p
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "openscope", "openscope.sock")
}

// Hello describes the process holding the scope.
type Hello struct {
	Owner string `json:"owner"`          // "web" or "live"
	PID   int    `json:"pid"`            // its process id
	Port  string `json:"port,omitempty"` // the device node, "" while none is open
	URL   string `json:"url,omitempty"`  // the web UI, for a web owner
}

func (h Hello) String() string {
	s := fmt.Sprintf("openscope %s (pid %d", h.Owner, h.PID)
	if h.URL != "" {
		s += ", " + h.URL
	}
	return s + ")"
}

// RunningError is Listen finding another owner already serving.
type RunningError struct{ Hello Hello }

func (e *RunningError) Error() string {
	return e.Hello.String() + " already holds the scope; other openscope commands use it automatically"
}

// Listen opens the owner's socket. If another owner answers on it, it
// returns a *RunningError. A socket file left behind by an owner that died
// is replaced.
func Listen() (net.Listener, error) {
	path := SocketPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("socket directory: %w", err)
	}
	if h, err := probe(path, time.Second); err == nil {
		return nil, &RunningError{h}
	}
	switch fi, err := os.Lstat(path); {
	case err == nil && fi.Mode()&fs.ModeSocket == 0:
		return nil, fmt.Errorf("%s exists and is not a socket (set %s to use another path)", path, SocketEnv)
	case err == nil:
		_ = os.Remove(path) // nobody answered: a dead owner's socket
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, fmt.Errorf("listening on %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// Host is the owner of the device as the broker sees it.
type Host interface {
	// Do runs fn on the goroutine that owns the device, between its own
	// requests. It returns fn's error, or why fn never ran. When ctx ends
	// before fn starts, fn never runs; once fn has started, Do waits for it
	// (a request on the wire cannot be called back).
	Do(ctx context.Context, fn func(device.Scope) error) error
	// Note reports a write a client made, for the owner to show. It is
	// called inside Do's fn, on the device goroutine, so it is ordered with
	// the owner's own polls.
	Note(w Write)
	// Port is the device node in use, "" while none is open.
	Port() string
}

// Write is one write a client made.
type Write struct {
	Kind  string  // "mode", "param", "action", "press" or "shell"
	Key   byte    // param
	Value float64 // param: the value asked for
	Arg   byte    // mode, action, press
	Line  string  // shell
	// State is the device's state read back after the write, when the
	// write answers with one.
	State *proto.State
	Err   error
}

// String is the write in one line, as a log or status line shows it.
func (w Write) String() string {
	var s string
	switch w.Kind {
	case "mode":
		s = "mode " + proto.ModeName(int(w.Arg))
		if w.State != nil {
			s = "mode " + proto.ModeName(w.State.Int(proto.KeyMode, -1))
		}
	case "param":
		p, ok := params.ByKey(w.Key)
		if !ok {
			s = fmt.Sprintf("set 0x%02X", w.Key)
			break
		}
		s = "set " + p.Name
		if w.State != nil {
			if v, ok := w.State.Get(w.Key); ok {
				s += " " + p.Format(v)
			}
		}
	case "action":
		s = "action " + actionName(w.Arg)
	case "press":
		s = "press " + buttonName(w.Arg)
	case "shell":
		s = "shell " + w.Line
	default:
		s = w.Kind
	}
	if w.Err != nil {
		s += ": " + w.Err.Error()
	}
	return s
}

func actionName(a byte) string {
	switch a {
	case proto.ActMeterReset:
		return "meter-reset"
	case proto.ActSettingsSave:
		return "save"
	}
	return fmt.Sprintf("0x%02X", a)
}

func buttonName(id byte) string {
	for name, b := range proto.Buttons {
		if b == id {
			return name
		}
	}
	return strconv.Itoa(int(id))
}

// Serve answers clients on ln until ctx ends, running their calls on h.
func Serve(ctx context.Context, ln net.Listener, h Host, owner, url string) error {
	mux := http.NewServeMux()
	pid := os.Getpid()
	mux.HandleFunc("GET /v1/hello", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, Hello{Owner: owner, PID: pid, Port: h.Port(), URL: url})
	})
	route(mux, h, "ping", func(d device.Scope, _ struct{}) (pingReply, error) {
		b, err := d.Ping()
		return pingReply{b}, err
	}, nil)
	route(mux, h, "status", func(d device.Scope, _ struct{}) (proto.Status, error) { return d.ReadStatus() }, nil)
	route(mux, h, "state", func(d device.Scope, _ struct{}) (proto.State, error) { return d.State() }, nil)
	route(mux, h, "protocol", func(d device.Scope, _ struct{}) (protocolReply, error) {
		return protocolReply{d.HasProtocol()}, nil
	}, nil)
	route(mux, h, "waveform", func(d device.Scope, q waveformReq) ([]proto.Waveform, error) { return d.Waveform(q.Mask) }, nil)
	route(mux, h, "meter", func(d device.Scope, _ struct{}) (proto.MeterReading, error) { return d.Meter() }, nil)
	route(mux, h, "screen", func(d device.Scope, q screenReq) (device.Screen, error) {
		return d.Screenshot(q.Region, time.Duration(q.TimeoutMS)*time.Millisecond)
	}, nil)
	route(mux, h, "mode", func(d device.Scope, q modeReq) (proto.State, error) { return d.SetMode(q.Mode) },
		func(q modeReq, st proto.State, err error) Write {
			return Write{Kind: "mode", Arg: q.Mode, State: stateOf(st, err), Err: err}
		})
	route(mux, h, "param", func(d device.Scope, q paramReq) (proto.State, error) { return d.SetParam(q.Key, q.Value) },
		func(q paramReq, st proto.State, err error) Write {
			return Write{Kind: "param", Key: q.Key, Value: q.Value, State: stateOf(st, err), Err: err}
		})
	route(mux, h, "action", func(d device.Scope, q actionReq) (struct{}, error) { return struct{}{}, d.Action(q.Action, q.Arg) },
		func(q actionReq, _ struct{}, err error) Write { return Write{Kind: "action", Arg: q.Action, Err: err} })
	route(mux, h, "press", func(d device.Scope, q pressReq) (struct{}, error) { return struct{}{}, d.Press(q.Button) },
		func(q pressReq, _ struct{}, err error) Write { return Write{Kind: "press", Arg: q.Button, Err: err} })
	route(mux, h, "shell", func(d device.Scope, q shellReq) (shellReply, error) {
		out, err := d.Shell(q.Line, time.Duration(q.TimeoutMS)*time.Millisecond)
		return shellReply{out}, err
	}, func(q shellReq, _ shellReply, err error) Write { return Write{Kind: "shell", Line: q.Line, Err: err} })

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	var err error
	select {
	case <-ctx.Done():
	case err = <-served:
	}
	sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = srv.Shutdown(sctx)
	if errors.Is(err, http.ErrServerClosed) {
		err = nil
	}
	return err
}

func stateOf(st proto.State, err error) *proto.State {
	if err != nil || st.Values == nil {
		return nil
	}
	return &st
}

// route serves POST /v1/<name>: decode Req, run call on the device owner,
// answer Resp or the error. A write also reports itself through note.
func route[Req, Resp any](mux *http.ServeMux, h Host, name string,
	call func(device.Scope, Req) (Resp, error), note func(Req, Resp, error) Write) {
	mux.HandleFunc("POST /v1/"+name, func(w http.ResponseWriter, r *http.Request) {
		var q Req
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&q); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, wireError{Error: "bad request: " + err.Error()})
			return
		}
		var resp Resp
		err := h.Do(r.Context(), func(d device.Scope) error {
			var err error
			resp, err = call(d, q)
			if note != nil {
				h.Note(note(q, resp, err))
			}
			return err
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, toWire(err))
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// ─── wire ───────────────────────────────────────────────────────────

type pingReply struct {
	Build string `json:"build"`
}
type protocolReply struct {
	OK bool `json:"ok"`
}
type waveformReq struct {
	Mask byte `json:"mask"`
}
type screenReq struct {
	Region    []int `json:"region,omitempty"`
	TimeoutMS int64 `json:"timeout_ms"`
}
type modeReq struct {
	Mode byte `json:"mode"`
}
type paramReq struct {
	Key   byte    `json:"key"`
	Value float64 `json:"value"`
}
type actionReq struct {
	Action byte `json:"action"`
	Arg    byte `json:"arg"`
}
type pressReq struct {
	Button byte `json:"button"`
}
type shellReq struct {
	Line      string `json:"line"`
	TimeoutMS int64  `json:"timeout_ms"`
}
type shellReply struct {
	Output string `json:"output"`
}

// wireError carries an error and the kinds callers test for with errors.Is
// and errors.As, so a command behaves the same through the broker as on
// the port.
type wireError struct {
	Error        string   `json:"error"`
	Nak          *wireNak `json:"nak,omitempty"`
	MayHaveActed bool     `json:"may_have_acted,omitempty"`
	Timeout      bool     `json:"timeout,omitempty"`
	NoDevice     bool     `json:"no_device,omitempty"`
	PortBusy     bool     `json:"port_busy,omitempty"`
	NoProtocol   bool     `json:"no_protocol,omitempty"`
	ScreenTorn   bool     `json:"screen_torn,omitempty"`
	ScreenBad    bool     `json:"screen_corrupt,omitempty"`
}

type wireNak struct {
	Cmd  byte `json:"cmd"`
	Code byte `json:"code"`
}

func toWire(err error) wireError {
	w := wireError{Error: err.Error()}
	var nak *proto.NakError
	if errors.As(err, &nak) {
		w.Nak = &wireNak{nak.Cmd, nak.Code}
	}
	var mh *device.MayHaveActedError
	w.MayHaveActed = errors.As(err, &mh)
	w.Timeout = errors.Is(err, device.ErrTimeout)
	w.NoDevice = errors.Is(err, link.ErrNoDevice)
	w.PortBusy = errors.Is(err, link.ErrBusy)
	w.NoProtocol = errors.Is(err, device.ErrNoProtocol)
	w.ScreenTorn = errors.Is(err, device.ErrScreenTorn)
	w.ScreenBad = errors.Is(err, device.ErrScreenCorrupt)
	return w
}

// RemoteError is an error the owner's device call returned. Its text is the
// owner's; errors.Is and errors.As see the kinds it carried.
type RemoteError struct {
	Msg  string
	errs []error
}

func (e *RemoteError) Error() string   { return e.Msg }
func (e *RemoteError) Unwrap() []error { return e.errs }

func (w wireError) err() error {
	e := &RemoteError{Msg: w.Error}
	if w.Nak != nil {
		e.errs = append(e.errs, &proto.NakError{Cmd: w.Nak.Cmd, Code: w.Nak.Code})
	}
	if w.MayHaveActed {
		inner := strings.TrimSuffix(w.Error, "; the request may already have acted, not re-sending")
		e.errs = append(e.errs, &device.MayHaveActedError{Err: errors.New(inner)})
	}
	for _, k := range []struct {
		on  bool
		err error
	}{
		{w.Timeout, device.ErrTimeout}, {w.NoDevice, link.ErrNoDevice}, {w.PortBusy, link.ErrBusy},
		{w.NoProtocol, device.ErrNoProtocol}, {w.ScreenTorn, device.ErrScreenTorn}, {w.ScreenBad, device.ErrScreenCorrupt},
	} {
		if k.on {
			e.errs = append(e.errs, k.err)
		}
	}
	return e
}
