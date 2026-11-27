package proto

import (
	"encoding/binary"
	"fmt"
	"math"
	"strings"
)

// Modes (device_mode_t).
var ModeNames = []string{"scope", "meter", "siggen", "settings"}

// ModeName returns the name of a device_mode_t value.
func ModeName(m int) string {
	if m >= 0 && m < len(ModeNames) {
		return ModeNames[m]
	}
	return fmt.Sprintf("unknown(%d)", m)
}

// ModeByName parses a mode name or number.
func ModeByName(s string) (byte, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	aliases := map[string]int{
		"scope": 0, "osc": 0, "oscilloscope": 0, "0": 0,
		"meter": 1, "dmm": 1, "multimeter": 1, "1": 1,
		"siggen": 2, "gen": 2, "sg": 2, "generator": 2, "2": 2,
		"settings": 3, "menu": 3, "3": 3,
	}
	if m, ok := aliases[s]; ok {
		return byte(m), nil
	}
	return 0, fmt.Errorf("unknown mode %q: one of scope, meter, siggen, settings", s)
}

// Buttons: button_id_t (firmware ui.h) == ESP_BTN_* (esp_comm.h).
var Buttons = map[string]byte{
	"CH1": 1, "CH2": 2, "MOVE": 3, "SELECT": 4, "TRIGGER": 5, "PRM": 6,
	"AUTO": 7, "SAVE": 8, "MENU": 9, "UP": 10, "DOWN": 11, "LEFT": 12,
	"RIGHT": 13, "OK": 14, "POWER": 15,
}

// ButtonID parses a button name or id.
func ButtonID(s string) (byte, error) {
	k := strings.ToUpper(strings.TrimSpace(s))
	if id, ok := Buttons[k]; ok {
		return id, nil
	}
	var n int
	if _, err := fmt.Sscanf(k, "%d", &n); err == nil && n >= 1 && n <= 15 {
		return byte(n), nil
	}
	return 0, fmt.Errorf("unknown button %q", s)
}

// STATUS flags.
const (
	FlagCharging     = 0x01
	FlagCaptureReady = 0x02
	FlagBattCritical = 0x04
	FlagBattUnknown  = 0x08
)

// Status is the STATUS v1 payload.
type Status struct {
	ProtoVersion int    `json:"proto_version"`
	Mode         int    `json:"mode"`
	BatteryPct   int    `json:"battery_pct"`
	Flags        int    `json:"flags"`
	BatteryMV    int    `json:"battery_mv"`
	UptimeMS     uint32 `json:"uptime_ms"`
	USBTxStalls  uint32 `json:"usb_tx_stalls"`
	USBHeals     int    `json:"usb_heals"`
	FWVersion    string `json:"fw_version"`
}

func (s Status) ModeName() string      { return ModeName(s.Mode) }
func (s Status) CaptureReady() bool    { return s.Flags&FlagCaptureReady != 0 }
func (s Status) BatteryCritical() bool { return s.Flags&FlagBattCritical != 0 }
func (s Status) BatteryKnown() bool    { return s.Flags&FlagBattUnknown == 0 }

// OnUSB reports external power. The firmware's "charging" flag means only
// that the battery pin reads above 4.3 V, which only USB power does: it
// cannot tell a charging cell from a full one.
func (s Status) OnUSB() bool { return s.Flags&FlagCharging != 0 }

// Battery is the cell's level, when there is a reading that holds now. On
// USB power there is none: the pin then reads the supply, not the cell, and
// the firmware keeps the average from before USB came on (of unknown age, or
// empty when it booted on USB).
func (s Status) Battery() (pct, mv int, ok bool) {
	if s.OnUSB() || !s.BatteryKnown() {
		return 0, 0, false
	}
	return s.BatteryPct, s.BatteryMV, true
}

// Power is "usb", "battery" (with a level from Battery) or "unknown".
func (s Status) Power() string {
	if s.OnUSB() {
		return "usb"
	}
	if _, _, ok := s.Battery(); ok {
		return "battery"
	}
	return "unknown"
}

const statusFixed = 17

