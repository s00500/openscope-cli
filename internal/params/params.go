// Package params maps human names ("ch1.vdiv", "trig.mode") to protocol keys,
// and parses and formats their values. The device is the source of truth for
// every value; this package only translates.
package params

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/s00500/openscope-cli/internal/proto"
)

// Kind is how a value is shown and parsed.
type Kind int

const (
	Int Kind = iota
	Bool
	Enum
	Float
	Hex // shown as 0xNN, parsed as hex or decimal
)

// Param describes one setting.
type Param struct {
	Name     string
	Key      byte
	Kind     Kind
	Enum     []string // index -> label (Enum only)
	Unit     string
	Section  string
	Help     string
	NeedMode string // mode the device requires for a write ("" = any)
	Prec     int    // significant digits for Float (0 = 6)
	// Min and Max are the range the firmware accepts for an Int, Hex or Float
	// setting; both 0 means no known range.
	Min, Max float64
}

// Bounded reports whether the setting has a known range.
func (p Param) Bounded() bool { return p.Min != 0 || p.Max != 0 }

// Writable reports whether the device accepts writes to this key.
func (p Param) Writable() bool {
	ki, ok := proto.LookupKey(p.Key)
	return ok && ki.Writable
}

var (
	themes      = []string{"dark-blue", "classic-green", "high-contrast", "night-red"}
	startups    = []string{"scope", "meter"}
	mathOps     = []string{"add", "sub", "mul", "inv-a", "inv-b"}
	tiers       = []string{"none", "provisional", "measured"}
	views       = []string{"time", "fft", "split", "waterfall", "xy"}
	graticules  = []string{"autofit", "true"}
	trigModes   = []string{"auto", "normal", "single"}
	trigEdges   = []string{"rising", "falling"}
	channels    = []string{"ch1", "ch2"}
	couplings   = []string{"dc", "ac", "gnd"}
	probes      = []string{"x1", "x10"}
	meterFuncs  = []string{"dcv", "acv", "dcma", "dca", "acma", "aca", "ohm", "continuity", "diode", "cap", "temp"}
	meterLayout = []string{"big", "graph", "stats", "fuse", "limits"}
	// Stock V1.2.0's thirteen, in its order (firmware siggen_wave.h). Firmware
	// before the DAC2 generator had eight different ones under the same key.
	waves = []string{"sine", "square", "sawtooth", "half-wave", "full-wave", "step", "rev-step",
		"exp-rise", "exp-fall", "dc", "multi-tone", "sinc", "lorentz"}
)

// All is every known setting, in display order.
var All []Param

