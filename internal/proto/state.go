package proto

import (
	"encoding/binary"
	"math"
)

// StateVersion is STATE byte 0 (ESP_STATE_VERSION).
const StateVersion = 1

// Value types (ESP_VT_*).
const (
	VTU8  = 1
	VTI16 = 2
	VTU16 = 3
	VTU32 = 4
	VTF32 = 5
)

// VTypeSize is the wire size of a value type, 0 if unknown.
func VTypeSize(t int) int {
	switch t {
	case VTU8:
		return 1
	case VTI16, VTU16:
		return 2
	case VTU32, VTF32:
		return 4
	}
	return 0
}

// Key IDs (ESP_KEY_*).
const (
	KeyMode     = 0x01
	KeyTheme    = 0x02
	KeyStartup  = 0x03
	KeyMath     = 0x04
	KeyMathOp   = 0x05
	KeyPersist  = 0x06
	KeyFrameGen = 0x07

	KeyTimebase     = 0x10
	KeyTimebaseHW   = 0x11
	KeySampleRate   = 0x12
	KeyRateTier     = 0x13
	KeyRunning      = 0x14
	KeyView         = 0x15
	KeyGraticule    = 0x16
	KeySofttrig     = 0x17
	KeyCountsPerDiv = 0x18
	KeyTrigMode     = 0x19
	KeyTrigEdge     = 0x1A
	KeyTrigSource   = 0x1B
	KeyTrigLevel    = 0x1C
	KeyTrigX        = 0x1D
	KeyTrigCode     = 0x1E
	KeyActiveCh     = 0x1F

	KeyChEnabled  = 0
	KeyChVdiv     = 1
	KeyChCoupling = 2
	KeyChProbe    = 3
	KeyChUVPerDiv = 4
	KeyChVdivTier = 5
	KeyChPosition = 6 // i16 LCD rows up, 26 per division (MOVE > Position)
	KeyChZero     = 7 // f32 RO where 0 V lands in record counts (EXP-89)

	KeyMeterFunction = 0x30
	KeyMeterLayout   = 0x31
	KeyMeterRel      = 0x32
	KeyMeterHold     = 0x33

	KeySGWave       = 0x40
	KeySGFreq       = 0x41
	KeySGAmp        = 0x42
	KeySGOffset     = 0x43
	KeySGDuty       = 0x44
	KeySGOutput     = 0x45
	KeySGFreqActual = 0x46

	// KeyTrigVolts is the hardware trigger level in volts at the source's
	// probe tip (EXP-89). It and the channel zeros are absent while there is
	// no calibration to say them with.
	KeyTrigVolts = 0x50

	// KeyTrigState is what the trigger chip shows (RUN/STOP is KeyRunning).
	KeyTrigState = 0x51
	// KeyReadout is the measurement strip preset on the softkey UI.
	KeyReadout = 0x52
)

// KeyCh is the key of a per-channel field; ch is 0 (CH1) or 1 (CH2).
func KeyCh(ch, field int) byte { return byte(0x20 + 8*ch + field) }

// Actions (ESP_ACT_*).
const (
	ActMeterReset   = 0x01
	ActSettingsSave = 0x02
)

// KeyInfo is the wire contract of one key: its type and writability. It
// mirrors key_table[] in firmware/src/drivers/esp_comm.c.
type KeyInfo struct {
	Type     int
	Writable bool
}

var keyTable = map[byte]KeyInfo{
	KeyMode: {VTU8, false}, KeyTheme: {VTU8, true}, KeyStartup: {VTU8, true},
	KeyMath: {VTU8, true}, KeyMathOp: {VTU8, true}, KeyPersist: {VTU8, true},
	KeyFrameGen: {VTU32, false},

	KeyTimebase: {VTU8, true}, KeyTimebaseHW: {VTU8, false}, KeySampleRate: {VTU32, false},
	KeyRateTier: {VTU8, false}, KeyRunning: {VTU8, true}, KeyView: {VTU8, true},
	KeyGraticule: {VTU8, true}, KeySofttrig: {VTU8, true}, KeyCountsPerDiv: {VTU16, false},
	KeyTrigMode: {VTU8, true}, KeyTrigEdge: {VTU8, true}, KeyTrigSource: {VTU8, true},
	KeyTrigLevel: {VTI16, true}, KeyTrigX: {VTI16, true}, KeyTrigCode: {VTU8, false},
	KeyActiveCh: {VTU8, true},

	KeyMeterFunction: {VTU8, true}, KeyMeterLayout: {VTU8, true},
	KeyMeterRel: {VTU8, true}, KeyMeterHold: {VTU8, true},

	KeySGWave: {VTU8, true}, KeySGFreq: {VTF32, true}, KeySGAmp: {VTF32, true},
	KeySGOffset: {VTF32, false}, KeySGDuty: {VTU8, true}, KeySGOutput: {VTU8, true},
	KeySGFreqActual: {VTF32, false},
	KeyTrigVolts:    {VTF32, false},
	KeyTrigState:    {VTU8, false},
	KeyReadout:      {VTU8, true},
}

