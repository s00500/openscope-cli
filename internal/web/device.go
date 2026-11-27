package web

import (
	"bytes"
	"fmt"

	"github.com/s00500/openscope-cli/internal/device"
	"github.com/s00500/openscope-cli/internal/screenshot"
)

// Device is a real OpenScope as an Instrument.
type Device struct{ *device.Device }

var _ Instrument = Device{}

// ScreenPNG takes a screenshot the way the live view's S key does: on a
// running scope whose trace keeps tearing the capture, RUN is paused for the
// moment of the capture and restarted.
func (d Device) ScreenPNG(scale int) ([]byte, string, error) {
	res, err := screenshot.Capture(d.Device, screenshot.Options{Hold: true})
	if res.ResumeErr != nil {
		return nil, "", fmt.Errorf("RUN was paused for the capture and could not be restarted: %v", res.ResumeErr)
	}
	if err != nil {
		return nil, "", err
	}
	var buf bytes.Buffer
	if err := screenshot.WritePNG(&buf, res.Screen, scale); err != nil {
		return nil, "", err
	}
	note := ""
	if res.Held {
		note = "RUN paused for it"
	}
	return buf.Bytes(), note, nil
}
