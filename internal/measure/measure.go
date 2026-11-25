// Package measure computes honest summaries of a capture: statistics over the
// record body only, a period from level crossings, and volts or hertz only
// where the instrument reported a measured gain or rate. A value that cannot
// be backed is withheld with the reason, never guessed (same rules as
// Waveform.summary() in the Python host, PR #47).
package measure

import (
	"fmt"

	"github.com/s00500/openscope-cli/internal/proto"
)

// Summary of one channel of one capture.
type Summary struct {
	Channel     string   `json:"channel"`
	FrameID     uint32   `json:"frame_id"`
	N           int      `json:"n"`
	Min         int      `json:"min_counts"`
	Max         int      `json:"max_counts"`
	Mean        float64  `json:"mean_counts"`
	Span        int      `json:"span_counts"`
	Clipped     bool     `json:"clipped"`
	VppVolts    *float64 `json:"vpp_volts"`
	VppNote     string   `json:"vpp_note"`
	PeriodSmp   *float64 `json:"period_samples"`
	FrequencyHz *float64 `json:"frequency_hz"`
	FreqNote    string   `json:"frequency_note"`
}

// Summarize describes w's body.
func Summarize(w proto.Waveform) Summary {
	s := Summary{Channel: w.ChannelName(), FrameID: w.FrameID}
	body := w.Body()
	s.N = len(body)
	if len(body) == 0 {
		s.VppNote = "no samples outside the record-head defect"
		return s
	}
	lo, hi, sum := 255, 0, 0
	for _, b := range body {
		v := int(b)
		if v < lo {
			lo = v
		}
		if v > hi {
			hi = v
		}
		sum += v
	}
	s.Min, s.Max, s.Span = lo, hi, hi-lo
	s.Mean = float64(sum) / float64(len(body))
	s.Clipped = lo == 0 || hi == 255
	if k := w.VoltsPerCount(); k > 0 {
		v := float64(hi-lo) * k
		s.VppVolts = &v
		s.VppNote = "gain " + w.VdivTier() + " on bench unit #1; zero point uncalibrated"
	} else {
		s.VppNote = fmt.Sprintf("range %d has no measured volts/div: raw counts only", w.VdivIdx)
	}
	if p, ok := Period(body, 4); ok {
		s.PeriodSmp = &p
		switch {
		case w.SampleRateHz > 0:
			f := float64(w.SampleRateHz) / p
			s.FrequencyHz = &f
			s.FreqNote = "timebase rate " + w.TimebaseTier()
		case w.TimebaseDisagrees():
			s.FreqNote = "display and hardware timebase disagree: rate withheld"
		default:
			s.FreqNote = fmt.Sprintf("code 0x%02X has no trustworthy sample rate: period in samples only", w.TimebaseIdx)
		}
	} else {
		s.FreqNote = "no repeating crossings (flat, noise, or < 2 periods)"
	}
	return s
}

// Period is the mean period in samples between rising crossings of the
// midpoint, with a quarter-span hysteresis so noise near the level cannot add
// crossings, and linear interpolation between samples. ok is false for a flat
// record (span < minSpan) or fewer than two full periods.
func Period(samples []byte, minSpan int) (float64, bool) {
	if len(samples) < 3 {
		return 0, false
	}
	lo, hi := 255, 0
	for _, b := range samples {
		if int(b) < lo {
			lo = int(b)
		}
		if int(b) > hi {
			hi = int(b)
		}
	}
	if hi-lo < minSpan {
		return 0, false
	}
	mid := float64(lo+hi) / 2
	hyst := float64(hi-lo) / 4
	armed := false
	var cross []float64
	for i := 1; i < len(samples); i++ {
		a, b := float64(samples[i-1]), float64(samples[i])
		if b <= mid-hyst {
			armed = true
		}
		if armed && a < mid && mid <= b {
			cross = append(cross, float64(i-1)+(mid-a)/(b-a))
			armed = false
		}
	}
	if len(cross) < 3 {
		return 0, false
	}
	return (cross[len(cross)-1] - cross[0]) / float64(len(cross)-1), true
}
