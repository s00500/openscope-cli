package device

import (
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"regexp"
	"strconv"
	"time"
)

// Screen is one capture of the LCD from the firmware's `screen dumpbin`: the
// 4-bit indexed shadow of every pixel written to the panel, rounded to the
// 16-colour palette in lcd.c. Close to the panel, not pixel-exact.
type Screen struct {
	X, Y, W, H int
	// Pix holds (W+1)/2 bytes per row, the left pixel in the high nibble.
	Pix []byte
	// Torn: the bytes arrived intact (they match the trailer CRC) but the
	// screen changed between the device's two passes, so rows can come from
	// different frames.
	Torn bool
}

// Index is the palette index of pixel (x, y), relative to the capture.
func (s Screen) Index(x, y int) uint8 {
	b := s.Pix[y*((s.W+1)/2)+x/2]
	if x&1 == 1 {
		return b & 0x0F
	}
	return b >> 4
}

// ScreenPalette is lcd.c's lcd_shadow_palette[] in index order (RGB565).
var ScreenPalette = [16]uint16{
	0x0000, 0xFFFF, 0xF800, 0x07E0, 0x001F, 0xFFE0, 0x07FF, 0xF81F,
	0x2104, 0x8410, 0xFCA0, 0x055F, 0x2945, 0x18C3, 0x3186, 0x6BB0,
}

var (
	screenHdr = regexp.MustCompile(`SCREENBIN x=(\d+) y=(\d+) w=(\d+) h=(\d+) format=indexed4 len=(\d+) crc32=([0-9A-F]{8})\r\n`)
	screenEnd = regexp.MustCompile(`SCREENBIN END crc32=([0-9A-F]{8})\r\n`)

	// ErrScreenTorn is a capture whose rows may come from different frames.
	ErrScreenTorn = errors.New("the screen changed during the transfer")
	// ErrScreenCorrupt is a capture whose bytes match neither CRC.
	ErrScreenCorrupt = errors.New("screen dump corrupt in transit")
)

// Screenshot runs `screen dumpbin` and returns the LCD shadow. region is
// x, y, w, h, or nil for the whole 320x240 panel.
//
// The device sends a CRC of a first pass in the header and a CRC of the bytes
// it actually sent in a trailer. Header match: a clean frame. Trailer match
// only: intact transfer of a screen that changed meanwhile (Torn). Neither:
// ErrScreenCorrupt, and nothing is returned. Firmware without the trailer
// can only tell "clean" from "not clean".
func (d *Device) Screenshot(region []int, timeout time.Duration) (Screen, error) {
	cmd := "screen dumpbin"
	if region != nil {
		if len(region) != 4 {
			return Screen{}, errors.New("region is x y w h")
		}
		cmd += fmt.Sprintf(" %d %d %d %d", region[0], region[1], region[2], region[3])
	}
	_, _ = d.link.Drain(50*time.Millisecond, 300*time.Millisecond)
	if err := d.link.Write([]byte(cmd + "\r")); err != nil {
		return Screen{}, err
	}

	var acc []byte
	buf := make([]byte, 8192)
	deadline := time.Now().Add(timeout)
	read := func() error {
		n, err := d.link.Read(buf)
		if err != nil {
			return &lostError{err}
		}
		acc = append(acc, buf[:n]...)
		return nil
	}

	// header
	var m []int
	for {
		if m = screenHdr.FindSubmatchIndex(acc); m != nil {
			break
		}
		if bytes.Contains(acc, []byte("Usage: screen dumpbin")) {
			return Screen{}, errors.New("the device refused the region (it must fit inside 320x240)")
		}
		if bytes.Contains(acc, []byte("Unknown command")) {
			return Screen{}, errors.New("this firmware has no `screen dumpbin`")
		}
		if time.Now().After(deadline) {
			return Screen{}, fmt.Errorf("%w: no SCREENBIN header within %s", ErrTimeout, timeout)
		}
		if err := read(); err != nil {
			return Screen{}, err
		}
	}
	num := func(i int) int { v, _ := strconv.Atoi(string(acc[m[2*i]:m[2*i+1]])); return v }
	s := Screen{X: num(1), Y: num(2), W: num(3), H: num(4)}
	n := num(5)
	hdrCRC, _ := strconv.ParseUint(string(acc[m[12]:m[13]]), 16, 32)
	if s.W <= 0 || s.H <= 0 || n != (s.W+1)/2*s.H {
		return Screen{}, fmt.Errorf("SCREENBIN header is inconsistent (%dx%d, len %d)", s.W, s.H, n)
	}
	acc = acc[m[1]:]

	// pixels
	for len(acc) < n {
		if time.Now().After(deadline) {
			return Screen{}, fmt.Errorf("%w: short screen dump, %d of %d bytes", ErrTimeout, len(acc), n)
		}
		if err := read(); err != nil {
			return Screen{}, err
		}
	}
	s.Pix = append([]byte(nil), acc[:n]...)
	acc = acc[n:]
	got := crc32.ChecksumIEEE(s.Pix)

	// trailer, then the prompt. Older firmware ends with the prompt alone.
	var trailer *uint64
	tail := time.Now().Add(time.Second)
	for time.Now().Before(tail) && time.Now().Before(deadline) {
		if t := screenEnd.FindSubmatch(acc); t != nil {
			v, _ := strconv.ParseUint(string(t[1]), 16, 32)
			trailer = &v
			break
		}
		if bytes.HasSuffix(bytes.TrimRight(acc, " "), []byte(">")) {
			break
		}
		if err := read(); err != nil {
			return Screen{}, err
		}
	}
	_, _ = d.link.Drain(50*time.Millisecond, 500*time.Millisecond)

	switch {
	case uint64(got) == hdrCRC:
		return s, nil
	case trailer != nil && uint64(got) == *trailer:
		s.Torn = true
		return s, nil
	case trailer != nil:
		return Screen{}, fmt.Errorf("%w: received %08X, device sent %08X", ErrScreenCorrupt, got, *trailer)
	}
	return Screen{}, fmt.Errorf("CRC mismatch (received %08X, header %08X) and this firmware sends no trailer CRC, "+
		"so a changing screen and a corrupt transfer look the same: %w", got, hdrCRC, ErrScreenCorrupt)
}

// HasProtocol reports whether the binary protocol answers, checking once.
// A Device from Open/New already has; one from OpenShell checks now.
func (d *Device) HasProtocol() bool {
	if !d.protoChecked {
		d.protoChecked = true
		d.protoOK = d.checkVersion() == nil
	}
	return d.protoOK
}
