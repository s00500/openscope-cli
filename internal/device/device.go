// Package device is the typed OpenScope API over a link: one request, one
// answer, with real timeouts and honest retry rules.
//
// Retry rules (same as the reviewed Python host, PR #41):
//   - A query (PING, STATUS, GET_METER, GET_WAVEFORM, GET_STATE) is re-sent
//     once after a replug: it cannot change the instrument.
//   - A write (SET_MODE, SET_PARAM, ACTION, BUTTON) is re-sent only if its
//     bytes provably never left (the write failed with 0 bytes sent).
//     Otherwise the error says it may already have acted.
//   - After any error the host waits out the device's 50 ms inter-byte gap
//     and drains, so a stale reply never answers the next request.
package device

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/s00500/openscope-cli/internal/link"
	"github.com/s00500/openscope-cli/internal/proto"
)

// rxGap is a bit more than the firmware's ESP_RX_GAP_MS (50 ms).
const rxGap = 60 * time.Millisecond

// ErrTimeout is a request that got no answer in time.
var ErrTimeout = errors.New("timeout")

// MayHaveActedError wraps a failure after a write's bytes may have reached
// the device: the action must not be blindly repeated.
type MayHaveActedError struct{ Err error }

func (e *MayHaveActedError) Error() string {
	return fmt.Sprintf("%v; the request may already have acted, not re-sending", e.Err)
}
func (e *MayHaveActedError) Unwrap() error { return e.Err }

var idempotent = map[byte]bool{
	proto.CmdPing: true, proto.CmdStatus: true, proto.CmdGetMeter: true,
	proto.CmdGetWaveform: true, proto.CmdGetState: true,
}

// Transport is what Device needs from a port (link.Link in production, a
// scripted fake in tests).
type Transport interface {
	Write(data []byte) error
	Read(buf []byte) (int, error)
	Drain(quiet, maxWait time.Duration) ([]byte, error)
	Reopen() error
	Close() error
	Name() string
}

// Scope is the instrument API the commands use. A *Device talks to the port
// itself; the broker's client sends the same calls to the openscope process
// that holds the port (web or live).
type Scope interface {
	Port() string
	Close() error
	Ping() (string, error)
	ReadStatus() (proto.Status, error)
	State() (proto.State, error)
	SetMode(mode byte) (proto.State, error)
	SetParam(key byte, num float64) (proto.State, error)
	Waveform(mask byte) ([]proto.Waveform, error)
	Meter() (proto.MeterReading, error)
	Action(action, arg byte) error
	Press(id byte) error
	Shell(line string, timeout time.Duration) (string, error)
	Screenshot(region []int, timeout time.Duration) (Screen, error)
	HasProtocol() bool
}

var _ Scope = (*Device)(nil)

// Device is an open, version-checked OpenScope.
type Device struct {
	link    Transport
	dec     *proto.Decoder
	Timeout time.Duration // queries
	// WriteTimeout covers writes: the firmware waits up to ~3 s for the input
	// task to pick an op up and up to ~8 s for it to finish.
	WriteTimeout time.Duration
	Status       proto.Status

	protoChecked, protoOK bool
}

// Open opens the port ("" = first candidate), settles, and refuses an
// unknown protocol major before anything that acts is sent.
func Open(port string) (*Device, error) {
	l, err := link.Open(port)
	if err != nil {
		return nil, err
	}
	return New(l)
}

// OpenShell opens the port for the ASCII shell only, without the binary
// version check, so it works on firmware that predates the remote protocol.
func OpenShell(port string) (*Device, error) {
	l, err := link.Open(port)
	if err != nil {
		return nil, err
	}
	d := &Device{link: l, dec: proto.NewDecoder(), Timeout: 1500 * time.Millisecond, WriteTimeout: 10 * time.Second}
	d.settle()
	return d, nil
}

// ErrNoProtocol means the port answered nothing to the binary protocol.
var ErrNoProtocol = errors.New("no reply to the binary protocol")

// New wraps an open transport, settles it and checks the protocol version.
func New(t Transport) (*Device, error) {
	d := &Device{link: t, dec: proto.NewDecoder(), Timeout: 1500 * time.Millisecond, WriteTimeout: 10 * time.Second}
	d.settle()
	if err := d.checkVersion(); err != nil {
		t.Close()
		return nil, err
	}
	d.protoChecked, d.protoOK = true, true
	return d, nil
}

// Port is the device node in use.
func (d *Device) Port() string { return d.link.Name() }

// Close closes the port.
func (d *Device) Close() error { return d.link.Close() }

func (d *Device) settle() {
	_, _ = d.link.Drain(150*time.Millisecond, 1500*time.Millisecond)
	d.dec = proto.NewDecoder()
}

func (d *Device) resync() {
	time.Sleep(rxGap)
	d.settle()
}

