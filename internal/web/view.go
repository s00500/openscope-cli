package web

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/s00500/openscope-cli/internal/device"
	"github.com/s00500/openscope-cli/internal/link"
	"github.com/s00500/openscope-cli/internal/measure"
	"github.com/s00500/openscope-cli/internal/params"
	"github.com/s00500/openscope-cli/internal/proto"
)

// The JSON the page receives. Text that needs the instrument's rules (what
// has a measured gain or rate, what is provisional) is formatted here, so the
// page shows exactly what the CLI and the live view show.

type paramView struct {
	Name     string   `json:"name"`
	Section  string   `json:"section"`
	Kind     string   `json:"kind"`
	Values   []string `json:"values,omitempty"`
	Unit     string   `json:"unit,omitempty"`
	Help     string   `json:"help,omitempty"`
	NeedMode string   `json:"needs_mode,omitempty"`
	Writable bool     `json:"writable"`
	Min      *float64 `json:"min,omitempty"`
	Max      *float64 `json:"max,omitempty"`
}

type helloView struct {
	Params  []paramView `json:"params"`
	Modes   []string    `json:"modes"`
	Buttons []string    `json:"buttons"`
}

var kindNames = map[params.Kind]string{
	params.Int: "int", params.Bool: "bool", params.Enum: "enum", params.Float: "float", params.Hex: "hex",
}

func newHello() helloView {
	h := helloView{Modes: proto.ModeNames}
	for _, p := range params.All {
		pv := paramView{Name: p.Name, Section: p.Section, Kind: kindNames[p.Kind], Values: p.Enum,
			Unit: p.Unit, Help: p.Help, NeedMode: p.NeedMode, Writable: p.Writable()}
		if p.Bounded() {
			lo, hi := p.Min, p.Max
			pv.Min, pv.Max = &lo, &hi
		}
		h.Params = append(h.Params, pv)
	}
	type btn struct {
		name string
		id   byte
	}
	var bs []btn
	for n, id := range proto.Buttons {
		if n != "POWER" {
			bs = append(bs, btn{n, id})
		}
	}
	sort.Slice(bs, func(i, j int) bool { return bs[i].id < bs[j].id })
	for _, b := range bs {
		h.Buttons = append(h.Buttons, b.name)
	}
	return h
}

// valueView is one setting: v for logic (labels for enums, bools as bool),
// n as a number, t as text.
type valueView struct {
	V any     `json:"v"`
	N float64 `json:"n"`
	T string  `json:"t"`
}

type stateView struct {
	Mode     string               `json:"mode"`
	Values   map[string]valueView `json:"values"`
	Pending  map[string]valueView `json:"pending"`
	Timebase string               `json:"timebase"`
	Vdiv     [2]string            `json:"vdiv"`
	Unknown  []string             `json:"unknown,omitempty"`
}

func newValue(p params.Param, v proto.Value) valueView {
	return valueView{V: p.JSONValue(v), N: v.Number(), T: p.Format(v)}
}

// asValue turns a requested number into the value the device would report.
func asValue(p params.Param, num float64) proto.Value {
	ki, _ := proto.LookupKey(p.Key)
	return proto.Value{Type: ki.Type, Int: int64(num), Float: num}
}

func newState(st proto.State, want map[byte]float64) stateView {
	sv := stateView{
		Mode:     proto.ModeName(st.Int(proto.KeyMode, -1)),
		Values:   map[string]valueView{},
		Pending:  map[string]valueView{},
		Timebase: params.TimebaseText(st),
		Vdiv:     [2]string{params.VdivText(st, 0), params.VdivText(st, 1)},
	}
	for _, p := range params.All {
		if v, ok := st.Get(p.Key); ok {
			sv.Values[p.Name] = newValue(p, v)
		}
	}
	for k, num := range want {
		if p, ok := params.ByKey(k); ok {
			sv.Pending[p.Name] = newValue(p, asValue(p, num))
		}
	}
	for k := range st.Unknown {
		sv.Unknown = append(sv.Unknown, fmt.Sprintf("0x%02X", k))
	}
	sort.Strings(sv.Unknown)
	return sv
}

