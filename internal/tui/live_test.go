package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/s00500/openscope-cli/internal/proto"
)

func testState() proto.State {
	v := func(t int, i int64) proto.Value { return proto.Value{Type: t, Int: i} }
	return proto.State{Version: 1, Values: map[byte]proto.Value{
		proto.KeyMode:       v(proto.VTU8, 0),
		proto.KeyRunning:    v(proto.VTU8, 1),
		proto.KeyTimebase:   v(proto.VTU8, 0x10),
		proto.KeySampleRate: v(proto.VTU32, 12490),
		proto.KeyRateTier:   v(proto.VTU8, 2),
		proto.KeyTrigMode:   v(proto.VTU8, 1),
		proto.KeyTrigEdge:   v(proto.VTU8, 0),
		proto.KeyTrigCode:   v(proto.VTU8, 0x9C),
		proto.KeyTrigLevel:  proto.Value{Type: proto.VTI16, Int: 0},
		proto.KeyFrameGen:   v(proto.VTU32, 1000),

		proto.KeyCh(0, proto.KeyChEnabled):  v(proto.VTU8, 1),
		proto.KeyCh(0, proto.KeyChVdiv):     v(proto.VTU8, 6),
		proto.KeyCh(0, proto.KeyChUVPerDiv): v(proto.VTU32, 1264486),
		proto.KeyCh(0, proto.KeyChVdivTier): v(proto.VTU8, 2),
		proto.KeyCh(1, proto.KeyChEnabled):  v(proto.VTU8, 0),
	}}
}

func testWave() proto.Waveform {
	s := make([]byte, 1024)
	for i := range s {
		if (i/32)%2 == 0 {
			s[i] = 170
		} else {
			s[i] = 90
		}
	}
	return proto.Waveform{FrameID: 1000, Channel: 0, Flags: proto.WaveFlagTimeOrdered | proto.WaveFlagVdivMeasured | proto.WaveFlagTBMeasured,
		TimebaseIdx: 0x10, VdivIdx: 6, SampleRateHz: 12490, UVPerDiv: 1264486, CountsPerDiv: 32, HeadSkip: 128, Samples: s}
}

func TestViewDrawsTraceAndReadouts(t *testing.T) {
	m := newModel(make(chan request, 8), "test")
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(stateMsg{testState()})
	m.Update(waveMsg{waves: []proto.Waveform{testWave()}, at: time.Now()})
	out := m.View()
	for _, want := range []string{"RUN", "2.56ms/div", "12.49 kS/s", "NORMAL", "CH1", "Vpp 3.16V", "f 195.2Hz"} {
		if !strings.Contains(out, want) {
			t.Errorf("view lacks %q", want)
		}
	}
	if !strings.ContainsRune(out, '⣿') && !strings.ContainsAny(out, "⡇⢸⠁⠈") {
		t.Error("no braille trace drawn")
	}
}

func TestViewRefusesToDrawWithoutCapture(t *testing.T) {
	m := newModel(make(chan request, 8), "test")
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.Update(stateMsg{testState()})
	m.Update(waveMsg{waves: []proto.Waveform{testWave()}, at: time.Now()})
	m.Update(noWaveMsg{"the device is in meter mode: press m to switch it to scope"})
	out := m.View()
	if !strings.Contains(out, "meter mode") {
		t.Fatal("the reason for no trace is not shown")
	}
	if strings.Contains(out, "Vpp") {
		t.Fatal("measurements of a stale capture are still shown")
	}
}

func TestKeysBecomeRequests(t *testing.T) {
	reqs := make(chan request, 8)
	m := newModel(reqs, "test")
	m.Update(stateMsg{testState()})
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'t'}})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	want := []struct {
		key byte
		v   int
	}{{proto.KeyTimebase, 0x11}, {proto.KeyTrigMode, 2}, {proto.KeyTrigLevel, 5}}
	for _, w := range want {
		select {
		case r := <-reqs:
			if r.key != w.key || r.value != w.v {
				t.Errorf("request key 0x%02X = %v, want 0x%02X = %v", r.key, r.value, w.key, w.v)
			}
		default:
			t.Fatalf("missing request for key 0x%02X", w.key)
		}
	}
}

func TestUnreportedKeyIsNeverAssumed(t *testing.T) {
	reqs := make(chan request, 8)
	m := newModel(reqs, "test")
	st := testState()
	delete(st.Values, proto.KeyTrigLevel)
	delete(st.Values, proto.KeyTrigSource)
	m.Update(stateMsg{st})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	if len(reqs) != 0 {
		t.Fatalf("%d request(s) sent for keys the firmware does not report", len(reqs))
	}
	if !strings.Contains(m.status, "not reported") {
		t.Fatalf("status %q does not say why", m.status)
	}
}

func TestStepStopsAtLimit(t *testing.T) {
	reqs := make(chan request, 8)
	m := newModel(reqs, "test")
	st := testState()
	st.Values[proto.KeyTimebase] = proto.Value{Type: proto.VTU8, Int: 20}
	m.Update(stateMsg{st})
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	if len(reqs) != 0 {
		t.Fatal("a step past the last timebase code was sent")
	}
}

func TestCanvasRender(t *testing.T) {
	c := NewCanvas(2, 1)
	c.Set(layerCH1, 0, 0)
	c.Set(layerCH1, 1, 3)
	c.Set(layerGrid, 3, 0)
	out := []rune(stripANSI(c.Render([layerCount]lipgloss.Style{})))
	if len(out) != 2 || out[0] != rune(0x2800+0x01+0x80) || out[1] != rune(0x2800+0x08) {
		t.Fatalf("canvas = %q", string(out))
	}
}

