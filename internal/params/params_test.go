package params

import (
	"testing"

	"github.com/s00500/openscope-cli/internal/proto"
)

func TestEveryParamHasAWireContract(t *testing.T) {
	seen := map[byte]string{}
	for _, p := range All {
		ki, ok := proto.LookupKey(p.Key)
		if !ok {
			t.Errorf("%s: key 0x%02X not in the protocol key table", p.Name, p.Key)
			continue
		}
		if prev, dup := seen[p.Key]; dup {
			t.Errorf("%s and %s share key 0x%02X", prev, p.Name, p.Key)
		}
		seen[p.Key] = p.Name
		if p.Kind == Float && ki.Type != proto.VTF32 {
			t.Errorf("%s: float param on a non-f32 key", p.Name)
		}
		if p.Kind != Float && ki.Type == proto.VTF32 {
			t.Errorf("%s: f32 key not shown as float", p.Name)
		}
		if p.NeedMode != "" && !ki.Writable {
			t.Errorf("%s: a mode requirement on a read-only key is meaningless", p.Name)
		}
	}
}

func TestParse(t *testing.T) {
	cases := []struct {
		name, in string
		want     float64
	}{
		{"trig.mode", "normal", 1},
		{"trig.mode", "2", 2},
		{"theme", "night-red", 3},
		{"theme", "nightred", 3},
		{"running", "stop", 0},
		{"ch1.enabled", "on", 1},
		{"timebase", "0x10", 16},
		{"timebase", "16", 16},
		{"trig.level", "-37", -37},
		{"sg.freq", "2.5k", 2500},
		{"sg.freq", "1kHz", 1000},
		{"sg.amp", "1.2Vpp", 1.2},
		{"sg.offset", "-250m", -0.25},
		{"meter.function", "ohm", 6},
		{"CH2.Coupling", "AC", 1},
	}
	for _, c := range cases {
		p, ok := Find(c.name)
		if !ok {
			t.Fatalf("param %s not found", c.name)
		}
		got, err := p.Parse(c.in)
		if err != nil || got != c.want {
			t.Errorf("%s %q = %v, %v; want %v", c.name, c.in, got, err, c.want)
		}
	}
	for _, c := range [][2]string{{"trig.mode", "sometimes"}, {"running", "maybe"}, {"timebase", "0xZZ"}, {"sg.freq", "fast"}, {"trig.level", "1.5"}} {
		p, _ := Find(c[0])
		if _, err := p.Parse(c[1]); err == nil {
			t.Errorf("%s %q parsed", c[0], c[1])
		}
	}
}

func TestFormatRoundTrip(t *testing.T) {
	p, _ := Find("trig.edge")
	if got := p.Format(proto.Value{Type: proto.VTU8, Int: 1}); got != "falling" {
		t.Errorf("edge 1 = %q", got)
	}
	p, _ = Find("timebase")
	if got := p.Format(proto.Value{Type: proto.VTU8, Int: 16}); got != "0x10" {
		t.Errorf("timebase 16 = %q", got)
	}
	p, _ = Find("theme")
	if got := p.Format(proto.Value{Type: proto.VTU8, Int: 9}); got != "?9" {
		t.Errorf("out-of-range enum shown as %q, want a visible ?9", got)
	}
}

func TestMatch(t *testing.T) {
	if n := len(Match("ch2")); n != 8 {
		t.Errorf("ch2.* = %d params, want 8", n)
	}
	if n := len(Match("")); n != len(All) {
		t.Errorf("empty prefix = %d, want all %d", n, len(All))
	}
}

func TestSecondsPerDiv(t *testing.T) {
	if got := SecondsPerDiv(12490); got < 2.56e-3 || got > 2.57e-3 {
		t.Errorf("12490 S/s -> %v s/div, want ~2.562 ms", got)
	}
	if SecondsPerDiv(0) != 0 {
		t.Error("no rate must give no s/div")
	}
}
