package proto

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"errors"
	"math"
	"os"
	"strings"
	"testing"
)

// golden loads frames emitted by the real firmware encoder (esp_comm.c),
// see testdata/golden.c for how they are produced.
func golden(t *testing.T) map[string][]byte {
	t.Helper()
	f, err := os.Open("testdata/firmware_frames.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string][]byte{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for sc.Scan() {
		label, hx, ok := strings.Cut(sc.Text(), " ")
		if !ok {
			continue
		}
		b, err := hex.DecodeString(hx)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		out[label] = b
	}
	return out
}

func decodeAll(t *testing.T, b []byte) []Frame {
	t.Helper()
	d := NewDecoder()
	fr := d.Feed(b)
	if d.Pending() != 0 {
		t.Fatalf("decoder holds %d B after a complete stream", d.Pending())
	}
	return fr
}

func TestEncodeMatchesFirmwareFraming(t *testing.T) {
	got, err := Encode(CmdPing, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []byte{0xAA, 0x01, 0x00, 0x00, 0x01}; !bytes.Equal(got, want) {
		t.Fatalf("PING = % x, want % x", got, want)
	}
	got, _ = Encode(CmdSetParam, []byte{KeyTheme, 2})
	if want := []byte{0xAA, 0x2A, 0x00, 0x02, KeyTheme, 0x02, 0x2A ^ 0x02 ^ KeyTheme ^ 0x02}; !bytes.Equal(got, want) {
		t.Fatalf("SET_PARAM = % x, want % x", got, want)
	}
	if _, err := Encode(CmdPing, make([]byte, MaxTxPayload+1)); err == nil {
		t.Fatal("a payload over the device receive cap must be refused")
	}
}

func TestDecoderRejectsCorruptChecksum(t *testing.T) {
	g := golden(t)["ping"]
	bad := append([]byte(nil), g...)
	bad[len(bad)-1] ^= 0xFF
	d := NewDecoder()
	if fr := d.Feed(bad); len(fr) != 0 {
		t.Fatal("a frame with a bad checksum was accepted")
	}
	if d.BadChecksum != 1 {
		t.Fatalf("BadChecksum = %d, want 1", d.BadChecksum)
	}
}

func TestDecoderNeverAcceptsTruncated(t *testing.T) {
	g := golden(t)["status"]
	d := NewDecoder()
	if fr := d.Feed(g[:len(g)-1]); len(fr) != 0 {
		t.Fatal("a frame missing its checksum byte was accepted")
	}
	if fr := d.Feed(g[len(g)-1:]); len(fr) != 1 || fr[0].Cmd != RspStatus {
		t.Fatal("the completed frame was not returned once its last byte arrived")
	}
}

func TestDecoderResyncsAfterGarbage(t *testing.T) {
	g := golden(t)
	var s []byte
	s = append(s, "> OpenScope banner\r\n"...)
	s = append(s, 0xAA, 0x83, 0xFF, 0xFF) // a stray sync announcing a huge length
	s = append(s, 0xAA, 0x01)             // and a truncated header
	s = append(s, g["ping"]...)
	s = append(s, "tail text"...)
	s = append(s, g["nak_hw_refused"]...)
	d := NewDecoder()
	fr := d.Feed(s)
	if len(fr) != 2 || fr[0].Cmd != RspData || fr[1].Cmd != RspNak {
		t.Fatalf("got %d frames after garbage, want PING reply then NAK", len(fr))
	}
	if !bytes.Contains(d.TakeText(), []byte("banner")) {
		t.Fatal("shell text was not kept as text")
	}
}

func TestDecoderByteAtATime(t *testing.T) {
	g := golden(t)["waveform_both"]
	d := NewDecoder()
	var fr []Frame
	for i := range g {
		fr = append(fr, d.Feed(g[i:i+1])...)
	}
	if len(fr) != 2 {
		t.Fatalf("byte-at-a-time feed gave %d frames, want 2", len(fr))
	}
}

func TestGoldenStatus(t *testing.T) {
	fr := decodeAll(t, golden(t)["status"])
	s, err := ParseStatus(fr[0].Payload)
	if err != nil {
		t.Fatal(err)
	}
	if s.Mode != 2 || s.ModeName() != "siggen" || s.BatteryPct != 81 || s.BatteryMV != 4012 ||
		!s.CaptureReady() || s.OnUSB() || !s.BatteryKnown() || s.UptimeMS != 123456 ||
		s.USBTxStalls != 3 || s.USBHeals != 1 || s.FWVersion != "OpenScope Nov 25 2026 12:00:00" {
		t.Fatalf("status decoded wrong: %+v", s)
	}
	bad := append([]byte(nil), fr[0].Payload...)
	bad[0] = 2
	if _, err := ParseStatus(bad); err == nil {
		t.Fatal("an unknown protocol major must be refused")
	}
}

// The firmware's battery pin reads the USB supply while USB is connected,
// and it keeps the level from before USB came on: no level is shown then.
func TestBatteryLevelOnlyOnBatteryPower(t *testing.T) {
	for _, c := range []struct {
		name  string
		st    Status
		power string
		pct   int
		ok    bool
	}{
		{"on battery", Status{BatteryPct: 62, BatteryMV: 3870}, "battery", 62, true},
		{"booted on USB", Status{Flags: FlagCharging | FlagBattUnknown}, "usb", 0, false},
		{"USB plugged in later: stale level", Status{Flags: FlagCharging, BatteryPct: 62, BatteryMV: 3870}, "usb", 0, false},
		{"no reading yet", Status{Flags: FlagBattUnknown}, "unknown", 0, false},
	} {
		pct, _, ok := c.st.Battery()
		if c.st.Power() != c.power || pct != c.pct || ok != c.ok {
			t.Errorf("%s: power %q, battery %d %v; want %q, %d %v", c.name, c.st.Power(), pct, ok, c.power, c.pct, c.ok)
		}
	}
}

func TestGoldenMeter(t *testing.T) {
	fr := decodeAll(t, golden(t)["meter"])
	m, err := ParseMeter(fr[0].Payload)
	if err != nil {
		t.Fatal(err)
	}
	if m.UpdateCount != 4242 || m.Value != -3.292 || m.RawBCD != 3292 || m.DecimalPos != 3 ||
		m.Result() != "normal" || !m.Negative() || !m.Autorange() || m.AC() || m.Unit != "V" || m.Display != "-3.292" {
		t.Fatalf("meter decoded wrong: %+v", m)
	}
	if _, err := ParseMeter(fr[0].Payload[:len(fr[0].Payload)-1]); err == nil {
		t.Fatal("a meter frame shorter than its strings must be refused")
	}
}

func TestGoldenWaveform(t *testing.T) {
	fr := decodeAll(t, golden(t)["waveform_both"])
	if len(fr) != 2 {
		t.Fatalf("want 2 frames, got %d", len(fr))
	}
	w1, err := ParseWaveform(fr[0].Payload)
	if err != nil {
		t.Fatal(err)
	}
	w2, err := ParseWaveform(fr[1].Payload)
	if err != nil {
		t.Fatal(err)
	}
	if w1.Channel != 0 || w2.Channel != 1 || w1.FrameID != 1000 || w2.FrameID != 1000 {
		t.Fatalf("channels/frame ids wrong: %d/%d %d/%d", w1.Channel, w2.Channel, w1.FrameID, w2.FrameID)
	}
	if len(w1.Samples) != 1024 || w1.HeadSkip != 128 || w1.CountsPerDiv != 32 || w1.SampleRateHz != 12490 {
		t.Fatalf("header wrong: %+v", w1)
	}
	if w1.TimebaseTier() != "measured" || w1.VdivTier() != "measured" || w2.VdivTier() != "provisional" || !w1.TimeOrdered() {
		t.Fatalf("tiers wrong: tb=%s v1=%s v2=%s", w1.TimebaseTier(), w1.VdivTier(), w2.VdivTier())
	}
	if w2.Samples[200] != 200 {
		t.Fatal("CH2 samples not carried through")
	}
	if k := w1.VoltsPerCount(); math.Abs(k-1.264486/32) > 1e-9 {
		t.Fatalf("volts per count %v", k)
	}
	syn := append([]byte(nil), fr[0].Payload...)
	syn[5] |= WaveFlagSynthetic
	if _, err := ParseWaveform(syn); err == nil {
		t.Fatal("a frame flagged SYNTHETIC must be refused, not labelled")
	}
	zero := append([]byte(nil), fr[0].Payload...)
	copy(zero[0:4], []byte{0, 0, 0, 0})
	if _, err := ParseWaveform(zero); err == nil {
		t.Fatal("frame_id 0 (no committed record) must be refused")
	}
}

func TestGoldenState(t *testing.T) {
	fr := decodeAll(t, golden(t)["state"])
	if fr[0].Cmd != RspState {
		t.Fatalf("cmd 0x%02X", fr[0].Cmd)
	}
	s, err := ParseState(fr[0].Payload)
	if err != nil {
		t.Fatal(err)
	}
	checks := []struct {
		k    byte
		want float64
	}{
		{KeyMode, 0}, {KeyFrameGen, 1000}, {KeyTheme, 1}, {KeyTimebase, 0x10}, {KeySampleRate, 12490},
		{KeyCountsPerDiv, 32}, {KeyTrigLevel, -37}, {KeyTrigCode, 0x56},
		{KeyCh(0, KeyChVdiv), 6}, {KeyCh(0, KeyChUVPerDiv), 1264486},
		{KeyCh(1, KeyChCoupling), 1}, {KeySGFreq, 1234.5}, {KeySGOffset, -0.25},
		{KeyCh(1, KeyChPosition), -39}, {KeyCh(0, KeyChZero), 44.75}, {KeyTrigVolts, -1.25},
	}
	for _, c := range checks {
		v, ok := s.Get(c.k)
		if !ok || v.Number() != c.want {
			t.Errorf("key 0x%02X = %v (present %v), want %v", c.k, v.Number(), ok, c.want)
		}
	}
	if len(s.Unknown) != 0 {
		t.Fatalf("unexpected unknown keys %v", s.Unknown)
	}
}

func TestStateUnknownKeysAreKeptNotGuessed(t *testing.T) {
	p := []byte{StateVersion, KeyTheme, 1, 2, 0xEE, 3, 9, 9, 9, KeyMode, 1, 1}
	s, err := ParseState(p)
	if err != nil {
		t.Fatal(err)
	}
	if s.Int(KeyTheme, -1) != 2 || s.Int(KeyMode, -1) != 1 {
		t.Fatal("known keys around an unknown one were lost")
	}
	if raw, ok := s.Unknown[0xEE]; !ok || len(raw) != 3 {
		t.Fatal("unknown key not kept raw")
	}
}

func TestStateRejectsMalformed(t *testing.T) {
	cases := map[string][]byte{
		"wrong version":    {2, KeyTheme, 1, 0},
		"length vs type":   {StateVersion, KeyTrigLevel, 1, 5},
		"runs past end":    {StateVersion, KeySampleRate, 4, 1, 2},
		"truncated header": {StateVersion, KeyTheme},
		"empty":            {},
	}
	for name, p := range cases {
		if _, err := ParseState(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestEncodeSetParam(t *testing.T) {
	p, err := EncodeSetParam(KeyTrigLevel, -37)
	if err != nil || !bytes.Equal(p, []byte{KeyTrigLevel, 0xDB, 0xFF}) {
		t.Fatalf("i16 = % x, %v", p, err)
	}
	p, err = EncodeSetParam(KeySGFreq, 1234.5)
	if err != nil || len(p) != 5 || math.Float32frombits(uint32(p[1])|uint32(p[2])<<8|uint32(p[3])<<16|uint32(p[4])<<24) != 1234.5 {
		t.Fatalf("f32 = % x, %v", p, err)
	}
	for name, c := range map[string]struct {
		k byte
		v float64
	}{
		"read-only":  {KeyMode, 1},
		"measured":   {KeySampleRate, 1},
		"unknown":    {0xEE, 1},
		"u8 range":   {KeyTheme, 256},
		"u8 frac":    {KeyTheme, 1.5},
		"i16 range":  {KeyTrigLevel, 40000},
		"nan":        {KeySGFreq, math.NaN()},
		"inf":        {KeySGAmp, math.Inf(1)},
		"negative u": {KeyTheme, -1},
	} {
		if _, err := EncodeSetParam(c.k, c.v); err == nil {
			t.Errorf("%s: encoded", name)
		}
	}
}

func TestNakErrors(t *testing.T) {
	g := golden(t)
	for label, code := range map[string]byte{
		"nak_hw_refused":  ErrHWRefused,
		"nak_read_only":   ErrReadOnly,
		"nak_unknown_cmd": ErrUnknownCmd,
	} {
		fr := decodeAll(t, g[label])
		if fr[0].Cmd != RspNak || fr[0].Payload[0] != code {
			t.Errorf("%s: cmd 0x%02X code 0x%02X", label, fr[0].Cmd, fr[0].Payload[0])
		}
	}
	var err error = &NakError{Cmd: CmdSetParam, Code: ErrOutcomeUnknown}
	if !errors.Is(err, &NakError{Code: ErrOutcomeUnknown}) {
		t.Fatal("errors.Is on the code failed")
	}
	if !strings.Contains(err.Error(), "MAY have taken") {
		t.Fatalf("outcome-unknown must say it may have taken: %v", err)
	}
}

func TestKeyTableMatchesFirmwareContract(t *testing.T) {
	// Spot checks of the firmware key table (esp_comm.c key_table[]); a
	// divergence would make the host encode a length the device NAKs.
	for k, want := range map[byte]KeyInfo{
		KeyMode: {VTU8, false}, KeyTimebase: {VTU8, true}, KeySampleRate: {VTU32, false},
		KeyTrigLevel: {VTI16, true}, KeyCountsPerDiv: {VTU16, false}, KeySGFreq: {VTF32, true},
		KeyCh(1, KeyChUVPerDiv): {VTU32, false}, KeyCh(1, KeyChVdiv): {VTU8, true},
	} {
		if got, ok := LookupKey(k); !ok || got != want {
			t.Errorf("key 0x%02X = %+v, want %+v", k, got, want)
		}
	}
}

func TestModeAndButtonNames(t *testing.T) {
	for in, want := range map[string]byte{"scope": 0, "DMM": 1, "siggen": 2, "settings": 3, "2": 2} {
		if got, err := ModeByName(in); err != nil || got != want {
			t.Errorf("mode %q = %d, %v", in, got, err)
		}
	}
	if _, err := ModeByName("bogus"); err == nil {
		t.Error("bogus mode accepted")
	}
	if id, err := ButtonID("menu"); err != nil || id != 9 {
		t.Errorf("menu = %d, %v", id, err)
	}
	if _, err := ButtonID("16"); err == nil {
		t.Error("button 16 accepted")
	}
}