// ParseStatus decodes STATUS v1 and refuses an unknown protocol major.
func ParseStatus(p []byte) (Status, error) {
	if len(p) < statusFixed {
		return Status{}, protoErr("STATUS too short: %d B < %d", len(p), statusFixed)
	}
	s := Status{
		ProtoVersion: int(p[0]),
		Mode:         int(p[1]),
		BatteryPct:   int(p[2]),
		Flags:        int(p[3]),
		BatteryMV:    int(binary.LittleEndian.Uint16(p[4:])),
		UptimeMS:     binary.LittleEndian.Uint32(p[6:]),
		USBTxStalls:  binary.LittleEndian.Uint32(p[10:]),
		USBHeals:     int(binary.LittleEndian.Uint16(p[14:])),
	}
	if s.ProtoVersion != ProtoMajor {
		return s, protoErr("device speaks protocol v%d, this tool speaks v%d", s.ProtoVersion, ProtoMajor)
	}
	n := int(p[16])
	if len(p) != statusFixed+n {
		return s, protoErr("STATUS length %d != %d + fw_len %d", len(p), statusFixed, n)
	}
	s.FWVersion = string(p[statusFixed:])
	return s, nil
}

// Meter result classes (meter_result_class_t).
var ResultClasses = []string{"none", "normal", "underrange", "overrange", "invalid", "overload", "blank", "continuity"}

// MeterReading is the METER_FRAME v1 payload.
type MeterReading struct {
	UpdateCount uint32  `json:"update_count"`
	Value       float32 `json:"value"`
	RawBCD      int16   `json:"raw_bcd"`
	DecimalPos  int     `json:"decimal_pos"`
	ResultClass int     `json:"result_class"`
	Flags       int     `json:"flags"`
	Submode     int     `json:"submode"`
	UnitVariant int     `json:"unit_variant"`
	Unit        string  `json:"unit"`
	Display     string  `json:"display"`
}

func (m MeterReading) Result() string {
	if m.ResultClass >= 0 && m.ResultClass < len(ResultClasses) {
		return ResultClasses[m.ResultClass]
	}
	return fmt.Sprintf("class%d", m.ResultClass)
}
func (m MeterReading) Negative() bool  { return m.Flags&0x01 != 0 }
func (m MeterReading) AC() bool        { return m.Flags&0x02 != 0 }
func (m MeterReading) Autorange() bool { return m.Flags&0x04 != 0 }
func (m MeterReading) Hold() bool      { return m.Flags&0x08 != 0 }

const meterFixed = 16 // up to and including unit_len

// ParseMeter decodes METER_FRAME v1.
func ParseMeter(p []byte) (MeterReading, error) {
	if len(p) < meterFixed+1 {
		return MeterReading{}, protoErr("METER_FRAME too short: %d B", len(p))
	}
	m := MeterReading{
		UpdateCount: binary.LittleEndian.Uint32(p[0:]),
		Value:       math.Float32frombits(binary.LittleEndian.Uint32(p[4:])),
		RawBCD:      int16(binary.LittleEndian.Uint16(p[8:])),
		DecimalPos:  int(p[10]),
		ResultClass: int(p[11]),
		Flags:       int(p[12]),
		Submode:     int(p[13]),
		UnitVariant: int(p[14]),
	}
	i := meterFixed
	ulen := int(p[15])
	if i+ulen >= len(p) {
		return m, protoErr("METER_FRAME truncated before display text")
	}
	m.Unit = string(p[i : i+ulen])
	i += ulen
	dlen := int(p[i])
	if i+1+dlen != len(p) {
		return m, protoErr("METER_FRAME length does not match its string lengths")
	}
	m.Display = string(p[i+1:])
	return m, nil
}

// WAVEFORM_FRAME flags.
const (
	WaveFlagCalibrated           = 0x01
	WaveFlagTBMeasured           = 0x02
	WaveFlagVdivMeasured         = 0x04
	WaveFlagSynthetic            = 0x08
	WaveFlagTBProvisional        = 0x10
	WaveFlagVdivProvisional      = 0x20
	WaveFlagTimeOrdered          = 0x40
	WaveFlagTBDisagrees          = 0x80
	WaveMaskCH1             byte = 0x01
	WaveMaskCH2             byte = 0x02
)

