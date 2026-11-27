package params

import (
	"fmt"

	"github.com/s00500/openscope-cli/internal/proto"
)

// TimebaseText is s/div and rate when the code in force has a measured rate,
// else the code and why there is no time scale. "~" marks a provisional rate.
func TimebaseText(st proto.State) string {
	code := st.Int(proto.KeyTimebase, -1)
	rate := float64(st.Int(proto.KeySampleRate, 0))
	if rate <= 0 {
		why := "no measured rate for this code"
		if hw, ok := st.Get(proto.KeyTimebaseHW); ok && int(hw.Int) != code {
			why = fmt.Sprintf("hardware is at 0x%02X", hw.Int)
		}
		return fmt.Sprintf("--/div (0x%02X, %s)", code, why)
	}
	mark := ""
	if st.Int(proto.KeyRateTier, 0) == 1 {
		mark = "~"
	}
	return fmt.Sprintf("%s%s/div  %s  (0x%02X)", mark, FormatSeconds(SecondsPerDiv(rate)), FormatRate(rate), code)
}

// VdivText is V/div (probe applied) for a calibrated range of channel c (0 or
// 1), else the range and that the trace is in counts.
func VdivText(st proto.State, c int) string {
	r := st.Int(proto.KeyCh(c, proto.KeyChVdiv), 0)
	uv := float64(st.Int(proto.KeyCh(c, proto.KeyChUVPerDiv), 0))
	if uv <= 0 {
		return fmt.Sprintf("counts (range %d is not calibrated)", r)
	}
	v := uv / 1e6
	if st.Int(proto.KeyCh(c, proto.KeyChProbe), 0) == 1 {
		v *= 10
	}
	mark := ""
	if st.Int(proto.KeyCh(c, proto.KeyChVdivTier), 0) == 1 {
		mark = "~"
	}
	return fmt.Sprintf("%s%s/div (range %d)", mark, FormatVolts(v), r)
}

// FormatRate formats a sample rate.
func FormatRate(r float64) string {
	switch {
	case r >= 1e6:
		return fmt.Sprintf("%.3g MS/s", r/1e6)
	case r >= 1e3:
		return fmt.Sprintf("%.4g kS/s", r/1e3)
	}
	return fmt.Sprintf("%.0f S/s", r)
}

// RowsPerDiv is the LCD rows in one vertical division, the unit of
// chN.position (MOVE_ROWS_PER_DIV in the firmware).
const RowsPerDiv = 26

// PositionText is a channel position in divisions, such as "+1.5 div".
func PositionText(rows int) string {
	return fmt.Sprintf("%+.1f div", float64(rows)/RowsPerDiv)
}

// SignedVolts formats volts with their sign, such as "+1.23V" or "-45mV".
func SignedVolts(v float64) string {
	if v > 0 {
		return "+" + FormatVolts(v)
	}
	return FormatVolts(v)
}

// TrigLevelText is the trigger level as the device can back it: volts at
// the source's probe tip when the firmware reports them (EXP-89), else the
// level and the register code, as the LCD then shows.
func TrigLevelText(st proto.State) string {
	if v, ok := st.Get(proto.KeyTrigVolts); ok {
		return SignedVolts(v.Float)
	}
	return fmt.Sprintf("%+d (code 0x%02X)", st.Int(proto.KeyTrigLevel, 0), st.Int(proto.KeyTrigCode, 0))
}

// AbsVolts turns a record count of channel c into volts at the probe tip,
// from the channel's zero and the gain vpc (volts per count at the BNC). ok
// is false without a zero or a gain: no absolute volt without both.
func AbsVolts(st proto.State, c int, count, vpc float64) (float64, bool) {
	z, ok := st.Get(proto.KeyCh(c, proto.KeyChZero))
	if !ok || vpc <= 0 {
		return 0, false
	}
	v := (count - z.Float) * vpc
	if st.Int(proto.KeyCh(c, proto.KeyChProbe), 0) == 1 {
		v *= 10
	}
	return v, true
}
