package screenshot

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image/png"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/s00500/openscope-cli/internal/device"
	"github.com/s00500/openscope-cli/internal/proto"
)

// scope is a fake device whose screen is torn while RUN is on.
type scope struct {
	mu      sync.Mutex
	dec     *proto.Decoder
	out     []byte
	text    []byte
	running byte
	mode    byte
	runLog  []byte // every running value written
	static  bool   // screen never changes
}

func frame(cmd byte, p []byte) []byte {
	out := []byte{proto.Sync, cmd, byte(len(p) >> 8), byte(len(p))}
	out = append(out, p...)
	return append(out, proto.Checksum(out[1:]))
}

func (s *scope) state() []byte {
	return []byte{proto.StateVersion, proto.KeyMode, 1, s.mode, proto.KeyRunning, 1, s.running}
}

func (s *scope) Name() string  { return "fake" }
func (s *scope) Close() error  { return nil }
func (s *scope) Reopen() error { return nil }
func (s *scope) Drain(time.Duration, time.Duration) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := s.out
	s.out = nil
	return o, nil
}
func (s *scope) Read(buf []byte) (int, error) {
	s.mu.Lock()
	n := copy(buf, s.out)
	s.out = s.out[n:]
	s.mu.Unlock()
	if n == 0 {
		time.Sleep(time.Millisecond)
	}
	return n, nil
}
func (s *scope) Write(data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, fr := range s.dec.Feed(data) {
		switch fr.Cmd {
		case proto.CmdStatus:
			p := make([]byte, 17)
			p[0] = proto.ProtoMajor
			binary.LittleEndian.PutUint16(p[4:], 4000)
			s.out = append(s.out, frame(proto.RspStatus, p)...)
		case proto.CmdGetState:
			s.out = append(s.out, frame(proto.RspState, s.state())...)
		case proto.CmdSetParam:
			if fr.Payload[0] == proto.KeyRunning {
				s.running = fr.Payload[1]
				s.runLog = append(s.runLog, s.running)
			}
			s.out = append(s.out, frame(proto.RspState, s.state())...)
		}
	}
	s.text = append(s.text, s.dec.TakeText()...)
	if i := bytes.IndexByte(s.text, '\r'); i >= 0 {
		line := string(s.text[:i])
		s.text = s.text[i+1:]
		s.out = append(s.out, line+"\r\n"...)
		if strings.HasPrefix(line, "screen dumpbin") {
			pix := []byte{0x01, 0x23, 0x45, 0x67}
			first := pix
			if s.running == 1 && !s.static {
				first = []byte{0, 0, 0, 0}
			}
			s.out = append(s.out, fmt.Sprintf("SCREENBIN x=0 y=0 w=4 h=2 format=indexed4 len=4 crc32=%08X\r\n", crc32.ChecksumIEEE(first))...)
			s.out = append(s.out, pix...)
			s.out = append(s.out, fmt.Sprintf("\r\nSCREENBIN END crc32=%08X\r\n", crc32.ChecksumIEEE(pix))...)
		}
		s.out = append(s.out, "> "...)
	}
	return nil
}

func dev(t *testing.T, s *scope) *device.Device {
	t.Helper()
	s.dec = proto.NewDecoder()
	d, err := device.New(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestRunningScopeIsPausedAndResumed(t *testing.T) {
	s := &scope{running: 1}
	res, err := Capture(dev(t, s), Options{Hold: true, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Held || res.Screen.Torn {
		t.Fatalf("held=%v torn=%v, want a clean capture taken with RUN paused", res.Held, res.Screen.Torn)
	}
	if string(s.runLog) != "\x00\x01" || s.running != 1 {
		t.Fatalf("running writes %v, now %d: RUN must be paused once and restarted", s.runLog, s.running)
	}
}

func TestNoHoldNeverTouchesTheDevice(t *testing.T) {
	s := &scope{running: 1}
	_, err := Capture(dev(t, s), Options{Hold: false, Timeout: time.Second})
	if !IsTorn(err) {
		t.Fatalf("err = %v, want a torn refusal", err)
	}
	if len(s.runLog) != 0 {
		t.Fatalf("RUN was written (%v) although hold is off", s.runLog)
	}
}

func TestTornAllowedIsSavedAsTorn(t *testing.T) {
	s := &scope{running: 1}
	res, err := Capture(dev(t, s), Options{AllowTorn: true, Timeout: time.Second})
	if err != nil || !res.Screen.Torn {
		t.Fatalf("err=%v torn=%v", err, res.Screen.Torn)
	}
}

func TestStaticScreenNeedsNoHold(t *testing.T) {
	s := &scope{running: 1, static: true}
	res, err := Capture(dev(t, s), Options{Hold: true, Timeout: time.Second})
	if err != nil || res.Held || res.Attempts != 1 {
		t.Fatalf("err=%v held=%v attempts=%d", err, res.Held, res.Attempts)
	}
}

func TestMeterModeIsNotPaused(t *testing.T) {
	s := &scope{running: 1, mode: 1}
	_, err := Capture(dev(t, s), Options{Hold: true, Timeout: time.Second})
	if !IsTorn(err) || len(s.runLog) != 0 {
		t.Fatalf("err=%v runLog=%v: only a running scope may be paused", err, s.runLog)
	}
}

func TestPNG(t *testing.T) {
	sc := device.Screen{W: 4, H: 2, Pix: []byte{0x01, 0x23, 0x45, 0x67}}
	var b bytes.Buffer
	if err := WritePNG(&b, sc, 3); err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(&b)
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != 12 || img.Bounds().Dy() != 6 {
		t.Fatalf("size %v", img.Bounds())
	}
	// pixel (1,0) is palette index 1 = white; (0,1) is index 4 = blue
	if r, g, b, _ := img.At(3, 0).RGBA(); r>>8 != 255 || g>>8 != 255 || b>>8 != 255 {
		t.Fatalf("(1,0) = %d %d %d, want white", r>>8, g>>8, b>>8)
	}
	if r, g, b, _ := img.At(0, 3).RGBA(); r != 0 || g != 0 || b>>8 != 255 {
		t.Fatalf("(0,1) = %d %d %d, want blue", r>>8, g>>8, b>>8)
	}
}
