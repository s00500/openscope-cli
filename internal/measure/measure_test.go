package measure

import (
	"math"
	"testing"

	"github.com/s00500/openscope-cli/internal/proto"
)

func square(n, period int) []byte {
	s := make([]byte, n)
	for i := range s {
		if (i % period) < period/2 {
			s[i] = 170
		} else {
			s[i] = 90
		}
	}
	return s
}

func TestPeriod(t *testing.T) {
	p, ok := Period(square(1024, 64), 4)
	if !ok || math.Abs(p-64) > 0.5 {
		t.Fatalf("period %v ok=%v, want 64", p, ok)
	}
	if _, ok := Period(make([]byte, 1024), 4); ok {
		t.Fatal("a flat record must have no period")
	}
	if _, ok := Period(square(100, 64), 4); ok {
		t.Fatal("less than two periods must have no period")
	}
}

func TestSummaryWithholdsWhatIsNotMeasured(t *testing.T) {
	w := proto.Waveform{FrameID: 7, Channel: 0, TimebaseIdx: 0x08, VdivIdx: 2, HeadSkip: 128,
		CountsPerDiv: 32, Samples: square(1024, 64)}
	s := Summarize(w)
	if s.N != 896 || s.Span != 80 {
		t.Fatalf("stats over the body: n=%d span=%d", s.N, s.Span)
	}
	if s.VppVolts != nil {
		t.Fatal("Vpp without a measured gain must be withheld")
	}
	if s.FrequencyHz != nil || s.PeriodSmp == nil {
		t.Fatal("frequency without a rate must be withheld, period kept in samples")
	}

	w.UVPerDiv, w.SampleRateHz = 1264486, 12490
	w.Flags = proto.WaveFlagVdivMeasured | proto.WaveFlagTBMeasured
	s = Summarize(w)
	if s.VppVolts == nil || math.Abs(*s.VppVolts-80*1.264486/32) > 1e-6 {
		t.Fatalf("Vpp = %v", s.VppVolts)
	}
	if s.FrequencyHz == nil || math.Abs(*s.FrequencyHz-12490.0/64) > 1 {
		t.Fatalf("freq = %v", s.FrequencyHz)
	}
}
