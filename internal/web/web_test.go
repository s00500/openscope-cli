package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/s00500/openscope-cli/internal/broker"
	"github.com/s00500/openscope-cli/internal/device"
	"github.com/s00500/openscope-cli/internal/link"
	"github.com/s00500/openscope-cli/internal/params"
	"github.com/s00500/openscope-cli/internal/proto"
)

// fakeScope is an Instrument with a settings table, a capture counter and a
// clamp on sg.freq, like the firmware.
type fakeScope struct {
	mu      sync.Mutex
	vals    map[byte]proto.Value
	sets    []float64
	setKeys []byte
	failKey byte
	fetches int
	presses []byte
	closed  bool
}

func u8(i int64) proto.Value { return proto.Value{Type: proto.VTU8, Int: i} }

func newFakeScope() *fakeScope {
	return &fakeScope{vals: map[byte]proto.Value{
		proto.KeyMode:       u8(0),
		proto.KeyRunning:    u8(1),
		proto.KeyTimebase:   u8(0x10),
		proto.KeyTimebaseHW: u8(0x10),
		proto.KeySampleRate: {Type: proto.VTU32, Int: 12490},
		proto.KeyRateTier:   u8(2),
		proto.KeyTrigMode:   u8(1),
		proto.KeyTrigEdge:   u8(0),
		proto.KeyTrigSource: u8(0),
		proto.KeyTrigLevel:  {Type: proto.VTI16, Int: 0},
		proto.KeyTrigCode:   u8(0x9C),
		proto.KeyFrameGen:   {Type: proto.VTU32, Int: 7},

		proto.KeyCh(0, proto.KeyChEnabled):  u8(1),
		proto.KeyCh(0, proto.KeyChVdiv):     u8(6),
		proto.KeyCh(0, proto.KeyChUVPerDiv): {Type: proto.VTU32, Int: 1264486},
		proto.KeyCh(0, proto.KeyChVdivTier): u8(2),
		proto.KeyCh(1, proto.KeyChEnabled):  u8(0),

		proto.KeySGWave:   u8(1),
		proto.KeySGFreq:   {Type: proto.VTF32, Float: 1000},
		proto.KeySGOutput: u8(0),
	}}
}

func (f *fakeScope) stateLocked() proto.State {
	st := proto.State{Version: proto.StateVersion, Values: map[byte]proto.Value{}, Unknown: map[byte][]byte{}}
	for k, v := range f.vals {
		st.Values[k] = v
	}
	return st
}

func (f *fakeScope) Port() string { return "fake" }
func (f *fakeScope) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}
func (f *fakeScope) ReadStatus() (proto.Status, error) {
	return proto.Status{ProtoVersion: proto.ProtoMajor, BatteryPct: 80, FWVersion: "OpenScope fake"}, nil
}
func (f *fakeScope) State() (proto.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stateLocked(), nil
}
func (f *fakeScope) SetMode(m byte) (proto.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vals[proto.KeyMode] = u8(int64(m))
	return f.stateLocked(), nil
}
func (f *fakeScope) SetParam(k byte, num float64) (proto.State, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setKeys = append(f.setKeys, k)
	f.sets = append(f.sets, num)
	if k == f.failKey {
		return proto.State{}, &proto.NakError{Cmd: proto.CmdSetParam, Code: proto.ErrUnsupportedInMode}
	}
	if k == proto.KeySGFreq && num > 50000 {
		num = 50000
	}
	ki, _ := proto.LookupKey(k)
	f.vals[k] = proto.Value{Type: ki.Type, Int: int64(num), Float: num}
	return f.stateLocked(), nil
}
func (f *fakeScope) Waveform(mask byte) ([]proto.Waveform, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetches++
	s := make([]byte, 1024)
	for i := range s {
		s[i] = byte(100 + 50*((i/32)%2))
	}
	return []proto.Waveform{{FrameID: uint32(f.vals[proto.KeyFrameGen].Int), Channel: 0, Flags: proto.WaveFlagTimeOrdered | proto.WaveFlagVdivMeasured | proto.WaveFlagTBMeasured,
		TimebaseIdx: 0x10, VdivIdx: 6, SampleRateHz: 12490, UVPerDiv: 1264486, CountsPerDiv: 32, HeadSkip: 128, Samples: s}}, nil
}
func (f *fakeScope) Meter() (proto.MeterReading, error) {
	return proto.MeterReading{}, &proto.NakError{Cmd: proto.CmdGetMeter, Code: proto.ErrNotReady}
}
func (f *fakeScope) Action(a, arg byte) error { return nil }
func (f *fakeScope) Press(id byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.presses = append(f.presses, id)
	return nil
}
func (f *fakeScope) Ping() (string, error) { return "OpenScope fake", nil }
func (f *fakeScope) Shell(line string, timeout time.Duration) (string, error) {
	return "fake shell: " + line, nil
}
func (f *fakeScope) Screenshot(region []int, timeout time.Duration) (device.Screen, error) {
	return device.Screen{W: 2, H: 1, Pix: []byte{0x12}}, nil
}
func (f *fakeScope) HasProtocol() bool { return true }
func (f *fakeScope) ScreenPNG(scale int) ([]byte, string, error) {
	return []byte("\x89PNG fake"), "RUN paused for it", nil
}

