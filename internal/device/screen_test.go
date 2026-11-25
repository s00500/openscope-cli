package device

import (
	"errors"
	"fmt"
	"hash/crc32"
	"strings"
	"testing"
	"time"
)

// dump is what `screen dumpbin` prints for pix (w x h), with the header CRC
// taken over hdrPix (a first pass) and, if trailer, a trailer over pix.
func dump(w, h int, hdrPix, pix []byte, trailer bool) []byte {
	out := []byte(fmt.Sprintf("SCREENBIN x=0 y=0 w=%d h=%d format=indexed4 len=%d crc32=%08X\r\n",
		w, h, len(pix), crc32.ChecksumIEEE(hdrPix)))
	out = append(out, pix...)
	if trailer {
		out = append(out, fmt.Sprintf("\r\nSCREENBIN END crc32=%08X\r\n", crc32.ChecksumIEEE(pix))...)
	}
	return out
}

// pixels is a 4x2 test image; 0xAA bytes would confuse a frame decoder that
// was wrongly fed the binary payload.
func pixels() []byte { return []byte{0x12, 0xAA, 0x0F, 0xAA} }

func TestScreenshotClean(t *testing.T) {
	f := newFake()
	f.screen = func(string) []byte { return dump(4, 2, pixels(), pixels(), true) }
	d := open(t, f)
	s, err := d.Screenshot(nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if s.Torn || s.W != 4 || s.H != 2 || string(s.Pix) != string(pixels()) {
		t.Fatalf("screen = %+v", s)
	}
	if s.Index(0, 0) != 1 || s.Index(1, 0) != 2 || s.Index(3, 1) != 0xA {
		t.Fatalf("pixel unpacking is wrong: %d %d %d", s.Index(0, 0), s.Index(1, 0), s.Index(3, 1))
	}
	// the port is usable afterwards
	if _, err := d.State(); err != nil {
		t.Fatalf("state after screenshot: %v", err)
	}
}

func TestScreenshotTornIsMarkedNotHidden(t *testing.T) {
	f := newFake()
	first := []byte{0, 0, 0, 0}
	f.screen = func(string) []byte { return dump(4, 2, first, pixels(), true) }
	s, err := open(t, f).Screenshot(nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !s.Torn {
		t.Fatal("a capture whose header CRC differs was not marked torn")
	}
}

func TestScreenshotCorruptIsRefused(t *testing.T) {
	f := newFake()
	f.screen = func(string) []byte {
		out := dump(4, 2, pixels(), pixels(), true)
		i := strings.Index(string(out), "\r\n") + 2
		out[i] ^= 0xFF // flip a pixel byte in transit
		return out
	}
	_, err := open(t, f).Screenshot(nil, time.Second)
	if !errors.Is(err, ErrScreenCorrupt) {
		t.Fatalf("err = %v, want ErrScreenCorrupt", err)
	}
}

func TestScreenshotOldFirmwareMismatchIsRefused(t *testing.T) {
	f := newFake()
	f.screen = func(string) []byte { return dump(4, 2, []byte{9, 9, 9, 9}, pixels(), false) }
	_, err := open(t, f).Screenshot(nil, time.Second)
	if err == nil {
		t.Fatal("a mismatch without a trailer CRC was accepted")
	}
}

func TestScreenshotRegionRefused(t *testing.T) {
	f := newFake()
	f.screen = func(string) []byte { return []byte("Usage: screen dumpbin [x y w h]\r\n") }
	_, err := open(t, f).Screenshot([]int{300, 0, 100, 10}, time.Second)
	if err == nil || !strings.Contains(err.Error(), "region") {
		t.Fatalf("err = %v", err)
	}
}
