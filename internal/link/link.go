// Package link finds the OpenScope CDC port, opens it, and survives it going
// away. It is the only layer that knows about USB.
//
// Rules from remote_protocol.md §2.4: "no device" is a normal outcome, device
// paths are not stable, and the port may vanish (IAP flash, reboot, or the
// firmware's CDC self-heal from issue #39, which the host sees as a replug).
package link

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.bug.st/serial"
	"go.bug.st/serial/enumerator"
)

// The app's CDC shell enumerates as the Artery virtual COM port.
const (
	VID = "2E3C"
	PID = "5740"
)

var fallbackGlobs = []string{"/dev/cu.usbmodem*", "/dev/ttyACM*"}

// ErrNoDevice means no OpenScope port was found or it could not be opened.
var ErrNoDevice = errors.New("no OpenScope found")

// ErrBusy means the port exists but another process has it open.
var ErrBusy = errors.New("port in use by another process (only one client at a time; is `openscope live` running?)")

// Port is one candidate port.
type Port struct {
	Name   string `json:"name"`
	Serial string `json:"serial,omitempty"`
	ByID   bool   `json:"matched_vid_pid"` // false = fallback glob, identity unverified
}

// Candidates lists OpenScope ports by USB VID:PID. On macOS the /dev/cu.*
// node is preferred over /dev/tty.* (tty.* blocks on carrier detect). If the
// USB listing itself fails, the usual globs are returned, flagged unverified.
func Candidates() ([]Port, error) {
	list, err := enumerator.GetDetailedPortsList()
	if err != nil {
		var out []Port
		for _, g := range fallbackGlobs {
			hits, _ := filepath.Glob(g)
			sort.Strings(hits)
			for _, h := range hits {
				out = append(out, Port{Name: h})
			}
		}
		return out, fmt.Errorf("USB port listing failed (%v); using name globs", err)
	}
	var cu, other []Port
	for _, p := range list {
		if !p.IsUSB || !strings.EqualFold(p.VID, VID) || !strings.EqualFold(p.PID, PID) {
			continue
		}
		pp := Port{Name: p.Name, Serial: p.SerialNumber, ByID: true}
		if strings.HasPrefix(p.Name, "/dev/tty.") {
			other = append(other, pp)
		} else {
			cu = append(cu, pp)
		}
	}
	sort.Slice(cu, func(i, j int) bool { return cu[i].Name < cu[j].Name })
	if len(cu) > 0 {
		return cu, nil
	}
	return other, nil
}

// LookedWhere describes the search, for "no device" messages.
func LookedWhere() string { return fmt.Sprintf("USB %s:%s (AT32 virtual COM port)", VID, PID) }

// Link is a byte pipe over a serial port with reopen-on-loss.
type Link struct {
	requested string
	Port      string
	port      serial.Port
	Reopens   int
	// ReopenWait is how long Reopen waits for the port to come back.
	ReopenWait time.Duration
}

// Open opens the given port, or the first candidate when port is "".
func Open(port string) (*Link, error) {
	l := &Link{requested: port, ReopenWait: 6 * time.Second}
	if err := l.open(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Link) open() error {
	name := l.requested
	if name == "" {
		ports, _ := Candidates()
		if len(ports) == 0 {
			return fmt.Errorf("%w on %s", ErrNoDevice, LookedWhere())
		}
		name = ports[0].Name
	}
	// Exclusive (go.bug.st/serial sets TIOCEXCL): the protocol has no request
	// ids, so a second process on the port would steal this one's replies.
	p, err := serial.Open(name, &serial.Mode{BaudRate: 115200})
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "busy") {
			return fmt.Errorf("cannot open %s: %w", name, ErrBusy)
		}
		return fmt.Errorf("%w: cannot open %s: %v", ErrNoDevice, name, err)
	}
	// The firmware records DTR (issue #39): a raised DTR is "host listening".
	_ = p.SetDTR(true)
	if err := p.SetReadTimeout(50 * time.Millisecond); err != nil {
		p.Close()
		return fmt.Errorf("%w: %s: %v", ErrNoDevice, name, err)
	}
	l.port = p
	l.Port = name
	return nil
}

// Name is the device node in use.
func (l *Link) Name() string { return l.Port }

// Close closes the port.
func (l *Link) Close() error {
	if l.port == nil {
		return nil
	}
	err := l.port.Close()
	l.port = nil
	return err
}

// Reopen waits for the port to come back after it vanished (any path).
func (l *Link) Reopen() error {
	l.Close()
	deadline := time.Now().Add(l.ReopenWait)
	var last error
	for time.Now().Before(deadline) {
		if last = l.open(); last == nil {
			l.Reopens++
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("device did not come back within %s (%v)", l.ReopenWait, last)
}

// WriteError reports how far a failed write got. Sent == 0 means nothing
// reached the OS, so the request is safe to re-send; anything else may have
// reached the device.
type WriteError struct {
	Sent int
	Err  error
}

func (e *WriteError) Error() string {
	return fmt.Sprintf("write failed after %d bytes: %v", e.Sent, e.Err)
}
func (e *WriteError) Unwrap() error { return e.Err }

// Write sends all of data.
func (l *Link) Write(data []byte) error {
	if l.port == nil {
		return &WriteError{0, errors.New("port closed")}
	}
	sent := 0
	for sent < len(data) {
		n, err := l.port.Write(data[sent:])
		sent += n
		if err != nil {
			return &WriteError{sent, err}
		}
		if n == 0 {
			return &WriteError{sent, errors.New("short write")}
		}
	}
	return nil
}

// Read returns whatever arrived within the read timeout (possibly nothing).
// An error means the port is gone.
func (l *Link) Read(buf []byte) (int, error) {
	if l.port == nil {
		return 0, errors.New("port closed")
	}
	n, err := l.port.Read(buf)
	if err != nil {
		return n, err
	}
	return n, nil
}

// Drain swallows whatever the device is still saying (banner, old output)
// until it has been quiet for `quiet`, or maxWait passes.
func (l *Link) Drain(quiet, maxWait time.Duration) ([]byte, error) {
	var out []byte
	buf := make([]byte, 4096)
	start := time.Now()
	last := start
	for time.Since(start) < maxWait {
		n, err := l.Read(buf)
		if err != nil {
			return out, err
		}
		if n > 0 {
			out = append(out, buf[:n]...)
			last = time.Now()
		} else if time.Since(last) >= quiet {
			break
		}
	}
	return out, nil
}