func (f *fakeScope) setCalls() ([]byte, []float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]byte(nil), f.setKeys...), append([]float64(nil), f.sets...)
}

func param(t *testing.T, name string) params.Param {
	t.Helper()
	p, ok := params.Find(name)
	if !ok {
		t.Fatalf("no setting %s", name)
	}
	return p
}

// ─── session ────────────────────────────────────────────────────────

func TestClicksAddUpWhileOneIsOnTheWire(t *testing.T) {
	f := newFakeScope()
	s := newSession()
	s.setState(f.stateLocked())
	tb := param(t, "timebase")

	for want := 0x11; want <= 0x12; want++ {
		got, err := s.step(tb, 1)
		if err != nil || got != float64(want) {
			t.Fatalf("step: %v %v, want 0x%02X", got, err, want)
		}
	}
	if len(s.ops) != 1 || s.ops[0].value != 0x12 {
		t.Fatalf("two queued steps should be one write to 0x12, got %d ops", len(s.ops))
	}
	inflight := s.next()

	// a click while that write is on the wire steps from its target
	if got, _ := s.step(tb, 1); got != 0x13 {
		t.Fatalf("step during a write: %v, want 0x13", got)
	}
	if s.done(inflight, f.stateLocked(), nil) {
		t.Fatal("the setting is not settled while a write to 0x13 is queued")
	}
	last := s.next()
	if last.value != 0x13 || !s.done(last, f.stateLocked(), nil) {
		t.Fatalf("last write %v should settle the setting", last.value)
	}
	if len(s.want) != 0 || len(s.busy) != 0 {
		t.Fatalf("nothing should be pending: %v %v", s.want, s.busy)
	}
}

func TestBackAndForthEndsWhereItStarted(t *testing.T) {
	s := newSession()
	s.setState(newFakeScope().stateLocked())
	tb := param(t, "timebase")
	s.step(tb, 1)
	s.step(tb, 1)
	s.step(tb, -1)
	if got, _ := s.step(tb, -1); got != 0x10 {
		t.Fatalf("got 0x%02X, want back at 0x10", int(got))
	}
}

func TestStepsStopAtTheRangeAndCycleEnums(t *testing.T) {
	s := newSession()
	s.setState(newFakeScope().stateLocked())
	if _, err := s.step(param(t, "trig.level"), -100); err != nil {
		t.Fatal(err)
	}
	if _, err := s.step(param(t, "trig.level"), -5); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("a step past -100 should be refused, got %v", err)
	}
	if got, _ := s.step(param(t, "trig.mode"), 2); got != 0 { // normal(1) + 2 wraps to auto(0)
		t.Fatalf("trig.mode cycled to %v, want 0", got)
	}
	if got, _ := s.step(param(t, "running"), 1); got != 0 {
		t.Fatalf("running toggled to %v, want 0", got)
	}
}

