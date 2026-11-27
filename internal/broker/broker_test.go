package broker

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/s00500/openscope-cli/internal/device"
	"github.com/s00500/openscope-cli/internal/link"
	"github.com/s00500/openscope-cli/internal/proto"
)

// shortSocket points the broker at a socket in a short temporary directory:
// t.TempDir() paths can pass macOS's 104-byte limit for socket paths.
func shortSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "osb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s.sock")
	t.Setenv(SocketEnv, path)
	return path
}

// fakeScope answers every call with fixed data, or with err when set.
type fakeScope struct {
	mu    sync.Mutex
	err   error
	calls []string
}

var (
	testState = proto.State{Version: proto.StateVersion, Values: map[byte]proto.Value{
		proto.KeyMode:      {Type: proto.VTU8, Int: 0},
		proto.KeyTrigLevel: {Type: proto.VTI16, Int: -20},
		proto.KeySGFreq:    {Type: proto.VTF32, Float: 1234.5677490234375},
		proto.KeyFrameGen:  {Type: proto.VTU32, Int: 4000000000},
	}, Unknown: map[byte][]byte{0xF0: {1, 2, 3}}}
	testWaves = []proto.Waveform{
		{FrameID: 9, Channel: 0, Flags: proto.WaveFlagTimeOrdered, SampleRateHz: 12490, UVPerDiv: 1264486, CountsPerDiv: 32, HeadSkip: 128, Samples: []byte{0, 128, 255}},
		{FrameID: 9, Channel: 1, Samples: []byte{7}},
	}
	testMeter  = proto.MeterReading{UpdateCount: 3, Value: 1.2345678, RawBCD: -12345, DecimalPos: 3, Unit: "V", Display: "1.234"}
	testStatus = proto.Status{ProtoVersion: proto.ProtoMajor, BatteryPct: 80, UptimeMS: 123456, FWVersion: "OpenScope fake"}
	testScreen = device.Screen{X: 1, Y: 2, W: 3, H: 1, Pix: []byte{0x12, 0x30}, Torn: true}
)

func (f *fakeScope) did(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
	return f.err
}

func (f *fakeScope) Port() string                      { return "/dev/cu.fake" }
func (f *fakeScope) Close() error                      { return nil }
func (f *fakeScope) Ping() (string, error)             { return "build 1", f.did("ping") }
func (f *fakeScope) ReadStatus() (proto.Status, error) { return testStatus, f.did("status") }
func (f *fakeScope) State() (proto.State, error)       { return testState, f.did("state") }
func (f *fakeScope) SetMode(m byte) (proto.State, error) {
	if err := f.did("mode"); err != nil {
		return proto.State{}, err
	}
	return testState, nil
}
func (f *fakeScope) SetParam(k byte, v float64) (proto.State, error) {
	if err := f.did("param"); err != nil {
		return proto.State{}, err
	}
	return testState, nil
}
func (f *fakeScope) Waveform(mask byte) ([]proto.Waveform, error) {
	return testWaves, f.did("waveform")
}
func (f *fakeScope) Meter() (proto.MeterReading, error) { return testMeter, f.did("meter") }
func (f *fakeScope) Action(a, arg byte) error           { return f.did("action") }
func (f *fakeScope) Press(id byte) error                { return f.did("press") }
func (f *fakeScope) Shell(line string, timeout time.Duration) (string, error) {
	return "echo " + line, f.did("shell")
}
func (f *fakeScope) Screenshot(region []int, timeout time.Duration) (device.Screen, error) {
	return testScreen, f.did("screen")
}
func (f *fakeScope) HasProtocol() bool { return true }

// testHost runs calls on one goroutine, like the real owners.
type testHost struct {
	d     device.Scope
	calls chan *Call
	mu    sync.Mutex
	notes []Write
}

func newTestHost(ctx context.Context, d device.Scope) *testHost {
	h := &testHost{d: d, calls: make(chan *Call)}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case c := <-h.calls:
				c.Run(h.d)
			}
		}
	}()
	return h
}

func (h *testHost) Do(ctx context.Context, fn func(device.Scope) error) error {
	c := NewCall(fn)
	select {
	case h.calls <- c:
	case <-ctx.Done():
		return ctx.Err()
	}
	return c.Wait(ctx)
}

func (h *testHost) Note(w Write) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.notes = append(h.notes, w)
}

func (h *testHost) Port() string { return h.d.Port() }

func (h *testHost) written() []Write {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Write(nil), h.notes...)
}

// serve starts an owner over f and returns a client of it.
func serve(t *testing.T, f *fakeScope) (*Client, *testHost) {
	t.Helper()
	shortSocket(t)
	ctx, cancel := context.WithCancel(context.Background())
	h := newTestHost(ctx, f)
	ln, err := Listen()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); Serve(ctx, ln, h, "web", "http://localhost:8053/") }()
	t.Cleanup(func() { cancel(); <-done })
	c, err := Dial()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c, h
}