// checkVersion runs STATUS without the replug logic (which itself calls
// checkVersion), so a port that keeps vanishing cannot recurse.
func (d *Device) checkVersion() error {
	fr, err := d.once(proto.CmdStatus, nil, []byte{proto.RspStatus}, 1, d.Timeout)
	if err != nil {
		d.resync()
		if errors.Is(err, ErrTimeout) {
			return fmt.Errorf("%w on %s: the firmware predates the remote protocol (PR #41), or the shell is busy; "+
				"`openscope shell version` shows what is running", ErrNoProtocol, d.link.Name())
		}
		return fmt.Errorf("version check: %w", err)
	}
	st, err := proto.ParseStatus(fr[0].Payload)
	if err != nil {
		return err
	}
	d.Status = st
	return nil
}

// once sends one frame and collects `count` replies whose cmd is in expect.
// A NAK ends it with a *proto.NakError.
func (d *Device) once(cmd byte, payload []byte, expect []byte, count int, timeout time.Duration) ([]proto.Frame, error) {
	frame, err := proto.Encode(cmd, payload)
	if err != nil {
		return nil, err
	}
	if err := d.link.Write(frame); err != nil {
		return nil, err
	}
	var got []proto.Frame
	buf := make([]byte, 4096)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		n, err := d.link.Read(buf)
		if err != nil {
			return nil, &lostError{err}
		}
		if n == 0 {
			continue
		}
		// One read can carry several frames (both channels of a waveform):
		// every one is kept.
		for _, f := range d.dec.Feed(buf[:n]) {
			if f.Cmd == proto.RspNak {
				code := byte(0xFF)
				if len(f.Payload) > 0 {
					code = f.Payload[0]
				}
				return nil, &proto.NakError{Cmd: cmd, Code: code}
			}
			if bytes.IndexByte(expect, f.Cmd) >= 0 {
				got = append(got, f)
				if len(got) == count {
					return got, nil
				}
			}
		}
	}
	what := "no reply"
	if count > 1 {
		what = fmt.Sprintf("%d of %d replies", len(got), count)
	}
	return nil, fmt.Errorf("%w: %s to 0x%02X within %s", ErrTimeout, what, cmd, timeout)
}

// lostError is a read failure: the port went away after the write.
type lostError struct{ err error }

func (e *lostError) Error() string { return "port lost: " + e.err.Error() }
func (e *lostError) Unwrap() error { return e.err }

func (d *Device) request(cmd byte, payload []byte, expect []byte, count int) ([]proto.Frame, error) {
	timeout := d.Timeout
	if !idempotent[cmd] {
		timeout = d.WriteTimeout
	}
	fr, err := d.once(cmd, payload, expect, count, timeout)
	if err == nil {
		return fr, nil
	}
	var nak *proto.NakError
	if errors.As(err, &nak) {
		d.resync()
		return nil, err
	}
	var we *link.WriteError
	var lost *lostError
	switch {
	case errors.As(err, &we) && we.Sent == 0, idempotent[cmd] && (errors.As(err, &we) || errors.As(err, &lost)):
		// Safe to re-send: nothing left, or a query. Reopen (replug, CDC
		// self-heal) and verify the protocol again before trying once more.
		if rerr := d.link.Reopen(); rerr != nil {
			return nil, fmt.Errorf("%v; %w", err, rerr)
		}
		d.settle()
		if verr := d.checkVersion(); verr != nil {
			return nil, fmt.Errorf("after reconnect: %w", verr)
		}
		fr, err2 := d.once(cmd, payload, expect, count, timeout)
		if err2 != nil {
			d.resync()
			return nil, err2
		}
		return fr, nil
	case errors.As(err, &we) || errors.As(err, &lost):
		_ = d.link.Reopen()
		d.settle()
		return nil, &MayHaveActedError{err}
	default:
		d.resync()
		if !idempotent[cmd] && errors.Is(err, ErrTimeout) {
			return nil, &MayHaveActedError{err}
		}
		return nil, err
	}
}

// Ping returns the firmware build string.
func (d *Device) Ping() (string, error) {
	fr, err := d.request(proto.CmdPing, nil, []byte{proto.RspData}, 1)
	if err != nil {
		return "", err
	}
	return string(fr[0].Payload), nil
}

// ReadStatus fetches STATUS.
func (d *Device) ReadStatus() (proto.Status, error) {
	fr, err := d.request(proto.CmdStatus, nil, []byte{proto.RspStatus}, 1)
	if err != nil {
		return proto.Status{}, err
	}
	st, err := proto.ParseStatus(fr[0].Payload)
	if err == nil {
		d.Status = st
	}
	return st, err
}

// Meter returns one coherent multimeter reading.
func (d *Device) Meter() (proto.MeterReading, error) {
	fr, err := d.request(proto.CmdGetMeter, nil, []byte{proto.RspMeterFrame}, 1)
	if err != nil {
		return proto.MeterReading{}, err
	}
	return proto.ParseMeter(fr[0].Payload)
}