func TestUnreportedKeyIsNeverAssumed(t *testing.T) {
	s := newSession()
	if _, err := s.step(param(t, "timebase"), 1); err == nil {
		t.Fatal("a step before any state must be refused")
	}
	s.setState(newFakeScope().stateLocked())
	if _, err := s.step(param(t, "meter.function"), 1); err == nil || !strings.Contains(err.Error(), "not reported") {
		t.Fatalf("got %v, want 'not reported'", err)
	}
}

func TestFailedWriteDropsTheStepsQueuedBehindIt(t *testing.T) {
	s := newSession()
	s.setState(newFakeScope().stateLocked())
	tb := param(t, "timebase")
	s.step(tb, 1)
	o := s.next()
	s.step(tb, 1)
	s.push(&op{kind: opPress, arg: 1})
	if !s.done(o, proto.State{}, errors.New("refused")) {
		t.Fatal("a failed write settles its setting")
	}
	if len(s.ops) != 1 || s.ops[0].kind != opPress {
		t.Fatalf("only the press should remain, got %d ops", len(s.ops))
	}
	if _, ok := s.want[tb.Key]; ok {
		t.Fatal("the failed target must be dropped")
	}
}

func TestWritesNeverMoveAcrossAModeSwitch(t *testing.T) {
	s := newSession()
	s.setState(newFakeScope().stateLocked())
	freq := param(t, "sg.freq")
	s.set(freq.Key, 100)
	s.push(&op{kind: opMode, arg: 2})
	s.set(freq.Key, 200)
	if len(s.ops) != 3 || s.ops[0].value != 100 || s.ops[2].value != 200 {
		t.Fatal("a write after a mode switch must stay after it")
	}
}

// ─── HTTP ───────────────────────────────────────────────────────────

func newTestServer(t *testing.T, f *fakeScope) (*httptest.Server, context.CancelFunc) {
	t.Helper()
	srv := New(Options{Open: func() (Instrument, error) { return f, nil }, PollInterval: 5 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); srv.Run(ctx) }()
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		cancel()
		ts.CloseClientConnections()
		ts.Close()
		<-done
	})
	return ts, cancel
}

func post(t *testing.T, url string, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

type event struct {
	name string
	data string
}

func subscribe(t *testing.T, url string) <-chan event {
	t.Helper()
	resp, err := http.Get(url + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	ch := make(chan event, 256)
	go func() {
		defer resp.Body.Close()
		defer close(ch)
		r := bufio.NewReader(resp.Body)
		var ev event
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\n")
			switch {
			case strings.HasPrefix(line, "event: "):
				ev.name = line[7:]
			case strings.HasPrefix(line, "data: "):
				ev.data = line[6:]
			case line == "" && ev.name != "":
				ch <- ev
				ev = event{}
			}
		}
	}()
	return ch
}

func waitFor(t *testing.T, ch <-chan event, name string, match func(string) bool) string {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				t.Fatalf("stream ended waiting for %s", name)
			}
			if ev.name == name && (match == nil || match(ev.data)) {
				return ev.data
			}
		case <-deadline:
			t.Fatalf("no %s event", name)
		}
	}
}