func TestEveryCallRoundTrips(t *testing.T) {
	f := &fakeScope{}
	c, h := serve(t, f)

	if hello := c.Hello(); hello.Owner != "web" || hello.PID != os.Getpid() || hello.Port != "/dev/cu.fake" || c.Port() != "/dev/cu.fake" {
		t.Fatalf("hello %+v", hello)
	}
	check := func(name string, got, want any, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: got %+v, want %+v", name, got, want)
		}
	}
	b, err := c.Ping()
	check("ping", b, "build 1", err)
	st, err := c.ReadStatus()
	check("status", st, testStatus, err)
	s, err := c.State()
	check("state", s, testState, err)
	s, err = c.SetMode(1)
	check("mode", s, testState, err)
	s, err = c.SetParam(proto.KeyTrigLevel, 20)
	check("param", s, testState, err)
	ws, err := c.Waveform(3)
	check("waveform", ws, testWaves, err)
	m, err := c.Meter()
	check("meter", m, testMeter, err)
	check("action", nil, nil, c.Action(proto.ActMeterReset, 0))
	check("press", nil, nil, c.Press(proto.Buttons["OK"]))
	out, err := c.Shell("version", time.Second)
	check("shell", out, "echo version", err)
	scr, err := c.Screenshot([]int{1, 2, 3, 1}, time.Second)
	check("screen", scr, testScreen, err)
	if !c.HasProtocol() {
		t.Fatal("protocol")
	}

	var kinds []string
	for _, w := range h.written() {
		kinds = append(kinds, w.Kind)
	}
	if got := strings.Join(kinds, " "); got != "mode param action press shell" {
		t.Fatalf("writes noted: %q (reads must stay silent)", got)
	}
	if w := h.written()[1]; w.Key != proto.KeyTrigLevel || w.Value != 20 || w.State == nil || w.Err != nil {
		t.Fatalf("param note %+v", w)
	}
}

func TestErrorsKeepTheirKinds(t *testing.T) {
	for name, err := range map[string]error{
		"nak":      &proto.NakError{Cmd: proto.CmdSetParam, Code: proto.ErrUnsupportedInMode},
		"acted":    &device.MayHaveActedError{Err: errors.New("x: " + device.ErrTimeout.Error())},
		"timeout":  errors.Join(errors.New("ctx"), device.ErrTimeout),
		"nodevice": errors.Join(errors.New("ctx"), link.ErrNoDevice),
		"torn":     errors.Join(errors.New("ctx"), device.ErrScreenTorn),
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeScope{err: err}
			c, h := serve(t, f)
			_, got := c.SetParam(proto.KeySGFreq, 1000)
			if got == nil || got.Error() != err.Error() {
				t.Fatalf("got %v, want the owner's text %q", got, err)
			}
			var nak *proto.NakError
			if errors.As(err, &nak) {
				var g *proto.NakError
				if !errors.As(got, &g) || g.Code != nak.Code || g.Cmd != nak.Cmd {
					t.Fatalf("NAK lost: %#v", got)
				}
			}
			var mh *device.MayHaveActedError
			if errors.As(err, &mh) != errors.As(got, &mh) {
				t.Fatal("may-have-acted lost")
			}
			for _, sentinel := range []error{device.ErrTimeout, link.ErrNoDevice, device.ErrScreenTorn} {
				if errors.Is(err, sentinel) != errors.Is(got, sentinel) {
					t.Fatalf("errors.Is(%v) differs", sentinel)
				}
			}
			if w := h.written(); len(w) != 1 || w[0].Err == nil || w[0].State != nil {
				t.Fatalf("a failed write is noted with its error and no state: %+v", w)
			}
		})
	}
}

func TestASecondOwnerIsRefused(t *testing.T) {
	serve(t, &fakeScope{})
	_, err := Listen()
	var running *RunningError
	if !errors.As(err, &running) || running.Hello.Owner != "web" || running.Hello.PID != os.Getpid() {
		t.Fatalf("got %v, want a RunningError naming the web owner", err)
	}
	if !strings.Contains(err.Error(), "http://localhost:8053/") {
		t.Fatalf("the error should point at the page: %v", err)
	}
}

func TestADeadOwnersSocketIsReplaced(t *testing.T) {
	path := shortSocket(t)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close() // the file stays, nobody answers: a crashed owner

	if _, err := Dial(); !errors.Is(err, ErrNoOwner) {
		t.Fatalf("dial a dead socket: %v, want ErrNoOwner", err)
	}
	ln, err = Listen()
	if err != nil {
		t.Fatalf("listen over a dead socket: %v", err)
	}
	ln.Close()
	if fi, err := os.Lstat(path); err == nil {
		t.Fatalf("closing the owner should remove its socket, found %v", fi.Mode())
	}
}

func TestListenNeverDeletesAFileThatIsNotASocket(t *testing.T) {
	path := shortSocket(t)
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("got %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != "keep" {
		t.Fatal("the file was touched")
	}
}

func TestNoOwner(t *testing.T) {
	shortSocket(t)
	if _, err := Dial(); !errors.Is(err, ErrNoOwner) {
		t.Fatalf("got %v", err)
	}
}

func TestCallDroppedWhenTheCallerGivesUpFirst(t *testing.T) {
	ran := false
	c := NewCall(func(device.Scope) error { ran = true; return nil })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait: %v", err)
	}
	c.Run(&fakeScope{})
	if ran {
		t.Fatal("a call whose caller gave up must never reach the device")
	}
}

func TestCallStartedIsWaitedFor(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	c := NewCall(func(device.Scope) error { close(started); <-release; return errors.New("done") })
	go c.Run(&fakeScope{})
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	go func() { time.Sleep(20 * time.Millisecond); close(release) }()
	if err := c.Wait(ctx); err == nil || err.Error() != "done" {
		t.Fatalf("a running call must be waited for, got %v", err)
	}
}
