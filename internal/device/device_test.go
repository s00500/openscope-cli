package device

import (
	"encoding/binary"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/s00500/openscope-cli/internal/link"
	"github.com/s00500/openscope-cli/internal/proto"
)

// devFrame encodes a device->host frame (no receive cap in this direction).
func devFrame(cmd byte, p []byte) []byte {
	out := []byte{proto.Sync, cmd, byte(len(p) >> 8), byte(len(p))}
	out = append(out, p...)
	return append(out, proto.Checksum(out[1:]))
}

func statusPayload(major byte) []byte {
	p := make([]byte, 17)
	p[0], p[1], p[2] = major, 0, 90
	binary.LittleEndian.PutUint16(p[4:], 4000)
	fw := "OpenScope test"
	p[16] = byte(len(fw))
	return append(p, fw...)
}

func statePayload(theme byte) []byte {
	return []byte{proto.StateVersion, proto.KeyMode, 1, 0, proto.KeyTheme, 1, theme}
}

// fake is a scripted OpenScope on the other end of a Transport.
type fake struct {
	mu        sync.Mutex
	dec       *proto.Decoder
	out       []byte
	received  []proto.Frame
	major     byte
	theme     byte
	silentFor map[byte]bool // never answer these commands
	nakFor    map[byte]byte
	writeErr  *link.WriteError // one-shot; Sent > 0 means the bytes did arrive
	readErr   error            // one-shot
	reopens   int
	text      []byte
	screen    func(line string) []byte // answers "screen dumpbin ..." lines
}

func newFake() *fake {
	return &fake{dec: proto.NewDecoder(), major: proto.ProtoMajor, silentFor: map[byte]bool{}, nakFor: map[byte]byte{}}
}

func (f *fake) Name() string { return "fake" }
func (f *fake) Close() error { return nil }
func (f *fake) Reopen() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reopens++
	f.out = nil
	f.dec = proto.NewDecoder()
	return nil
}

func (f *fake) Write(data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if we := f.writeErr; we != nil {
		f.writeErr = nil
		if we.Sent > 0 {
			f.deliver(data) // the bytes reached the device before the error
		}
		return we
	}
	f.deliver(data)
	return nil
}

func (f *fake) deliver(data []byte) {
	for _, fr := range f.dec.Feed(data) {
		f.received = append(f.received, fr)
		f.answer(fr)
	}
	f.text = append(f.text, f.dec.TakeText()...)
	if i := strings.IndexByte(string(f.text), '\r'); i >= 0 {
		line := string(f.text[:i])
		f.text = f.text[i+1:]
		f.out = append(f.out, line...)
		f.out = append(f.out, "\r\n"...)
		if line == "version" {
			f.out = append(f.out, "OpenScope 2C53T\r\nBuild: test\r\n"...)
		}
		if f.screen != nil && strings.HasPrefix(line, "screen dumpbin") {
			f.out = append(f.out, f.screen(line)...)
		}
		f.out = append(f.out, "> "...)
	}
}

func (f *fake) answer(fr proto.Frame) {
	if f.silentFor[fr.Cmd] {
		return
	}
	if code, ok := f.nakFor[fr.Cmd]; ok {
		f.out = append(f.out, devFrame(proto.RspNak, []byte{code})...)
		return
	}
	switch fr.Cmd {
	case proto.CmdStatus:
		f.out = append(f.out, devFrame(proto.RspStatus, statusPayload(f.major))...)
	case proto.CmdGetState:
		f.out = append(f.out, devFrame(proto.RspState, statePayload(f.theme))...)
	case proto.CmdSetParam:
		if fr.Payload[0] == proto.KeyTheme {
			f.theme = fr.Payload[1]
		}
		f.out = append(f.out, devFrame(proto.RspState, statePayload(f.theme))...)
	case proto.CmdButton, proto.CmdAction:
		f.out = append(f.out, devFrame(proto.RspAck, nil)...)
	default:
		f.out = append(f.out, devFrame(proto.RspNak, []byte{proto.ErrUnknownCmd})...)
	}
}

func (f *fake) Read(buf []byte) (int, error) {
	f.mu.Lock()
	if err := f.readErr; err != nil {
		f.readErr = nil
		f.mu.Unlock()
		return 0, err
	}
	n := copy(buf, f.out)
	f.out = f.out[n:]
	f.mu.Unlock()
	if n == 0 {
		time.Sleep(2 * time.Millisecond)
	}
	return n, nil
}

func (f *fake) Drain(quiet, maxWait time.Duration) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o := f.out
	f.out = nil
	return o, nil
}