func init() {
	add := func(p Param) { All = append(All, p) }
	sys, sc, me, sg := "system", "scope", "meter", "siggen"

	add(Param{Name: "mode", Key: proto.KeyMode, Kind: Enum, Enum: proto.ModeNames, Section: sys, Help: "device mode (set with `openscope mode`)"})
	add(Param{Name: "theme", Key: proto.KeyTheme, Kind: Enum, Enum: themes, Section: sys})
	add(Param{Name: "startup", Key: proto.KeyStartup, Kind: Enum, Enum: startups, Section: sys, Help: "mode at power-on"})
	add(Param{Name: "math", Key: proto.KeyMath, Kind: Bool, Section: sys, Help: "math channel"})
	add(Param{Name: "math.op", Key: proto.KeyMathOp, Kind: Enum, Enum: mathOps, Section: sys})
	add(Param{Name: "persist", Key: proto.KeyPersist, Kind: Bool, Section: sys, Help: "trace persistence"})
	add(Param{Name: "capture.gen", Key: proto.KeyFrameGen, Kind: Int, Section: sc, Help: "generation of the latest committed capture (0 = none)"})

	add(Param{Name: "timebase", Key: proto.KeyTimebase, Kind: Hex, Section: sc, NeedMode: "scope", Help: "timebase code 0x00-0x14 (reg 0x01)", Min: 0, Max: 0x14})
	add(Param{Name: "timebase.hw", Key: proto.KeyTimebaseHW, Kind: Hex, Section: sc, Help: "code in force in the FPGA"})
	add(Param{Name: "sample_rate", Key: proto.KeySampleRate, Kind: Int, Unit: "S/s", Section: sc, Help: "bench-measured; 0 = no trustworthy rate"})
	add(Param{Name: "sample_rate.tier", Key: proto.KeyRateTier, Kind: Enum, Enum: tiers, Section: sc})
	add(Param{Name: "running", Key: proto.KeyRunning, Kind: Bool, Section: sc, Help: "RUN / STOP"})
	add(Param{Name: "view", Key: proto.KeyView, Kind: Enum, Enum: views, Section: sc, NeedMode: "scope"})
	add(Param{Name: "graticule", Key: proto.KeyGraticule, Kind: Enum, Enum: graticules, Section: sc, Help: "autofit or true volts/div"})
	add(Param{Name: "softtrig", Key: proto.KeySofttrig, Kind: Bool, Section: sc, Help: "software display trigger"})
	add(Param{Name: "counts_per_div", Key: proto.KeyCountsPerDiv, Kind: Int, Section: sc})
	add(Param{Name: "trig.mode", Key: proto.KeyTrigMode, Kind: Enum, Enum: trigModes, Section: sc})
	add(Param{Name: "trig.edge", Key: proto.KeyTrigEdge, Kind: Enum, Enum: trigEdges, Section: sc})
	add(Param{Name: "trig.source", Key: proto.KeyTrigSource, Kind: Enum, Enum: channels, Section: sc})
	add(Param{Name: "trig.level", Key: proto.KeyTrigLevel, Kind: Int, Section: sc, NeedMode: "scope", Help: "-100..100", Min: -100, Max: 100})
	add(Param{Name: "trig.x", Key: proto.KeyTrigX, Kind: Int, Section: sc, Help: "trigger column 8..312", Min: 8, Max: 312})
	add(Param{Name: "trig.code", Key: proto.KeyTrigCode, Kind: Hex, Section: sc, Help: "reg 0x08 code in force"})
	add(Param{Name: "trig.volts", Key: proto.KeyTrigVolts, Kind: Float, Unit: "V", Section: sc, Prec: 4,
		Help: "trigger level in volts at the source's probe tip (EXP-89); absent without calibration"})
	add(Param{Name: "trig.state", Key: proto.KeyTrigState, Kind: Enum, Enum: []string{"auto", "trigd", "wait", "armed", "done"}, Section: sc, Help: "what the trigger chip shows"})
	add(Param{Name: "readout", Key: proto.KeyReadout, Kind: Enum, Enum: []string{"basic", "levels", "timing"}, Section: sc, NeedMode: "scope", Help: "measurement strip preset"})
	add(Param{Name: "active_ch", Key: proto.KeyActiveCh, Kind: Enum, Enum: channels, Section: sc, Help: "channel the device's UP/DOWN adjust"})
	for c := 0; c < 2; c++ {
		n := fmt.Sprintf("ch%d", c+1)
		add(Param{Name: n + ".enabled", Key: proto.KeyCh(c, proto.KeyChEnabled), Kind: Bool, Section: sc})
		add(Param{Name: n + ".vdiv", Key: proto.KeyCh(c, proto.KeyChVdiv), Kind: Int, Section: sc, NeedMode: "scope", Help: "frontend range 0..9", Min: 0, Max: 9})
		add(Param{Name: n + ".coupling", Key: proto.KeyCh(c, proto.KeyChCoupling), Kind: Enum, Enum: couplings, Section: sc, NeedMode: "scope", Help: "dc / ac (gnd has no hardware path)"})
		add(Param{Name: n + ".probe", Key: proto.KeyCh(c, proto.KeyChProbe), Kind: Enum, Enum: probes, Section: sc})
		add(Param{Name: n + ".uv_per_div", Key: proto.KeyCh(c, proto.KeyChUVPerDiv), Kind: Int, Unit: "uV/div", Section: sc, Help: "bench-measured gain; 0 = none"})
		add(Param{Name: n + ".vdiv.tier", Key: proto.KeyCh(c, proto.KeyChVdivTier), Kind: Enum, Enum: tiers, Section: sc})
		add(Param{Name: n + ".position", Key: proto.KeyCh(c, proto.KeyChPosition), Kind: Int, Section: sc, Min: -130, Max: 130,
			Help: "vertical position, LCD rows up: 26 per division (MOVE > Position)"})
		add(Param{Name: n + ".zero", Key: proto.KeyCh(c, proto.KeyChZero), Kind: Float, Unit: "counts", Section: sc, Prec: 4,
			Help: "where 0 V lands in record counts (EXP-89); absent without calibration"})
	}

	add(Param{Name: "meter.function", Key: proto.KeyMeterFunction, Kind: Enum, Enum: meterFuncs, Section: me, NeedMode: "meter"})
	add(Param{Name: "meter.layout", Key: proto.KeyMeterLayout, Kind: Enum, Enum: meterLayout, Section: me, NeedMode: "meter"})
	add(Param{Name: "meter.rel", Key: proto.KeyMeterRel, Kind: Bool, Section: me, NeedMode: "meter", Help: "relative mode"})
	add(Param{Name: "meter.hold", Key: proto.KeyMeterHold, Kind: Bool, Section: me, NeedMode: "meter"})

	add(Param{Name: "sg.wave", Key: proto.KeySGWave, Kind: Enum, Enum: waves, Section: sg, NeedMode: "siggen"})
	add(Param{Name: "sg.freq", Key: proto.KeySGFreq, Kind: Float, Unit: "Hz", Section: sg, NeedMode: "siggen", Help: "1..50k, whole hertz (device rounds and clamps)", Min: 1, Max: 50000})
	add(Param{Name: "sg.amp", Key: proto.KeySGAmp, Kind: Float, Unit: "V", Section: sg, NeedMode: "siggen", Help: "peak level 0..3.0 in 0.1 V steps; the output spans 0..amp", Min: 0, Max: 3})
	add(Param{Name: "sg.offset", Key: proto.KeySGOffset, Kind: Float, Unit: "V", Section: sg, Help: "always 0: the generator has no offset"})
	add(Param{Name: "sg.duty", Key: proto.KeySGDuty, Kind: Int, Unit: "%", Section: sg, NeedMode: "siggen", Help: "0..100, square and sawtooth only", Min: 0, Max: 100})
	add(Param{Name: "sg.output", Key: proto.KeySGOutput, Kind: Bool, Section: sg, NeedMode: "siggen", Help: "the generator keeps running in every mode"})
	add(Param{Name: "sg.freq.actual", Key: proto.KeySGFreqActual, Kind: Float, Unit: "Hz", Section: sg, Prec: 8, Help: "what TMR7 really produces; 0 while off"})
}