// Waveform is one channel of one capture, exactly as the instrument reported
// it. Samples are raw unsigned ADC counts. Only a GAIN has been measured, so
// VoltsPerCount gives amplitudes (Vpp), never absolute volts.
type Waveform struct {
	FrameID      uint32 `json:"frame_id"`
	Channel      int    `json:"channel"` // 0 = CH1, 1 = CH2
	Flags        int    `json:"flags"`
	TimebaseIdx  int    `json:"timebase_idx"`
	VdivIdx      int    `json:"vdiv_idx"`
	HeaderLen    int    `json:"header_len"`
	SampleRateHz uint32 `json:"sample_rate_hz"` // 0 = no trustworthy rate
	UVPerDiv     uint32 `json:"uv_per_div"`     // 0 = no volts meaning
	CountsPerDiv int    `json:"counts_per_div"`
	HeadSkip     int    `json:"head_skip"`
	Samples      []byte `json:"samples"`
}

func (w Waveform) ChannelName() string     { return fmt.Sprintf("CH%d", w.Channel+1) }
func (w Waveform) TimeOrdered() bool       { return w.Flags&WaveFlagTimeOrdered != 0 }
func (w Waveform) TimebaseDisagrees() bool { return w.Flags&WaveFlagTBDisagrees != 0 }

// TimebaseTier is "measured", "provisional" or "none".
func (w Waveform) TimebaseTier() string {
	return tierName(w.Flags&WaveFlagTBMeasured != 0, w.Flags&WaveFlagTBProvisional != 0)
}

// VdivTier is "measured", "provisional" or "none".
func (w Waveform) VdivTier() string {
	return tierName(w.Flags&WaveFlagVdivMeasured != 0, w.Flags&WaveFlagVdivProvisional != 0)
}

func tierName(measured, provisional bool) string {
	switch {
	case measured:
		return "measured"
	case provisional:
		return "provisional"
	}
	return "none"
}

// VoltsPerCount is the gain of this range, or 0 when unmeasured.
func (w Waveform) VoltsPerCount() float64 {
	if w.UVPerDiv == 0 || w.CountsPerDiv == 0 {
		return 0
	}
	return float64(w.UVPerDiv) / 1e6 / float64(w.CountsPerDiv)
}

// Body is the samples outside the known record-head defect.
func (w Waveform) Body() []byte {
	s := w.HeadSkip
	if s > len(w.Samples) {
		s = len(w.Samples)
	}
	return w.Samples[s:]
}

const waveFixed = 24

// ParseWaveform decodes WAVEFORM_FRAME v1 and refuses anything that is not a
// real capture.
func ParseWaveform(p []byte) (Waveform, error) {
	if len(p) < waveFixed {
		return Waveform{}, protoErr("WAVEFORM_FRAME too short: %d B < %d", len(p), waveFixed)
	}
	w := Waveform{
		FrameID:      binary.LittleEndian.Uint32(p[0:]),
		Channel:      int(p[4]),
		Flags:        int(p[5]),
		TimebaseIdx:  int(p[6]),
		VdivIdx:      int(p[7]),
		HeaderLen:    int(binary.LittleEndian.Uint16(p[10:])),
		SampleRateHz: binary.LittleEndian.Uint32(p[12:]),
		UVPerDiv:     binary.LittleEndian.Uint32(p[16:]),
		CountsPerDiv: int(binary.LittleEndian.Uint16(p[20:])),
		HeadSkip:     int(binary.LittleEndian.Uint16(p[22:])),
	}
	count := int(binary.LittleEndian.Uint16(p[8:]))
	if w.HeaderLen < waveFixed {
		return w, protoErr("WAVEFORM_FRAME header_len %d < %d", w.HeaderLen, waveFixed)
	}
	if len(p) != w.HeaderLen+count {
		return w, protoErr("WAVEFORM_FRAME length %d != header %d + %d samples", len(p), w.HeaderLen, count)
	}
	if w.Channel != 0 && w.Channel != 1 {
		return w, protoErr("WAVEFORM_FRAME channel %d: the 2C53T has CH1 and CH2", w.Channel)
	}
	if w.Flags&WaveFlagSynthetic != 0 {
		return w, protoErr("device sent a frame flagged SYNTHETIC; refusing it (not a capture)")
	}
	if w.FrameID == 0 {
		return w, protoErr("WAVEFORM_FRAME with frame_id 0: no committed record behind it")
	}
	w.Samples = append([]byte(nil), p[w.HeaderLen:]...)
	return w, nil
}
