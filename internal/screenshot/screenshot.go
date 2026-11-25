// Package screenshot takes a picture of the device's LCD and writes it as a
// PNG.
//
// The firmware's `screen dumpbin` reads the screen twice (once for the CRC,
// once to send it), so a screen that is redrawing between the passes arrives
// "torn". A static screen passes at once. A running scope rarely does, so
// Capture can pause RUN for the moment of the capture and resume it.
package screenshot

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/s00500/openscope-cli/internal/device"
	"github.com/s00500/openscope-cli/internal/proto"
)

// Options for Capture.
type Options struct {
	Region    []int // x y w h, nil = whole screen
	Tries     int   // attempts before and after pausing RUN (default 2)
	Hold      bool  // pause RUN on a running scope if the screen keeps changing
	AllowTorn bool  // accept a torn capture rather than fail
	Timeout   time.Duration
}

// Result is a capture and how it was obtained.
type Result struct {
	Screen    device.Screen
	Attempts  int
	Held      bool  // RUN was paused for the capture
	ResumeErr error // non-nil if RUN could not be restarted afterwards
}

// Capture takes one screenshot following Options.
func Capture(d *device.Device, opt Options) (Result, error) {
	if opt.Tries <= 0 {
		opt.Tries = 2
	}
	if opt.Timeout <= 0 {
		opt.Timeout = 10 * time.Second
	}
	var res Result
	var last *device.Screen
	try := func() (bool, error) {
		for i := 0; i < opt.Tries; i++ {
			res.Attempts++
			s, err := d.Screenshot(opt.Region, opt.Timeout)
			if err != nil {
				return false, err
			}
			if !s.Torn {
				res.Screen = s
				return true, nil
			}
			last = &s
		}
		return false, nil
	}

	ok, err := try()
	if err != nil || ok {
		return res, err
	}
	if opt.Hold && d.HasProtocol() {
		if st, err := d.State(); err == nil && st.Int(proto.KeyMode, -1) == 0 && st.Int(proto.KeyRunning, 0) == 1 {
			if _, err := d.SetParam(proto.KeyRunning, 0); err == nil {
				res.Held = true
				time.Sleep(250 * time.Millisecond) // let the last redraw land
				ok, err = try()
				if _, rerr := d.SetParam(proto.KeyRunning, 1); rerr != nil {
					res.ResumeErr = rerr
				}
				if err != nil || ok {
					return res, err
				}
			}
		}
	}
	if opt.AllowTorn && last != nil {
		res.Screen = *last
		return res, nil
	}
	why := "the screen kept changing"
	if res.Held {
		why += ", even with RUN paused"
	}
	return res, fmt.Errorf("%s (%d attempts): %w; --torn saves it anyway", why, res.Attempts, device.ErrScreenTorn)
}

// Image converts a capture to a paletted image, each pixel scale x scale.
func Image(s device.Screen, scale int) *image.Paletted {
	if scale < 1 {
		scale = 1
	}
	pal := make(color.Palette, len(device.ScreenPalette))
	for i, c := range device.ScreenPalette {
		pal[i] = rgb565(c)
	}
	img := image.NewPaletted(image.Rect(0, 0, s.W*scale, s.H*scale), pal)
	for y := 0; y < s.H; y++ {
		for x := 0; x < s.W; x++ {
			idx := s.Index(x, y)
			for dy := 0; dy < scale; dy++ {
				row := img.Pix[(y*scale+dy)*img.Stride:]
				for dx := 0; dx < scale; dx++ {
					row[x*scale+dx] = idx
				}
			}
		}
	}
	return img
}

func rgb565(c uint16) color.RGBA {
	r := uint8(uint32(c>>11&0x1F) * 255 / 31)
	g := uint8(uint32(c>>5&0x3F) * 255 / 63)
	b := uint8(uint32(c&0x1F) * 255 / 31)
	return color.RGBA{r, g, b, 0xFF}
}

// WritePNG encodes a capture.
func WritePNG(w io.Writer, s device.Screen, scale int) error {
	return png.Encode(w, Image(s, scale))
}

// Save writes a capture to path, or to DefaultName in dir when path is a
// directory or empty. It returns the path written.
func Save(path string, s device.Screen, scale int) (string, error) {
	switch fi, err := os.Stat(path); {
	case path == "":
		path = DefaultName(time.Now())
	case err == nil && fi.IsDir():
		path = filepath.Join(path, DefaultName(time.Now()))
	case strings.HasSuffix(path, "/"):
		if err := os.MkdirAll(path, 0o755); err != nil {
			return "", err
		}
		path = filepath.Join(path, DefaultName(time.Now()))
	}
	f, err := os.Create(path)
	if err != nil {
		return "", err
	}
	if err := WritePNG(f, s, scale); err != nil {
		f.Close()
		os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return path, nil
}

// DefaultName is openscope-YYYYMMDD-HHMMSS.png.
func DefaultName(t time.Time) string {
	return "openscope-" + t.Format("20060102-150405") + ".png"
}

// IsTorn reports whether err is a torn-capture refusal.
func IsTorn(err error) bool { return errors.Is(err, device.ErrScreenTorn) }