type measView struct {
	Amp      string  `json:"amp"`
	AmpNote  string  `json:"amp_note"`
	Freq     string  `json:"freq"`
	FreqNote string  `json:"freq_note"`
	Mean     float64 `json:"mean"`
	Min      int     `json:"min"`
	Max      int     `json:"max"`
	Clipped  bool    `json:"clipped"`
	// Level is mean, min and max: absolute volts at the probe tip where the
	// channel reports its zero (EXP-89), else counts. LevelNote says which.
	Level     string `json:"level"`
	LevelNote string `json:"level_note"`
}

// newMeas summarizes a channel the way the live view's footer does: Vpp with
// the probe factor only for a measured gain, hertz only for a measured rate.
func newMeas(w proto.Waveform, st proto.State) measView {
	s := measure.Summarize(w)
	m := measView{AmpNote: s.VppNote, FreqNote: s.FreqNote, Mean: s.Mean, Min: s.Min, Max: s.Max, Clipped: s.Clipped}
	m.Amp = fmt.Sprintf("span %d counts", s.Span)
	if s.VppVolts != nil {
		v := *s.VppVolts
		if st.Int(proto.KeyCh(w.Channel, proto.KeyChProbe), 0) == 1 {
			v *= 10
		}
		m.Amp = "Vpp " + tilde(w.VdivTier()) + params.FormatVolts(v)
	}
	m.Freq = "f --"
	switch {
	case s.FrequencyHz != nil:
		m.Freq = "f " + tilde(w.TimebaseTier()) + params.FormatHz(*s.FrequencyHz)
	case s.PeriodSmp != nil:
		m.Freq = fmt.Sprintf("period %.1f samples (no rate)", *s.PeriodSmp)
	}
	m.Level = fmt.Sprintf("mean %.1f  min %d  max %d counts", s.Mean, s.Min, s.Max)
	m.LevelNote = "counts: no zero for this range, so no absolute volts"
	// The zero in the state is for the range in force: only a capture taken
	// at that range may use it.
	if st.Int(proto.KeyCh(w.Channel, proto.KeyChVdiv), -1) == w.VdivIdx {
		vpc := w.VoltsPerCount()
		mean, ok := params.AbsVolts(st, w.Channel, s.Mean, vpc)
		if ok {
			lo, _ := params.AbsVolts(st, w.Channel, float64(s.Min), vpc)
			hi, _ := params.AbsVolts(st, w.Channel, float64(s.Max), vpc)
			m.Level = fmt.Sprintf("mean %s  min %s  max %s", params.SignedVolts(mean), params.SignedVolts(lo), params.SignedVolts(hi))
			m.LevelNote = "volts at the probe tip from the channel's zero (EXP-89, about 0.3 counts) and gain " + w.VdivTier()
		}
	}
	return m
}

func tilde(tier string) string {
	if tier == "provisional" {
		return "~"
	}
	return ""
}

type waveView struct {
	proto.Waveform
	TimeOrdered  bool     `json:"time_ordered"`
	TimebaseTier string   `json:"timebase_tier"`
	VdivTier     string   `json:"vdiv_tier"`
	Meas         measView `json:"meas"`
}

type captureView struct {
	FrameID uint32     `json:"frame_id"`
	Waves   []waveView `json:"waves"`
}

func newCapture(ws []proto.Waveform, st proto.State) captureView {
	c := captureView{FrameID: ws[0].FrameID}
	for _, w := range ws {
		c.Waves = append(c.Waves, waveView{Waveform: w, TimeOrdered: w.TimeOrdered(),
			TimebaseTier: w.TimebaseTier(), VdivTier: w.VdivTier(), Meas: newMeas(w, st)})
	}
	return c
}