func (f *fake) count(cmd byte) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, fr := range f.received {
		if fr.Cmd == cmd {
			n++
		}
	}
	return n
}

func open(t *testing.T, f *fake) *Device {
	t.Helper()
	d, err := New(f)
	if err != nil {
		t.Fatal(err)
	}
	d.Timeout, d.WriteTimeout = 150*time.Millisecond, 150*time.Millisecond
	return d
}

func TestOpenRefusesUnknownMajor(t *testing.T) {
	f := newFake()
	f.major = 2
	if _, err := New(f); err == nil {
		t.Fatal("a device speaking another protocol major was accepted")
	}
}

func TestSetParamReturnsStateAfterWrite(t *testing.T) {
	f := newFake()
	d := open(t, f)
	st, err := d.SetParam(proto.KeyTheme, 3)
	if err != nil {
		t.Fatal(err)
	}
	if st.Int(proto.KeyTheme, -1) != 3 {
		t.Fatalf("state after write: theme %d", st.Int(proto.KeyTheme, -1))
	}
}

func TestNakIsReportedAndNotRetried(t *testing.T) {
	f := newFake()
	f.nakFor[proto.CmdSetParam] = proto.ErrHWRefused
	d := open(t, f)
	_, err := d.SetParam(proto.KeyTheme, 1)
	var nak *proto.NakError
	if !errors.As(err, &nak) || nak.Code != proto.ErrHWRefused {
		t.Fatalf("want HW_REFUSED NAK, got %v", err)
	}
	if n := f.count(proto.CmdSetParam); n != 1 {
		t.Fatalf("a NAKed write was sent %d times", n)
	}
}

func TestWriteThatMayHaveArrivedIsNeverResent(t *testing.T) {
	f := newFake()
	d := open(t, f)
	f.writeErr = &link.WriteError{Sent: 3, Err: errors.New("EIO")}
	_, err := d.SetParam(proto.KeyTheme, 2)
	var mh *MayHaveActedError
	if !errors.As(err, &mh) {
		t.Fatalf("want MayHaveActedError, got %v", err)
	}
	if n := f.count(proto.CmdSetParam); n != 1 {
		t.Fatalf("a write that may have acted was sent %d times", n)
	}
}

func TestWriteThatNeverLeftIsResentAfterReopen(t *testing.T) {
	f := newFake()
	d := open(t, f)
	f.writeErr = &link.WriteError{Sent: 0, Err: errors.New("ENXIO")}
	if _, err := d.SetParam(proto.KeyTheme, 2); err != nil {
		t.Fatal(err)
	}
	if f.reopens != 1 || f.count(proto.CmdSetParam) != 1 {
		t.Fatalf("reopens %d, SET_PARAM received %d", f.reopens, f.count(proto.CmdSetParam))
	}
}

func TestQueryIsRetriedAfterPortLoss(t *testing.T) {
	f := newFake()
	d := open(t, f)
	f.mu.Lock()
	f.readErr = errors.New("device gone")
	f.mu.Unlock()
	st, err := d.State()
	if err != nil {
		t.Fatal(err)
	}
	if st.Int(proto.KeyMode, -1) != 0 || f.reopens != 1 {
		t.Fatalf("state %v reopens %d", st.Values, f.reopens)
	}
}

func TestSilentWriteIsReportedAsMayHaveActed(t *testing.T) {
	f := newFake()
	f.silentFor[proto.CmdSetParam] = true
	d := open(t, f)
	_, err := d.SetParam(proto.KeyTheme, 1)
	var mh *MayHaveActedError
	if !errors.As(err, &mh) || !errors.Is(err, ErrTimeout) {
		t.Fatalf("a write with no reply must be 'may have acted' + timeout, got %v", err)
	}
	if n := f.count(proto.CmdSetParam); n != 1 {
		t.Fatalf("sent %d times", n)
	}
}

func TestPowerIsNotInjectable(t *testing.T) {
	d := open(t, newFake())
	if err := d.Press(proto.Buttons["POWER"]); err == nil {
		t.Fatal("POWER was sent")
	}
	if err := d.Press(proto.Buttons["MENU"]); err != nil {
		t.Fatal(err)
	}
}

func TestShellStripsEchoAndPrompt(t *testing.T) {
	d := open(t, newFake())
	out, err := d.Shell("version", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if out != "OpenScope 2C53T\r\nBuild: test" {
		t.Fatalf("shell output %q", out)
	}
	if _, err := d.Shell("a\rb", time.Second); err == nil {
		t.Fatal("two lines in one call accepted")
	}
}