// Find returns the setting with this name (case-insensitive, '_' == '-').
func Find(name string) (Param, bool) {
	n := normalize(name)
	for _, p := range All {
		if normalize(p.Name) == n {
			return p, true
		}
	}
	return Param{}, false
}

// ByKey returns the setting with this protocol key.
func ByKey(k byte) (Param, bool) {
	for _, p := range All {
		if p.Key == k {
			return p, true
		}
	}
	return Param{}, false
}

// Match returns every setting whose name starts with prefix ("" = all).
func Match(prefix string) []Param {
	n := normalize(prefix)
	var out []Param
	for _, p := range All {
		pn := normalize(p.Name)
		if n == "" || pn == n || strings.HasPrefix(pn, n+".") || strings.HasPrefix(pn, n) {
			out = append(out, p)
		}
	}
	return out
}

// Names lists every setting name, sorted.
func Names() []string {
	var n []string
	for _, p := range All {
		n = append(n, p.Name)
	}
	sort.Strings(n)
	return n
}

func normalize(s string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), "-", "_")
}

// Parse turns user text into the number sent on the wire.
func (p Param) Parse(s string) (float64, error) {
	t := strings.ToLower(strings.TrimSpace(s))
	switch p.Kind {
	case Bool:
		switch t {
		case "1", "on", "true", "yes", "y", "run":
			return 1, nil
		case "0", "off", "false", "no", "n", "stop":
			return 0, nil
		}
		return 0, fmt.Errorf("%s: %q is not on/off", p.Name, s)
	case Enum:
		for i, e := range p.Enum {
			if t == e || t == strings.ReplaceAll(e, "-", "") {
				return float64(i), nil
			}
		}
		if n, err := strconv.Atoi(t); err == nil && n >= 0 && n < len(p.Enum) {
			return float64(n), nil
		}
		return 0, fmt.Errorf("%s: %q is not one of %s", p.Name, s, strings.Join(p.Enum, ", "))
	case Hex:
		if strings.HasPrefix(t, "0x") {
			n, err := strconv.ParseUint(t[2:], 16, 8)
			if err != nil {
				return 0, fmt.Errorf("%s: %q is not a hex code", p.Name, s)
			}
			return float64(n), nil
		}
		n, err := strconv.ParseUint(t, 10, 8)
		if err != nil {
			return 0, fmt.Errorf("%s: %q is not a code (0x10 or 16)", p.Name, s)
		}
		return float64(n), nil
	case Int:
		n, err := strconv.ParseInt(t, 10, 32)
		if err != nil {
			return 0, fmt.Errorf("%s: %q is not an integer", p.Name, s)
		}
		return float64(n), nil
	case Float:
		return ParseSI(t, p.Unit)
	}
	return 0, fmt.Errorf("%s: cannot parse", p.Name)
}