func init() {
	for ch := 0; ch < 2; ch++ {
		keyTable[KeyCh(ch, KeyChEnabled)] = KeyInfo{VTU8, true}
		keyTable[KeyCh(ch, KeyChVdiv)] = KeyInfo{VTU8, true}
		keyTable[KeyCh(ch, KeyChCoupling)] = KeyInfo{VTU8, true}
		keyTable[KeyCh(ch, KeyChProbe)] = KeyInfo{VTU8, true}
		keyTable[KeyCh(ch, KeyChUVPerDiv)] = KeyInfo{VTU32, false}
		keyTable[KeyCh(ch, KeyChVdivTier)] = KeyInfo{VTU8, false}
		keyTable[KeyCh(ch, KeyChPosition)] = KeyInfo{VTI16, true}
		keyTable[KeyCh(ch, KeyChZero)] = KeyInfo{VTF32, false}
	}
}

// LookupKey returns the wire contract of a key.
func LookupKey(k byte) (KeyInfo, bool) {
	ki, ok := keyTable[k]
	return ki, ok
}

// Value is one decoded STATE entry. Int holds integer types; Float holds F32.
type Value struct {
	Type  int
	Int   int64
	Float float64
}

// Number returns the value as a float64 regardless of type.
func (v Value) Number() float64 {
	if v.Type == VTF32 {
		return v.Float
	}
	return float64(v.Int)
}

// State is a decoded STATE payload. Keys this host does not know are kept
// raw in Unknown; they are never guessed at.
type State struct {
	Version int
	Values  map[byte]Value
	Unknown map[byte][]byte
}

// Get returns a key's value.
func (s State) Get(k byte) (Value, bool) {
	v, ok := s.Values[k]
	return v, ok
}

// Int returns a key's integer value, or def when absent.
func (s State) Int(k byte, def int) int {
	if v, ok := s.Values[k]; ok {
		return int(v.Int)
	}
	return def
}

// ParseState decodes a STATE payload. A known key whose length disagrees with
// its type is a protocol error: the firmware promises len == type size.
func ParseState(p []byte) (State, error) {
	if len(p) < 1 {
		return State{}, protoErr("STATE empty")
	}
	s := State{Version: int(p[0]), Values: map[byte]Value{}, Unknown: map[byte][]byte{}}
	if s.Version != StateVersion {
		return s, protoErr("STATE version %d, this tool reads version %d", s.Version, StateVersion)
	}
	i := 1
	for i < len(p) {
		if i+2 > len(p) {
			return s, protoErr("STATE truncated in an entry header at byte %d", i)
		}
		k, n := p[i], int(p[i+1])
		if i+2+n > len(p) {
			return s, protoErr("STATE entry 0x%02X runs past the payload", k)
		}
		raw := p[i+2 : i+2+n]
		i += 2 + n
		ki, ok := keyTable[k]
		if !ok {
			s.Unknown[k] = append([]byte(nil), raw...)
			continue
		}
		if VTypeSize(ki.Type) != n {
			return s, protoErr("STATE key 0x%02X has %d bytes, its type needs %d", k, n, VTypeSize(ki.Type))
		}
		s.Values[k] = decodeValue(ki.Type, raw)
	}
	return s, nil
}

func decodeValue(t int, raw []byte) Value {
	v := Value{Type: t}
	switch t {
	case VTU8:
		v.Int = int64(raw[0])
	case VTI16:
		v.Int = int64(int16(binary.LittleEndian.Uint16(raw)))
	case VTU16:
		v.Int = int64(binary.LittleEndian.Uint16(raw))
	case VTU32:
		v.Int = int64(binary.LittleEndian.Uint32(raw))
	case VTF32:
		v.Float = float64(math.Float32frombits(binary.LittleEndian.Uint32(raw)))
	}
	return v
}

// EncodeSetParam builds a SET_PARAM payload for a key, converting the number
// to the key's wire type. It refuses read-only and unknown keys locally, so
// the error is clear before anything is sent.
func EncodeSetParam(k byte, num float64) ([]byte, error) {
	ki, ok := keyTable[k]
	if !ok {
		return nil, protoErr("unknown key 0x%02X", k)
	}
	if !ki.Writable {
		return nil, protoErr("key 0x%02X is read-only", k)
	}
	out := []byte{k}
	switch ki.Type {
	case VTU8:
		if num < 0 || num > 255 || num != math.Trunc(num) {
			return nil, protoErr("value %v does not fit a u8", num)
		}
		out = append(out, byte(num))
	case VTI16:
		if num < math.MinInt16 || num > math.MaxInt16 || num != math.Trunc(num) {
			return nil, protoErr("value %v does not fit an i16", num)
		}
		out = binary.LittleEndian.AppendUint16(out, uint16(int16(num)))
	case VTU16:
		if num < 0 || num > math.MaxUint16 || num != math.Trunc(num) {
			return nil, protoErr("value %v does not fit a u16", num)
		}
		out = binary.LittleEndian.AppendUint16(out, uint16(num))
	case VTU32:
		if num < 0 || num > math.MaxUint32 || num != math.Trunc(num) {
			return nil, protoErr("value %v does not fit a u32", num)
		}
		out = binary.LittleEndian.AppendUint32(out, uint32(num))
	case VTF32:
		if math.IsNaN(num) || math.IsInf(num, 0) {
			return nil, protoErr("value %v is not a finite number", num)
		}
		out = binary.LittleEndian.AppendUint32(out, math.Float32bits(float32(num)))
	default:
		return nil, protoErr("key 0x%02X has unknown type %d", k, ki.Type)
	}
	return out, nil
}