func TestPageGetsStateCaptureAndWriteResults(t *testing.T) {
	f := newFakeScope()
	ts, _ := newTestServer(t, f)
	evs := subscribe(t, ts.URL)

	hello := waitFor(t, evs, "hello", nil)
	if !strings.Contains(hello, `"sg.freq"`) || strings.Contains(hello, "POWER") {
		t.Fatalf("hello should list settings and leave POWER out: %.200s", hello)
	}
	waitFor(t, evs, "state", func(d string) bool { return strings.Contains(d, `"trig.level":{"v":0`) })
	capture := waitFor(t, evs, "capture", nil)
	var c captureView
	if err := json.Unmarshal([]byte(capture), &c); err != nil || len(c.Waves) != 1 || len(c.Waves[0].Samples) != 1024 {
		t.Fatalf("capture: %v %+v", err, c)
	}
	if !strings.HasPrefix(c.Waves[0].Meas.Amp, "Vpp ") {
		t.Fatalf("a measured range should give Vpp, got %q", c.Waves[0].Meas.Amp)
	}

	resp := post(t, ts.URL+"/api/set", `{"name":"trig.level","value":"20"}`)
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("set: %d %s", resp.StatusCode, b)
	}
	waitFor(t, evs, "result", func(d string) bool { return strings.Contains(d, "trigger level +20") })
	keys, vals := f.setCalls()
	if len(keys) != 1 || keys[0] != proto.KeyTrigLevel || vals[0] != 20 {
		t.Fatalf("device got %v %v", keys, vals)
	}
}

func TestClampedWriteSaysWhatTheDeviceHas(t *testing.T) {
	f := newFakeScope()
	f.vals[proto.KeyMode] = u8(2)
	ts, _ := newTestServer(t, f)
	evs := subscribe(t, ts.URL)
	waitFor(t, evs, "state", nil)
	post(t, ts.URL+"/api/set", `{"name":"sg.freq","value":"60k"}`).Body.Close()
	msg := waitFor(t, evs, "result", nil)
	if !strings.Contains(msg, "asked 60000 Hz, the device has 50000 Hz") {
		t.Fatalf("result %s", msg)
	}
}

func TestWrongModeIsExplained(t *testing.T) {
	f := newFakeScope()
	f.failKey = proto.KeySGFreq
	ts, _ := newTestServer(t, f)
	evs := subscribe(t, ts.URL)
	waitFor(t, evs, "state", nil)
	post(t, ts.URL+"/api/set", `{"name":"sg.freq","value":"1k"}`).Body.Close()
	msg := waitFor(t, evs, "result", nil)
	if !strings.Contains(msg, "sg.freq needs siggen mode (the device is in scope)") || !strings.Contains(msg, `"ok":false`) {
		t.Fatalf("result %s", msg)
	}
}

func TestBadRequestsAreRefusedBeforeTheDevice(t *testing.T) {
	f := newFakeScope()
	ts, _ := newTestServer(t, f)
	for body, want := range map[string]string{
		`{"name":"nope","value":"1"}`:          "unknown setting",
		`{"name":"sample_rate","value":"1"}`:   "read-only",
		`{"name":"trig.mode","value":"later"}`: "not one of",
		`{"name":"mode","value":"radio"}`:      "unknown mode",
		`{"name":"sg.wave"}`:                   "missing value",
	} {
		resp := post(t, ts.URL+"/api/set", body)
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(b), want) {
			t.Errorf("%s: %d %s, want 400 %q", body, resp.StatusCode, b, want)
		}
	}
	resp := post(t, ts.URL+"/api/press", `{"button":"POWER"}`)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("POWER press: %d", resp.StatusCode)
	}
	if keys, _ := f.setCalls(); len(keys) != 0 {
		t.Fatalf("nothing should reach the device: %v", keys)
	}
}