// ParseSI parses "1k", "2.5kHz", "100m", "1.2 Vpp" into a number.
func ParseSI(s, unit string) (float64, error) {
	t := strings.TrimSpace(s)
	for _, u := range []string{strings.ToLower(unit), "hz", "vpp", "v"} {
		if u != "" && strings.HasSuffix(strings.ToLower(t), u) {
			t = strings.TrimSpace(t[:len(t)-len(u)])
			break
		}
	}
	mult := 1.0
	if t != "" {
		switch t[len(t)-1] {
		case 'k', 'K':
			mult, t = 1e3, t[:len(t)-1]
		case 'M':
			mult, t = 1e6, t[:len(t)-1]
		case 'm':
			mult, t = 1e-3, t[:len(t)-1]
		case 'u':
			mult, t = 1e-6, t[:len(t)-1]
		}
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("%q is not a number", s)
	}
	return f * mult, nil
}

// Format shows a device value.
func (p Param) Format(v proto.Value) string {
	switch p.Kind {
	case Bool:
		if v.Int != 0 {
			return "on"
		}
		return "off"
	case Enum:
		if v.Int >= 0 && int(v.Int) < len(p.Enum) {
			return p.Enum[v.Int]
		}
		return fmt.Sprintf("?%d", v.Int)
	case Hex:
		return fmt.Sprintf("0x%02X", v.Int)
	case Float:
		prec := 6
		if p.Prec > 0 {
			prec = p.Prec
		}
		return strconv.FormatFloat(v.Float, 'g', prec, 64) + unitSuffix(p.Unit)
	default:
		return strconv.FormatInt(v.Int, 10) + unitSuffix(p.Unit)
	}
}

// JSONValue is the value for machine output: labels for enums, bools as bool.
func (p Param) JSONValue(v proto.Value) any {
	switch p.Kind {
	case Bool:
		return v.Int != 0
	case Enum:
		if v.Int >= 0 && int(v.Int) < len(p.Enum) {
			return p.Enum[v.Int]
		}
		return v.Int
	case Float:
		return v.Float
	}
	return v.Int
}

func unitSuffix(u string) string {
	if u == "" {
		return ""
	}
	return " " + u
}

// SecondsPerDiv is the renderer's time per division: 32 samples per division
// (SCOPE_TIMEBASE_SAMPLES_PER_DIV in the firmware). 0 without a rate.
func SecondsPerDiv(sampleRate float64) float64 {
	if sampleRate <= 0 {
		return 0
	}
	return 32 / sampleRate
}

// FormatSeconds formats a duration in s/ms/us/ns.
func FormatSeconds(s float64) string {
	switch {
	case s <= 0:
		return "--"
	case s < 1e-6:
		return fmt.Sprintf("%.3gns", s*1e9)
	case s < 1e-3:
		return fmt.Sprintf("%.3gus", s*1e6)
	case s < 1:
		return fmt.Sprintf("%.3gms", s*1e3)
	}
	return fmt.Sprintf("%.3gs", s)
}

// FormatVolts formats volts in V/mV/uV.
func FormatVolts(v float64) string {
	a := math.Abs(v)
	switch {
	case a == 0:
		return "0V"
	case a < 1e-3:
		return fmt.Sprintf("%.3guV", v*1e6)
	case a < 1:
		return fmt.Sprintf("%.3gmV", v*1e3)
	}
	return fmt.Sprintf("%.3gV", v)
}

// FormatHz formats a frequency.
func FormatHz(f float64) string {
	switch {
	case f <= 0:
		return "--"
	case f >= 1e6:
		return fmt.Sprintf("%.4gMHz", f/1e6)
	case f >= 1e3:
		return fmt.Sprintf("%.4gkHz", f/1e3)
	}
	return fmt.Sprintf("%.4gHz", f)
}
