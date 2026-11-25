package proto

import "fmt"

// NAK error codes (esp_comm.h ESP_ERR_*).
const (
	ErrUnknownCmd        = 0x01
	ErrBadChecksum       = 0x02
	ErrBadLength         = 0x03
	ErrNotReady          = 0x07
	ErrUnsupported       = 0x09
	ErrNoCaptureData     = 0x0B
	ErrUnsupportedInMode = 0x0C
	ErrBadArg            = 0x0D
	ErrHWRefused         = 0x0E
	ErrUnknownKey        = 0x0F
	ErrReadOnly          = 0x10
	ErrOutcomeUnknown    = 0x11
)

var errorNames = map[byte]string{
	0x01: "UNKNOWN_CMD",
	0x02: "BAD_CHECKSUM",
	0x03: "BAD_LENGTH",
	0x04: "FLASH_WRITE",
	0x05: "FLASH_FULL",
	0x06: "INVALID_SLOT",
	0x07: "NOT_READY",
	0x08: "TRANSFER_ACTIVE",
	0x09: "UNSUPPORTED",
	0x0A: "TIMEOUT",
	0x0B: "NO_CAPTURE_DATA",
	0x0C: "UNSUPPORTED_IN_MODE",
	0x0D: "BAD_ARG",
	0x0E: "HW_REFUSED",
	0x0F: "UNKNOWN_KEY",
	0x10: "READ_ONLY",
	0x11: "OUTCOME_UNKNOWN",
}

var errorHints = map[byte]string{
	ErrUnknownCmd:        "this firmware does not know the command (an older build without the remote-control surface?)",
	ErrNoCaptureData:     "the scope has no real capture yet; the device never substitutes its demo trace",
	ErrUnsupportedInMode: "not available in the current mode (switch mode first)",
	ErrNotReady:          "the device could not do it right now; nothing changed, try again",
	ErrUnsupported:       "this firmware build does not implement it",
	ErrBadArg:            "value out of range",
	ErrHWRefused:         "the hardware write did not take; nothing changed",
	ErrUnknownKey:        "this firmware does not know that setting",
	ErrReadOnly:          "that value is reported, not settable",
	ErrOutcomeUnknown:    "the write started but did not finish in time; it MAY have taken (read the state)",
}

// ErrorName is the symbolic name of a NAK code.
func ErrorName(code byte) string {
	if n, ok := errorNames[code]; ok {
		return n
	}
	return fmt.Sprintf("0x%02X", code)
}

// NakError is a NAK reply to a request.
type NakError struct {
	Cmd  byte
	Code byte
}

func (e *NakError) Error() string {
	msg := fmt.Sprintf("device refused 0x%02X: %s", e.Cmd, ErrorName(e.Code))
	if h, ok := errorHints[e.Code]; ok {
		msg += " (" + h + ")"
	}
	return msg
}

// Is lets errors.Is match on the code alone: errors.Is(err, &NakError{Code: x}).
func (e *NakError) Is(target error) bool {
	t, ok := target.(*NakError)
	return ok && t.Code == e.Code && (t.Cmd == 0 || t.Cmd == e.Cmd)
}

// ProtocolError is a frame or payload that cannot be what it claims to be.
type ProtocolError struct{ Msg string }

func (e *ProtocolError) Error() string { return "protocol: " + e.Msg }

func protoErr(format string, a ...any) error { return &ProtocolError{Msg: fmt.Sprintf(format, a...)} }