func stripANSI(s string) string {
	var b strings.Builder
	esc := false
	for _, r := range s {
		switch {
		case r == 0x1b:
			esc = true
		case esc && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'):
			esc = false
		case !esc:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// reply answers the request in flight as a device would: state with key = v.
func reply(t *testing.T, m *model, reqs chan request, set func(proto.State)) request {
	t.Helper()
	select {
	case r := <-reqs:
		st := testState()
		set(st)
		m.Update(resultMsg{req: r, st: st})
		return r
	default:
		t.Fatal("no request in flight")
	}
	return request{}
}

func TestPressesAddUpWhileOneIsInFlight(t *testing.T) {
	reqs := make(chan request, 8)
	m := newModel(reqs, "test")
	m.Update(stateMsg{testState()})
	for i := 0; i < 3; i++ {
		m.Update(tea.KeyMsg{Type: tea.KeyRight})
	}
	if len(reqs) != 1 {
		t.Fatalf("%d requests queued for one key, want exactly 1 in flight", len(reqs))
	}
	tb := func(v int64) func(proto.State) {
		return func(st proto.State) { st.Values[proto.KeyTimebase] = proto.Value{Type: proto.VTU8, Int: v} }
	}
	if r := reply(t, m, reqs, tb(0x11)); r.value != 0x11 {
		t.Fatalf("first request = 0x%02X, want 0x11", r.value)
	}
	// the two presses made meanwhile go out as one request to where they lead
	if r := reply(t, m, reqs, tb(0x13)); r.value != 0x13 {
		t.Fatalf("second request = 0x%02X, want 0x13 (three presses from 0x10)", r.value)
	}
	if len(reqs) != 0 || len(m.pend) != 0 {
		t.Fatalf("still pending after the target was reached: %d queued, %v", len(reqs), m.pend)
	}
	if !strings.Contains(m.status, "time/div") {
		t.Fatalf("status %q does not describe the new time/div", m.status)
	}
}

func TestBackAndForthEndsWhereItStarted(t *testing.T) {
	reqs := make(chan request, 8)
	m := newModel(reqs, "test")
	m.Update(stateMsg{testState()})
	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m.Update(tea.KeyMsg{Type: tea.KeyDown})
	vk := proto.KeyCh(0, proto.KeyChVdiv)
	reply(t, m, reqs, func(st proto.State) { st.Values[vk] = proto.Value{Type: proto.VTU8, Int: 7} })
	r := reply(t, m, reqs, func(proto.State) {})
	if r.key != vk || r.value != 6 {
		t.Fatalf("request = 0x%02X %d, want the range sent back to 6", r.key, r.value)
	}
}

func TestFailedWriteDropsTheTarget(t *testing.T) {
	reqs := make(chan request, 8)
	m := newModel(reqs, "test")
	m.Update(stateMsg{testState()})
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	r := <-reqs
	m.Update(resultMsg{req: r, err: errors.New("NAK hw refused")})
	if len(reqs) != 0 || len(m.pend) != 0 {
		t.Fatal("a refused write was followed by another attempt")
	}
	if m.statusOK || !strings.Contains(m.status, "refused") {
		t.Fatalf("status %q does not report the refusal", m.status)
	}
}

func TestOldCaptureIsMarkedAfterAChange(t *testing.T) {
	reqs := make(chan request, 8)
	m := newModel(reqs, "test")
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 30})
	m.Update(stateMsg{testState()})
	m.Update(waveMsg{waves: []proto.Waveform{testWave()}, at: time.Now()})
	if strings.Contains(stripANSI(m.View()), "waiting for a capture") {
		t.Fatal("a current capture is marked as old")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRight})
	out := stripANSI(m.View())
	if !strings.Contains(out, "→ 0x11") {
		t.Fatal("the pending timebase is not shown")
	}
	reply(t, m, reqs, func(st proto.State) { st.Values[proto.KeyTimebase] = proto.Value{Type: proto.VTU8, Int: 0x11} })
	out = stripANSI(m.View())
	if !strings.Contains(out, "waiting for a capture") || !strings.Contains(out, "previous setting") {
		t.Fatal("the capture taken at the old timebase is not marked")
	}
}

func TestHelpColumnsLineUp(t *testing.T) {
	m := newModel(make(chan request, 8), "test")
	for _, w := range []int{140, 60} {
		m.width, m.height = w, 60
		lines := strings.Split(stripANSI(m.helpView()), "\n")
		col := func(desc string) int {
			for _, l := range lines {
				if i := strings.Index(l, desc); i >= 0 {
					return len([]rune(l[:i]))
				}
			}
			t.Fatalf("width %d: help lacks %q", w, desc)
			return -1
		}
		if a, b := col("run / stop"), col("V/div larger"); a != b {
			t.Fatalf("width %d: descriptions start at columns %d and %d", w, a, b)
		}
	}
}

func TestLinesNeverWrap(t *testing.T) {
	m := newModel(make(chan request, 8), "test")
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 20})
	m.Update(stateMsg{testState()})
	m.Update(waveMsg{waves: []proto.Waveform{testWave()}, at: time.Now()})
	m.setStatus("a long status line that would wrap the terminal and push the plot off the screen", true)
	out := m.View()
	if n := len(strings.Split(out, "\n")); n > 20 {
		t.Fatalf("view is %d lines for a 20-line terminal", n)
	}
	for _, l := range strings.Split(stripANSI(out), "\n") {
		if n := len([]rune(l)); n > 60 {
			t.Fatalf("line of %d cells in a 60-cell terminal: %q", n, l)
		}
	}
}
