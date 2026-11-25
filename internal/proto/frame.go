// Package proto is the OpenScope remote protocol: framing, constants and
// payload codecs. Pure functions over bytes, no I/O, testable without
// hardware.
//
// Wire format (docs/design/remote_protocol.md §3.3 in the firmware repo):
//
//	0xAA | cmd | len_hi | len_lo | payload | checksum
//	checksum = XOR of cmd, len_hi, len_lo and every payload byte
//
// The length is big-endian (as the firmware parser decodes it); multi-byte
// values inside payloads are little-endian.
//
// This mirrors firmware/src/drivers/esp_comm.h and the Python host in
// tools/openscope_host/openscope/proto.py (PR #41/#47).
package proto

import "fmt"

const (
	Sync      = 0xAA
	HeaderLen = 4

	// MaxTxPayload is the device's receive cap (ESP_MAX_PAYLOAD).
	MaxTxPayload = 256
	// MaxRxPayload bounds what the decoder will wait for. The firmware does
	// not cap replies, but none this host asks for is larger than a
	// WAVEFORM_FRAME (24 + 1024 B). Without the bound, a stray 0xAA in shell
	// text followed by bytes that read as a huge length would stall decoding.
	MaxRxPayload = 4096

	// ProtoMajor is STATUS byte 0; other majors are refused (§3.7).
	ProtoMajor = 1
)

// Host -> device commands.
const (
	CmdPing        = 0x01
	CmdStatus      = 0x08
	CmdButton      = 0x0A
	CmdGetMeter    = 0x21
	CmdGetWaveform = 0x22
	CmdGetState    = 0x23
	CmdSetMode     = 0x24
	CmdSetParam    = 0x2A
	CmdAction      = 0x2B
)

// Device -> host responses.
const (
	RspAck           = 0x81
	RspNak           = 0x82
	RspData          = 0x83
	RspStatus        = 0x85
	RspMeterFrame    = 0x90
	RspWaveformFrame = 0x91
	RspState         = 0x92
)

// Checksum is the XOR of every byte.
func Checksum(data []byte) byte {
	var c byte
	for _, b := range data {
		c ^= b
	}
	return c
}

// Encode builds one host->device frame. It refuses payloads the device would
// drop, so a caller never sends something that cannot work.
func Encode(cmd byte, payload []byte) ([]byte, error) {
	if len(payload) > MaxTxPayload {
		return nil, fmt.Errorf("payload %d B exceeds the device receive cap (%d B)", len(payload), MaxTxPayload)
	}
	out := make([]byte, 0, HeaderLen+len(payload)+1)
	out = append(out, Sync, cmd, byte(len(payload)>>8), byte(len(payload)))
	out = append(out, payload...)
	out = append(out, Checksum(out[1:]))
	return out, nil
}

// Frame is one decoded device->host frame.
type Frame struct {
	Cmd     byte
	Payload []byte
}

// Decoder is an incremental decoder for the device->host stream.
//
// The stream is shared with the ASCII shell, so bytes outside frames are
// expected (banner, echoes, prompts) and collected as text. A 0xAA that does
// not start a frame with a valid checksum is noise: the decoder skips exactly
// that byte and rescans, so one corrupt or truncated frame cannot hide the
// next good one. A frame is returned only once its checksum byte has arrived
// and matches.
type Decoder struct {
	buf         []byte
	text        []byte
	MaxPayload  int
	BadChecksum int
	Resyncs     int
}

// NewDecoder returns a decoder with the default receive bound.
func NewDecoder() *Decoder { return &Decoder{MaxPayload: MaxRxPayload} }

// Feed adds bytes and returns every complete, valid frame now available.
func (d *Decoder) Feed(data []byte) []Frame {
	d.buf = append(d.buf, data...)
	var frames []Frame
	for {
		i := indexByte(d.buf, Sync)
		if i < 0 {
			d.text = append(d.text, d.buf...)
			d.buf = d.buf[:0]
			return frames
		}
		if i > 0 {
			d.text = append(d.text, d.buf[:i]...)
			d.buf = d.buf[i:]
		}
		if len(d.buf) < HeaderLen {
			return frames // wait for the header
		}
		n := int(d.buf[2])<<8 | int(d.buf[3])
		if n > d.MaxPayload {
			d.skipSync()
			continue
		}
		total := HeaderLen + n + 1
		if len(d.buf) < total {
			return frames // truncated so far: never accept
		}
		if Checksum(d.buf[1:HeaderLen+n]) != d.buf[total-1] {
			d.BadChecksum++
			d.skipSync()
			continue
		}
		p := make([]byte, n)
		copy(p, d.buf[HeaderLen:HeaderLen+n])
		frames = append(frames, Frame{Cmd: d.buf[1], Payload: p})
		d.buf = d.buf[total:]
	}
}

// Pending is the number of bytes held back waiting for a possible frame.
func (d *Decoder) Pending() int { return len(d.buf) }

// TakeText returns and clears the non-frame bytes seen so far.
func (d *Decoder) TakeText() []byte {
	t := d.text
	d.text = nil
	return t
}

func (d *Decoder) skipSync() {
	// The 0xAA was not a frame start: it is text or noise. Keep scanning after it.
	d.Resyncs++
	d.text = append(d.text, d.buf[0])
	d.buf = d.buf[1:]
}

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}