type meterView struct {
	proto.MeterReading
	Result    string `json:"result"`
	Negative  bool   `json:"negative"`
	AC        bool   `json:"ac"`
	Autorange bool   `json:"autorange"`
	Hold      bool   `json:"hold"`
}

func newMeter(r proto.MeterReading) meterView {
	return meterView{MeterReading: r, Result: r.Result(), Negative: r.Negative(), AC: r.AC(), Autorange: r.Autorange(), Hold: r.Hold()}
}

type statusView struct {
	proto.Status
	BatteryKnown    bool   `json:"battery_known"`
	Charging        bool   `json:"charging"`
	BatteryCritical bool   `json:"battery_critical"`
	CaptureReady    bool   `json:"capture_ready"`
	Uptime          string `json:"uptime"`
}

func newStatus(s proto.Status) statusView {
	return statusView{Status: s, BatteryKnown: s.BatteryKnown(), Charging: s.Charging(), BatteryCritical: s.BatteryCritical(),
		CaptureReady: s.CaptureReady(), Uptime: (time.Duration(s.UptimeMS) * time.Millisecond).Round(time.Second).String()}
}

type linkView struct {
	OK    bool   `json:"ok"`
	Port  string `json:"port"`
	Error string `json:"error,omitempty"`
}

type resultView struct {
	OK  bool   `json:"ok"`
	Msg string `json:"msg"`
}

type noWaveView struct {
	Reason string `json:"reason"`
}

// explain turns a link error into one line with what to do about it.
func explain(err error) string {
	var nak *proto.NakError
	switch {
	case errors.Is(err, link.ErrNoDevice):
		return err.Error() + " (is the scope on, running OpenScope, and plugged in?)"
	case errors.As(err, &nak) && nak.Code == proto.ErrUnknownCmd:
		return err.Error() + "; flash a firmware with the remote-control surface (feat/remote-control)"
	}
	return err.Error()
}

// describe is the one-line answer to a confirmed write, in the units the
// device can back, noting a value the device clamped or rounded.
func describe(st proto.State, p params.Param, asked float64) string {
	v, ok := st.Get(p.Key)
	if !ok {
		return p.Name + ": the device took the write but does not report the key"
	}
	var s string
	switch p.Key {
	case proto.KeyTimebase:
		s = "time/div " + params.TimebaseText(st)
	case proto.KeyTrigLevel:
		s = "trigger level " + params.TrigLevelText(st)
	case proto.KeyCh(0, proto.KeyChPosition), proto.KeyCh(1, proto.KeyChPosition):
		c := 0
		if p.Key == proto.KeyCh(1, proto.KeyChPosition) {
			c = 1
		}
		s = fmt.Sprintf("CH%d position %s", c+1, params.PositionText(int(v.Int)))
	case proto.KeyCh(0, proto.KeyChVdiv), proto.KeyCh(1, proto.KeyChVdiv):
		c := 0
		if p.Key == proto.KeyCh(1, proto.KeyChVdiv) {
			c = 1
		}
		s = fmt.Sprintf("CH%d %s", c+1, params.VdivText(st, c))
	default:
		s = p.Name + " " + p.Format(v)
	}
	if n := v.Number(); n != asked && n != float64(float32(asked)) {
		s += fmt.Sprintf(" (asked %s, the device has %s)", p.Format(asValue(p, asked)), p.Format(v))
	}
	return s
}

// writeError says why a write failed and, where it can, what to do.
func writeError(p params.Param, mode int, err error) string {
	var nak *proto.NakError
	if errors.As(err, &nak) && nak.Code == proto.ErrUnsupportedInMode && p.NeedMode != "" {
		return fmt.Sprintf("%s needs %s mode (the device is in %s)", p.Name, p.NeedMode, proto.ModeName(mode))
	}
	var mh *device.MayHaveActedError
	if errors.As(err, &mh) {
		return fmt.Sprintf("%s: %v; the page shows the value the device reports next", p.Name, err)
	}
	return p.Name + ": " + err.Error()
}