func TestOtherSitesCannotDriveTheScope(t *testing.T) {
	f := newFakeScope()
	ts, _ := newTestServer(t, f)

	cases := []struct {
		name   string
		method string
		host   string
		origin string
		ctype  string
		want   int
	}{
		{"rebound host name", http.MethodGet, "evil.example:8053", "", "", http.StatusForbidden},
		{"cross-origin write", http.MethodPost, "", "http://evil.example", "application/json", http.StatusForbidden},
		{"form post", http.MethodPost, "", "", "text/plain", http.StatusUnsupportedMediaType},
		{"null origin", http.MethodPost, "", "null", "application/json", http.StatusForbidden},
		{"same origin", http.MethodPost, "", ts.URL, "application/json", http.StatusOK},
	}
	for _, c := range cases {
		path := "/api/press"
		if c.method == http.MethodGet {
			path = "/"
		}
		req, _ := http.NewRequest(c.method, ts.URL+path, strings.NewReader(`{"button":"OK"}`))
		if c.host != "" {
			req.Host = c.host
		}
		if c.origin != "" {
			req.Header.Set("Origin", c.origin)
		}
		if c.ctype != "" {
			req.Header.Set("Content-Type", c.ctype)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s: %d, want %d", c.name, resp.StatusCode, c.want)
		}
	}
}

func TestPageAndScreenshot(t *testing.T) {
	f := newFakeScope()
	ts, _ := newTestServer(t, f)
	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Contains(b, []byte("<title>OpenScope</title>")) || resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatalf("index: %d %.80s", resp.StatusCode, b)
	}
	resp = post(t, ts.URL+"/api/screenshot", `{"scale":2}`)
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/png" || !bytes.HasPrefix(b, []byte("\x89PNG")) {
		t.Fatalf("screenshot: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if resp.Header.Get("X-Openscope-Note") != "RUN paused for it" {
		t.Fatalf("note: %q", resp.Header.Get("X-Openscope-Note"))
	}
}

func TestNoDeviceAnswersQueuedRequests(t *testing.T) {
	srv := New(Options{Open: func() (Instrument, error) { return nil, errors.New("no OpenScope found") }})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Run(ctx)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	resp := post(t, ts.URL+"/api/screenshot", `{}`)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(b), "no OpenScope found") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
}

func TestLevelsAreVoltsOnlyWithAZeroForTheRangeInForce(t *testing.T) {
	f := newFakeScope()
	ws, _ := f.Waveform(1)
	st := f.stateLocked()
	if m := newMeas(ws[0], st); !strings.HasSuffix(m.Level, "counts") {
		t.Fatalf("no zero reported: %q should stay in counts", m.Level)
	}
	st.Values[proto.KeyCh(0, proto.KeyChZero)] = proto.Value{Type: proto.VTF32, Float: 125}
	if m := newMeas(ws[0], st); m.Level != "mean 0V  min -988mV  max +988mV" {
		t.Fatalf("with a zero at 125 counts: %q", m.Level)
	}
	st.Values[proto.KeyCh(0, proto.KeyChProbe)] = u8(1)
	if m := newMeas(ws[0], st); m.Level != "mean 0V  min -9.88V  max +9.88V" {
		t.Fatalf("a x10 probe scales the volts: %q", m.Level)
	}
	st.Values[proto.KeyCh(0, proto.KeyChVdiv)] = u8(7)
	if m := newMeas(ws[0], st); !strings.HasSuffix(m.Level, "counts") {
		t.Fatalf("a zero for another range must not be used: %q", m.Level)
	}
}

func TestPositionStepsInHalfDivisionsAndStops(t *testing.T) {
	s := newSession()
	st := newFakeScope().stateLocked()
	st.Values[proto.KeyCh(1, proto.KeyChPosition)] = proto.Value{Type: proto.VTI16, Int: 117}
	s.setState(st)
	pos := param(t, "ch2.position")
	if got, _ := s.step(pos, 13); got != 130 {
		t.Fatalf("117 + 13 = %v, want clamped to 130", got)
	}
	if _, err := s.step(pos, 13); err == nil {
		t.Fatal("past +130 (five divisions) must be refused")
	}
	if got := describe(st, pos, 117); got != "CH2 position +4.5 div" {
		t.Fatalf("describe: %q", got)
	}
}