// Waveform returns one capture: a Waveform per channel in mask (bit0 CH1,
// bit1 CH2), CH1 first, all with the same frame id.
func (d *Device) Waveform(mask byte) ([]proto.Waveform, error) {
	if mask < 1 || mask > 3 {
		return nil, fmt.Errorf("channel mask %d: 1 = CH1, 2 = CH2, 3 = both", mask)
	}
	count := 1
	if mask == 3 {
		count = 2
	}
	fr, err := d.request(proto.CmdGetWaveform, []byte{mask}, []byte{proto.RspWaveformFrame}, count)
	if err != nil {
		return nil, err
	}
	out := make([]proto.Waveform, 0, count)
	for _, f := range fr {
		w, err := proto.ParseWaveform(f.Payload)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	want := []int{}
	for c := 0; c < 2; c++ {
		if mask&(1<<c) != 0 {
			want = append(want, c)
		}
	}
	for i, w := range out {
		if w.Channel != want[i] {
			return nil, &proto.ProtocolError{Msg: "channels arrived out of order or wrong"}
		}
		if w.FrameID != out[0].FrameID {
			return nil, &proto.ProtocolError{Msg: "channels of one request carry different frame ids: not one capture"}
		}
	}
	return out, nil
}

// State reads every setting.
func (d *Device) State() (proto.State, error) {
	fr, err := d.request(proto.CmdGetState, nil, []byte{proto.RspState}, 1)
	if err != nil {
		return proto.State{}, err
	}
	return proto.ParseState(fr[0].Payload)
}

// SetMode switches the device mode and returns the state after the switch.
func (d *Device) SetMode(mode byte) (proto.State, error) {
	fr, err := d.request(proto.CmdSetMode, []byte{mode}, []byte{proto.RspState}, 1)
	if err != nil {
		return proto.State{}, err
	}
	return proto.ParseState(fr[0].Payload)
}

// SetParam writes one key and returns the state read back after the write.
func (d *Device) SetParam(key byte, num float64) (proto.State, error) {
	payload, err := proto.EncodeSetParam(key, num)
	if err != nil {
		return proto.State{}, err
	}
	fr, err := d.request(proto.CmdSetParam, payload, []byte{proto.RspState}, 1)
	if err != nil {
		return proto.State{}, err
	}
	return proto.ParseState(fr[0].Payload)
}

// Action runs a device action.
func (d *Device) Action(action, arg byte) error {
	_, err := d.request(proto.CmdAction, []byte{action, arg}, []byte{proto.RspAck}, 1)
	return err
}

// Press injects one button press (ACKed only once it is really queued).
func (d *Device) Press(id byte) error {
	if id == proto.Buttons["POWER"] {
		return errors.New("POWER is not injectable (its handler reads the pin directly for the 3 s hold)")
	}
	_, err := d.request(proto.CmdButton, []byte{id}, []byte{proto.RspAck}, 1)
	return err
}

// readOnlyShell lines may be re-sent after a replug.
var readOnlyShell = map[string]bool{"version": true, "status": true, "uptime": true, "usbstat": true, "fwstat": true, "help": true}

// Shell runs one ASCII shell command on the same port and returns its output
// with the echo and prompt stripped. Terminated with CR only: the firmware
// treats CR and LF each as a line end, so CRLF would print a second prompt.
func (d *Device) Shell(line string, timeout time.Duration) (string, error) {
	if strings.ContainsAny(line, "\r\n") {
		return "", errors.New("one command per call")
	}
	out, err := d.shellOnce(line, timeout)
	if err == nil {
		return out, nil
	}
	var we *link.WriteError
	safe := (errors.As(err, &we) && we.Sent == 0) || readOnlyShell[strings.TrimSpace(line)]
	var lost *lostError
	if !(errors.As(err, &we) || errors.As(err, &lost)) {
		return "", err
	}
	if rerr := d.link.Reopen(); rerr != nil {
		return "", fmt.Errorf("%v; %w", err, rerr)
	}
	d.settle()
	if !safe {
		return "", &MayHaveActedError{err}
	}
	return d.shellOnce(line, timeout)
}

func (d *Device) shellOnce(line string, timeout time.Duration) (string, error) {
	_, _ = d.link.Drain(50*time.Millisecond, 300*time.Millisecond)
	if err := d.link.Write([]byte(line + "\r")); err != nil {
		return "", err
	}
	var acc []byte
	buf := make([]byte, 4096)
	deadline := time.Now().Add(timeout)
	var quietSince time.Time
	for time.Now().Before(deadline) {
		n, err := d.link.Read(buf)
		if err != nil {
			return "", &lostError{err}
		}
		if n > 0 {
			acc = append(acc, buf[:n]...)
			quietSince = time.Time{}
			continue
		}
		if bytes.HasSuffix(acc, []byte("> ")) {
			if quietSince.IsZero() {
				quietSince = time.Now()
			} else if time.Since(quietSince) > 100*time.Millisecond {
				return cleanShell(string(acc), line), nil
			}
		}
	}
	return "", fmt.Errorf("%w: shell: no prompt within %s", ErrTimeout, timeout)
}

func cleanShell(text, line string) string {
	text = strings.TrimPrefix(text, line)
	text = strings.Trim(text, "\r\n")
	for strings.HasSuffix(text, ">") || strings.HasSuffix(text, "> ") {
		i := strings.LastIndex(text, ">")
		text = strings.TrimRight(text[:i], "\r\n ")
	}
	return text
}