func TestStopHoldsTheTraceWhileTheDeviceKeepsCapturing(t *testing.T) {
	f := newFakeScope()
	ts, _ := newTestServer(t, f)
	evs := subscribe(t, ts.URL)
	waitFor(t, evs, "capture", nil)

	f.mu.Lock()
	f.vals[proto.KeyRunning] = u8(0)
	before := f.fetches
	f.mu.Unlock()
	// The firmware keeps committing records while stopped.
	for g := int64(9); g < 29; g += 2 {
		f.mu.Lock()
		f.vals[proto.KeyFrameGen] = proto.Value{Type: proto.VTU32, Int: g}
		f.mu.Unlock()
		waitFor(t, evs, "state", func(d string) bool { return strings.Contains(d, fmt.Sprintf(`"capture.gen":{"v":%d`, g)) })
	}
	f.mu.Lock()
	held := f.fetches - before
	f.vals[proto.KeyRunning] = u8(1)
	f.vals[proto.KeyFrameGen] = proto.Value{Type: proto.VTU32, Int: 31}
	f.mu.Unlock()
	if held != 0 {
		t.Fatalf("%d captures fetched while the device reported STOP", held)
	}
	waitFor(t, evs, "capture", func(d string) bool { return strings.Contains(d, `"frame_id":31`) })
}

// ─── other openscope commands through the broker ────────────────────

func TestCLIWritesGoThroughTheWorkerAndShowInThePage(t *testing.T) {
	dir, err := os.MkdirTemp("", "osw") // short: macOS caps socket paths at 104 bytes
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	t.Setenv(broker.SocketEnv, filepath.Join(dir, "s.sock"))

	f := newFakeScope()
	srv := New(Options{Open: func() (Instrument, error) { return f, nil }, PollInterval: 5 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Run(ctx)
	ln, err := broker.Listen()
	if err != nil {
		t.Fatal(err)
	}
	go broker.Serve(ctx, ln, srv, "web", "http://localhost:8053/")
	ts := httptest.NewServer(srv.Handler())
	defer func() {
		cancel()
		ts.CloseClientConnections() // the page's event stream
		ts.Close()
	}()
	evs := subscribe(t, ts.URL)
	waitFor(t, evs, "state", nil)

	c, err := broker.Dial()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.Port() != "fake" {
		t.Fatalf("the client should see the device node in use, got %q", c.Port())
	}
	st, err := c.SetParam(proto.KeyTrigLevel, 20)
	if err != nil || st.Int(proto.KeyTrigLevel, 0) != 20 {
		t.Fatalf("set through the broker: %v %v", st.Int(proto.KeyTrigLevel, 0), err)
	}
	// the state read back reaches the page first, then the line saying what happened
	waitFor(t, evs, "state", func(d string) bool { return strings.Contains(d, `"trig.level":{"v":20`) })
	waitFor(t, evs, "result", func(d string) bool { return strings.Contains(d, "cli: trigger level +20") })

	if _, err := c.State(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.failKey = proto.KeySGFreq
	f.mu.Unlock()
	_, err = c.SetParam(proto.KeySGFreq, 1000)
	var nak *proto.NakError
	if !errors.As(err, &nak) || nak.Code != proto.ErrUnsupportedInMode {
		t.Fatalf("the NAK should reach the client as one, got %v", err)
	}
	waitFor(t, evs, "result", func(d string) bool {
		return strings.Contains(d, "cli: sg.freq needs siggen mode (the device is in scope)") && strings.Contains(d, `"ok":false`)
	})
}

func TestCLICallsFailWithTheLinkErrorWhileNoDeviceOpens(t *testing.T) {
	srv := New(Options{Open: func() (Instrument, error) { return nil, fmt.Errorf("%w on USB", link.ErrNoDevice) }})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Run(ctx)
	err := srv.Do(context.Background(), func(device.Scope) error { t.Error("ran without a device"); return nil })
	if !errors.Is(err, link.ErrNoDevice) {
		t.Fatalf("got %v", err)
	}
	if srv.Port() != "" {
		t.Fatalf("no device is open, but Port is %q", srv.Port())
	}
}
