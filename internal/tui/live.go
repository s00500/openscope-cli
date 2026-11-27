// Package tui is the full-screen live scope view.
//
// One worker goroutine owns the device (the protocol is half-duplex and has
// no request ids). It polls the small STATE reply and fetches a waveform only
// when the capture generation moves, so the USB budget goes to new data.
// Key presses become SET_PARAM requests to the same worker, and every reply
// is the device's own state read back, so the screen shows what the
// instrument did, not what was asked.
package tui

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/s00500/openscope-cli/internal/broker"
	"github.com/s00500/openscope-cli/internal/device"
	"github.com/s00500/openscope-cli/internal/measure"
	"github.com/s00500/openscope-cli/internal/params"
	"github.com/s00500/openscope-cli/internal/proto"
	"github.com/s00500/openscope-cli/internal/screenshot"
)

// Options for the live view.
type Options struct {
	PollInterval time.Duration // STATE poll period
	ShotDir      string        // where S saves screenshots ("" = current directory)
	// Broker, when set, is the socket other openscope commands reach the
	// device through while the view holds it (see package broker).
	Broker net.Listener
}

// Run shows the live view until the user quits.
func Run(d *device.Device, opt Options) error {
	if opt.PollInterval <= 0 {
		opt.PollInterval = 60 * time.Millisecond
	}
	reqs := make(chan request, 8)
	m := newModel(reqs, d.Port())
	p := tea.NewProgram(m, tea.WithAltScreen())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker(ctx, d, reqs, p.Send, opt, &m.frozen)
	}()
	brokered := make(chan struct{})
	go func() {
		defer close(brokered)
		if opt.Broker != nil {
			h := host{reqs: reqs, send: p.Send, port: d.Port()}
			if err := broker.Serve(ctx, opt.Broker, h, "live", ""); err != nil {
				p.Send(noteMsg{err: fmt.Errorf("sharing the scope with other openscope commands stopped: %w", err)})
			}
		}
	}()
	_, err := p.Run()
	cancel()
	<-brokered
	<-done
	return err
}

// host runs other openscope commands' device calls on the worker
// (broker.Host).
type host struct {
	reqs chan<- request
	send func(tea.Msg)
	port string
}

func (h host) Do(ctx context.Context, fn func(device.Scope) error) error {
	c := broker.NewCall(fn)
	select {
	case h.reqs <- request{kind: reqCall, call: c}:
	case <-ctx.Done():
		return ctx.Err()
	}
	return c.Wait(ctx)
}

func (h host) Note(w broker.Write) { h.send(noteMsg{w: w}) }
func (h host) Port() string        { return h.port }

// ─── worker ─────────────────────────────────────────────────────────

type reqKind int

const (
	reqParam reqKind = iota // SET_PARAM key = value
	reqMode                 // SET_MODE mode
	reqShot                 // screenshot of the LCD
	reqCall                 // a device call from another openscope process
)

type request struct {
	kind  reqKind
	key   byte
	value int
	mode  byte
	call  *broker.Call
}

type stateMsg struct{ st proto.State }
type waveMsg struct {
	waves []proto.Waveform
	at    time.Time
}
type noWaveMsg struct{ reason string }
type linkErrMsg struct{ err error }

// noteMsg is a write another openscope process made (w), or a problem with
// sharing the scope (err).
type noteMsg struct {
	w   broker.Write
	err error
}

// resultMsg answers one request; st is the device state read back after a
// write.
type resultMsg struct {
	req  request
	st   proto.State
	err  error
	note string
}

func worker(ctx context.Context, d *device.Device, reqs <-chan request, send func(tea.Msg), opt Options, frozen *atomic.Bool) {
	var lastGen uint32
	lastFetch := time.Time{}
	handle := func(r request) {
		if r.kind == reqCall {
			r.call.Run(d)
			return
		}
		res := resultMsg{req: r}
		switch r.kind {
		case reqMode:
			res.st, res.err = d.SetMode(r.mode)
		case reqParam:
			res.st, res.err = d.SetParam(r.key, float64(r.value))
		case reqShot:
			res.note, res.err = takeShot(d, opt.ShotDir)
		}
		send(res)
	}
	for {
		// Writes first: a key press should not wait behind a poll.
		select {
		case <-ctx.Done():
			return
		case r := <-reqs:
			handle(r)
			continue
		default:
		}

		st, err := d.State()
		if err != nil {
			send(linkErrMsg{err})
			if sleepCtx(ctx, 500*time.Millisecond) {
				return
			}
			continue
		}
		send(stateMsg{st})

		mode := st.Int(proto.KeyMode, -1)
		mask := byte(0)
		if st.Int(proto.KeyCh(0, proto.KeyChEnabled), 1) != 0 {
			mask |= proto.WaveMaskCH1
		}
		if st.Int(proto.KeyCh(1, proto.KeyChEnabled), 1) != 0 {
			mask |= proto.WaveMaskCH2
		}
		gen, hasGen := st.Get(proto.KeyFrameGen)
		fresh := (!hasGen && time.Since(lastFetch) > 150*time.Millisecond) || // older firmware: plain poll
			(hasGen && gen.Int != 0 && uint32(gen.Int) != lastGen)
		switch {
		case mode != 0:
			send(noWaveMsg{fmt.Sprintf("the device is in %s mode: press m to switch it to scope", proto.ModeName(mode))})
		case mask == 0:
			send(noWaveMsg{"both channels are off: press 1 or 2"})
		case hasGen && gen.Int == 0:
			send(noWaveMsg{"no capture yet (the device never sends its demo trace)"})
		case fresh && !frozen.Load() && (st.Int(proto.KeyRunning, 1) != 0 || lastGen == 0):
			// STOP holds the trace, as the LCD does: the device keeps
			// committing records while stopped, only its LCD stops redrawing.
			lastFetch = time.Now()
			waves, err := d.Waveform(mask)
			var nak *proto.NakError
			switch {
			case err == nil:
				lastGen = waves[0].FrameID
				send(waveMsg{waves: waves, at: time.Now()})
			case errors.As(err, &nak):
				send(noWaveMsg{nak.Error()})
			default:
				send(linkErrMsg{err})
			}
		}

		select {
		case <-ctx.Done():
			return
		case r := <-reqs:
			handle(r)
		case <-time.After(opt.PollInterval):
		}
	}
}

// takeShot saves the LCD as a PNG, pausing RUN for it if the trace keeps
// tearing the capture.
func takeShot(d *device.Device, dir string) (string, error) {
	res, err := screenshot.Capture(d, screenshot.Options{Hold: true})
	if err == nil && res.ResumeErr == nil {
		var path string
		if path, err = screenshot.Save(dir, res.Screen, 2); err == nil {
			if abs, aerr := filepath.Abs(path); aerr == nil {
				path = abs
			}
			note := "screenshot saved: " + path
			if res.Held {
				note += " (RUN paused for it)"
			}
			return note, nil
		}
	}
	if res.ResumeErr != nil {
		return "", fmt.Errorf("RUN was paused for the capture and could not be restarted: %v", res.ResumeErr)
	}
	return "", err
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return true
	case <-time.After(d):
		return false
	}
}

// ─── model ──────────────────────────────────────────────────────────

var (
	colCH1    = lipgloss.Color("#F5C542")
	colCH2    = lipgloss.Color("#3FD0E0")
	colGrid   = lipgloss.Color("#3A4250")
	colMarker = lipgloss.Color("#F08A3C")
	colDim    = lipgloss.Color("#7A8496")
	colStale  = lipgloss.Color("#505866")
	colErr    = lipgloss.Color("#FF6B6B")
	colOK     = lipgloss.Color("#6BD68A")

	styCH1    = lipgloss.NewStyle().Foreground(colCH1)
	styCH2    = lipgloss.NewStyle().Foreground(colCH2)
	styDim    = lipgloss.NewStyle().Foreground(colDim)
	styStale  = lipgloss.NewStyle().Foreground(colStale)
	styErr    = lipgloss.NewStyle().Foreground(colErr)
	styOK     = lipgloss.NewStyle().Foreground(colOK).Bold(true)
	styStop   = lipgloss.NewStyle().Foreground(colErr).Bold(true)
	styTitle  = lipgloss.NewStyle().Bold(true)
	styBorder = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colGrid)
	styKey    = lipgloss.NewStyle().Foreground(colMarker)
)

// pending is a setting the user has asked for that the device has not
// confirmed yet. Only one request per key is on the wire at a time; presses
// that arrive meanwhile move `want`, and the next request goes there. So a
// burst of arrow presses adds up instead of collapsing into one step, and a
// held key never queues more work than the device can do.
type pending struct {
	want     int
	inflight bool
}

type model struct {
	reqs     chan request
	port     string
	width    int
	height   int
	st       proto.State
	hasState bool
	waves    []proto.Waveform
	waveAt   time.Time
	frames   []time.Time
	noWave   string
	linkErr  string
	status   string
	statusOK bool
	statusAt time.Time
	pend     map[byte]*pending
	shooting bool
	sel      int // channel the arrow keys adjust
	divs     int
	autofit  bool
	help     bool
	frozen   atomic.Bool
}

func newModel(reqs chan request, port string) *model {
	return &model{reqs: reqs, port: port, divs: 10, pend: map[byte]*pending{}}
}

func (m *model) Init() tea.Cmd { return tickCmd() }

type tickMsg time.Time

func tickCmd() tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tickMsg:
		return m, tickCmd()
	case stateMsg:
		m.st, m.hasState, m.linkErr = msg.st, true, ""
	case waveMsg:
		m.waves, m.waveAt, m.noWave, m.linkErr = msg.waves, msg.at, "", ""
		m.frames = append(m.frames, msg.at)
		if len(m.frames) > 20 {
			m.frames = m.frames[len(m.frames)-20:]
		}
	case noWaveMsg:
		m.noWave = msg.reason
	case linkErrMsg:
		m.linkErr = msg.err.Error()
	case resultMsg:
		m.result(msg)
	case noteMsg:
		m.note(msg)
	case tea.KeyMsg:
		return m, m.key(msg)
	}
	return m, nil
}

func (m *model) setStatus(s string, ok bool) {
	m.status, m.statusOK, m.statusAt = s, ok, time.Now()
}

func (m *model) post(r request) bool {
	select {
	case m.reqs <- r:
		return true
	default:
		m.setStatus("busy: the device has not answered the last requests yet", false)
		return false
	}
}

func (m *model) result(r resultMsg) {
	switch r.req.kind {
	case reqShot:
		m.shooting = false
		if r.err != nil {
			m.setStatus("screenshot: "+r.err.Error(), false)
		} else {
			m.setStatus(r.note, true)
		}
		return
	case reqMode:
		if r.err != nil {
			m.setStatus("mode: "+r.err.Error(), false)
			return
		}
		m.st, m.hasState = r.st, true
		m.setStatus("device in "+proto.ModeName(m.st.Int(proto.KeyMode, -1))+" mode", true)
		return
	}
	k := r.req.key
	pe := m.pend[k]
	if r.err != nil {
		delete(m.pend, k)
		m.setStatus(m.keyName(k)+": "+r.err.Error(), false)
		return
	}
	m.st, m.hasState = r.st, true
	if pe != nil && pe.want != r.req.value {
		// more presses arrived while this one was on the wire
		pe.inflight = false
		m.want(k, pe.want)
		return
	}
	delete(m.pend, k)
	m.setStatus(m.describe(k), true)
}

// note shows a write another openscope process made.
func (m *model) note(n noteMsg) {
	if n.err != nil {
		m.setStatus(n.err.Error(), false)
		return
	}
	w := n.w
	if w.State != nil {
		m.st, m.hasState = *w.State, true
	}
	text := w.String()
	if w.Kind == "param" && w.Err == nil && w.State != nil {
		text = m.describe(w.Key)
	}
	m.setStatus("cli: "+text, w.Err == nil)
}

// want asks the device for key = v, or retargets the request in flight.
func (m *model) want(k byte, v int) {
	pe := m.pend[k]
	if pe == nil {
		pe = &pending{}
		m.pend[k] = pe
	}
	pe.want = v
	if pe.inflight {
		return
	}
	if !m.post(request{kind: reqParam, key: k, value: v}) {
		delete(m.pend, k)
		return
	}
	pe.inflight = true
}

// target is where a key is heading: the value still pending, else the value
// the device last reported. A key the firmware does not report is never
// assumed: the change is refused.
func (m *model) target(name string) (params.Param, int, bool) {
	p, _ := params.Find(name)
	if pe := m.pend[p.Key]; pe != nil {
		return p, pe.want, true
	}
	v, ok := m.st.Get(p.Key)
	if !ok {
		m.setStatus(name+" is not reported by this firmware", false)
		return p, 0, false
	}
	return p, int(v.Int), true
}

func (m *model) cycle(name string, dir int) {
	p, cur, ok := m.target(name)
	if !ok {
		return
	}
	n := len(p.Enum)
	if p.Kind == params.Bool {
		n = 2
	}
	m.want(p.Key, ((cur+dir)%n+n)%n)
}

func (m *model) step(name string, dir, lo, hi int) {
	p, cur, ok := m.target(name)
	if !ok {
		return
	}
	next := min(max(cur+dir, lo), hi)
	if next == cur {
		m.setStatus(fmt.Sprintf("%s is already at its limit", m.keyName(p.Key)), false)
		return
	}
	m.want(p.Key, next)
}

func (m *model) key(k tea.KeyMsg) tea.Cmd {
	if m.help {
		m.help = false
		return nil
	}
	ch := fmt.Sprintf("ch%d", m.sel+1)
	switch k.String() {
	case "q", "ctrl+c", "esc":
		return tea.Quit
	case "?", "h":
		m.help = true
	case " ":
		m.cycle("running", 1)
	case "left":
		m.step("timebase", -1, 0, 20)
	case "right":
		m.step("timebase", +1, 0, 20)
	case "up":
		m.step(ch+".vdiv", +1, 0, 9)
	case "down":
		m.step(ch+".vdiv", -1, 0, 9)
	case "tab":
		m.sel = 1 - m.sel
	case "1":
		m.cycle("ch1.enabled", 1)
	case "2":
		m.cycle("ch2.enabled", 1)
	case "t":
		m.cycle("trig.mode", 1)
	case "e":
		m.cycle("trig.edge", 1)
	case "s":
		m.cycle("trig.source", 1)
	case "[":
		m.step("trig.level", -5, -100, 100)
	case "]":
		m.step("trig.level", +5, -100, 100)
	case "c":
		// DC <-> AC only: the GND relay state is not reachable
		p, cur, ok := m.target(ch + ".coupling")
		if ok {
			m.want(p.Key, 1-min(cur, 1))
		}
	case "p":
		m.cycle(ch+".probe", 1)
	case "m":
		m.post(request{kind: reqMode, mode: 0})
	case "S":
		if !m.shooting && m.post(request{kind: reqShot}) {
			m.shooting = true
		}
	case "z":
		m.autofit = !m.autofit
	case "+", "=":
		m.divs = map[int]int{10: 20, 20: 28, 28: 28}[m.divs]
	case "-", "_":
		m.divs = map[int]int{28: 20, 20: 10, 10: 10}[m.divs]
	case "f":
		m.frozen.Store(!m.frozen.Load())
	}
	return nil
}

// ─── text for settings ──────────────────────────────────────────────

func (m *model) keyName(k byte) string {
	if p, ok := params.ByKey(k); ok {
		return p.Name
	}
	return fmt.Sprintf("key 0x%02X", k)
}

// describe is the one-line answer to a confirmed change, in the units the
// device can back.
func (m *model) describe(k byte) string {
	switch k {
	case proto.KeyTimebase:
		return "time/div " + m.timebaseText()
	case proto.KeyTrigLevel:
		return "trigger level " + params.TrigLevelText(m.st)
	}
	for c := 0; c < 2; c++ {
		if k == proto.KeyCh(c, proto.KeyChVdiv) {
			return fmt.Sprintf("CH%d %s", c+1, m.vdivText(c))
		}
	}
	name := m.keyName(k)
	return name + " " + m.fmtVal(name)
}

// timebaseText is s/div and rate when the code in force has a measured rate,
// else the code and why there is no time scale.
func (m *model) timebaseText() string { return params.TimebaseText(m.st) }

// vdivText is V/div (probe applied) for a calibrated range, else the range
// and that the trace is in counts.
func (m *model) vdivText(c int) string { return params.VdivText(m.st, c) }

// pendText is " → <target>…" while a key is on its way, else "".
func (m *model) pendText(k byte, f func(int) string) string {
	if pe := m.pend[k]; pe != nil {
		return styKey.Render(" → " + f(pe.want) + "…")
	}
	return ""
}

// stale: the capture on screen was taken at a timebase or range that is no
// longer in force (or is about to change).
func (m *model) stale(w proto.Waveform) bool {
	vk := proto.KeyCh(w.Channel, proto.KeyChVdiv)
	if m.pend[proto.KeyTimebase] != nil || m.pend[vk] != nil {
		return true
	}
	var tk byte = proto.KeyTimebaseHW
	if _, ok := m.st.Get(tk); !ok {
		tk = proto.KeyTimebase
	}
	if v, ok := m.st.Get(tk); ok && int(v.Int) != w.TimebaseIdx {
		return true
	}
	if v, ok := m.st.Get(vk); ok && int(v.Int) != w.VdivIdx {
		return true
	}
	return false
}

// ─── view ───────────────────────────────────────────────────────────

func (m *model) View() string {
	if m.width < 40 || m.height < 12 {
		return "terminal too small for the live view (need 40x12)"
	}
	if m.help {
		return m.helpView()
	}
	fit := lipgloss.NewStyle().MaxWidth(m.width)
	header := fit.Render(m.headerView())
	badges := fit.Render(m.badgeView())
	footer := fit.Render(m.footerView())
	status := fit.Render(m.statusView())
	plotH := m.height - lipgloss.Height(header) - lipgloss.Height(badges) - lipgloss.Height(footer) - lipgloss.Height(status) - 2
	plotW := m.width - 2
	if plotH < 3 {
		plotH = 3
	}
	plot := styBorder.Render(m.plotView(plotW, plotH))
	return lipgloss.JoinVertical(lipgloss.Left, header, badges, plot, footer, status)
}

func (m *model) val(name string) (params.Param, proto.Value, bool) {
	p, _ := params.Find(name)
	v, ok := m.st.Get(p.Key)
	return p, v, ok
}

func (m *model) fmtVal(name string) string {
	p, v, ok := m.val(name)
	if !ok {
		return "?"
	}
	return p.Format(v)
}

func (m *model) headerView() string {
	if !m.hasState {
		return styTitle.Render("OpenScope live") + styDim.Render("  "+m.port+"  connecting...")
	}
	run := styOK.Render("RUN")
	if m.st.Int(proto.KeyRunning, 1) == 0 {
		run = styStop.Render("STOP")
	}
	run += m.pendText(proto.KeyRunning, func(v int) string { return map[int]string{0: "STOP", 1: "RUN"}[v] })
	hex := func(v int) string { return fmt.Sprintf("0x%02X", v) }
	edge := map[int]string{0: "↑", 1: "↓"}[m.st.Int(proto.KeyTrigEdge, 0)]
	trig := fmt.Sprintf("Trig %s %s %s level %s",
		strings.ToUpper(m.fmtVal("trig.mode")), edge, strings.ToUpper(m.fmtVal("trig.source")),
		params.TrigLevelText(m.st)) +
		m.pendText(proto.KeyTrigLevel, func(v int) string { return fmt.Sprintf("%+d", v) })
	fps := ""
	if n := len(m.frames); n >= 2 {
		dt := m.frames[n-1].Sub(m.frames[0]).Seconds()
		if dt > 0 {
			fps = fmt.Sprintf("%.1f cap/s", float64(n-1)/dt)
		}
	}
	frozen := ""
	if m.frozen.Load() {
		frozen = styKey.Render(" FROZEN")
	}
	parts := []string{
		styTitle.Render("OpenScope") + " " + run + frozen,
		"H " + m.timebaseText() + m.pendText(proto.KeyTimebase, hex),
		trig,
		styDim.Render(fps),
	}
	return strings.Join(parts, styDim.Render("  │  "))
}

func (m *model) chanLabel(c int) string {
	n := fmt.Sprintf("ch%d", c+1)
	sty := styCH1
	if c == 1 {
		sty = styCH2
	}
	if m.st.Int(proto.KeyCh(c, proto.KeyChEnabled), 1) == 0 {
		return styDim.Render(strings.ToUpper(n) + " off")
	}
	r := m.st.Int(proto.KeyCh(c, proto.KeyChVdiv), 0)
	vdiv := "counts"
	if uv := float64(m.st.Int(proto.KeyCh(c, proto.KeyChUVPerDiv), 0)); uv > 0 {
		vdiv = strings.SplitN(m.vdivText(c), " ", 2)[0]
	}
	sel := " "
	if c == m.sel {
		sel = "▸"
	}
	return sty.Render(fmt.Sprintf("%s%s %s r%d %s %s", sel, strings.ToUpper(n), vdiv, r,
		strings.ToUpper(m.fmtVal(n+".coupling")), m.fmtVal(n+".probe"))) +
		m.pendText(proto.KeyCh(c, proto.KeyChVdiv), func(v int) string { return fmt.Sprintf("r%d", v) })
}

func (m *model) badgeView() string {
	if !m.hasState {
		return ""
	}
	view := ""
	if _, v, ok := m.val("view"); ok && v.Int != 0 {
		view = styDim.Render("  device view: " + m.fmtVal("view"))
	}
	waiting := ""
	if m.noWave == "" {
		for _, w := range m.waves {
			if m.stale(w) {
				waiting = styKey.Render("   waiting for a capture at the new setting")
				break
			}
		}
	}
	return m.chanLabel(0) + "   " + m.chanLabel(1) +
		styDim.Render(fmt.Sprintf("   [%d div%s]", m.divs, map[bool]string{true: " autofit", false: ""}[m.autofit])) +
		view + waiting
}

func (m *model) window(w proto.Waveform) (int, int) {
	span := m.divs * 32
	n := len(w.Samples)
	start := w.HeadSkip
	if w.TimeOrdered() {
		start = 512 - span/2
	}
	if start < w.HeadSkip {
		start = w.HeadSkip
	}
	end := start + span
	if end > n {
		end = n
		start = end - span
		if start < w.HeadSkip {
			start = w.HeadSkip
		}
	}
	return start, end
}

func (m *model) plotView(w, h int) string {
	c := NewCanvas(w, h)
	dw, dh := c.DotsW(), c.DotsH()

	// graticule: the window's divisions x 8 vertical divisions, one dot per
	// cell, the centre lines twice as dense (like the LCD's GRID_CENTER)
	for i := 1; i < m.divs; i++ {
		x := i * (dw - 1) / m.divs
		step := 4
		if i*2 == m.divs {
			step = 2
		}
		for y := 1; y < dh; y += step {
			c.Set(layerGrid, x, y)
		}
	}
	for j := 1; j < 8; j++ {
		y := j * (dh - 1) / 8
		step := 4
		if j == 4 {
			step = 2
		}
		for x := 0; x < dw; x += step {
			c.Set(layerGrid, x, y)
		}
	}

	styles := [layerCount]lipgloss.Style{
		lipgloss.NewStyle().Foreground(colGrid),
		lipgloss.NewStyle().Foreground(colMarker),
		styCH2, styCH1,
	}
	stale := m.noWave != "" || len(m.waves) == 0
	if !stale {
		lo, hi := 0.0, 255.0
		if m.autofit {
			lo, hi = 255, 0
			for _, wv := range m.waves {
				s, e := m.window(wv)
				for _, b := range wv.Samples[s:e] {
					lo, hi = math.Min(lo, float64(b)), math.Max(hi, float64(b))
				}
			}
			pad := math.Max(4, (hi-lo)*0.1)
			lo, hi = lo-pad, hi+pad
		}
		ymap := func(v float64) int {
			return int(math.Round((hi - v) / (hi - lo) * float64(dh-1)))
		}

		ref := m.waves[0]
		s0, e0 := m.window(ref)
		// trigger level marker at (code - 28) in record units, as on the LCD
		if code := m.st.Int(proto.KeyTrigCode, -1); code >= 0 {
			y := ymap(float64(code - 28))
			if y >= 0 && y < dh {
				for x := 0; x < dw; x += 2 {
					c.Set(layerMarker, x, y)
				}
			}
		}
		// hardware trigger point (index 512) in a time-ordered record
		if ref.TimeOrdered() && 512 >= s0 && 512 < e0 {
			x := (512 - s0) * (dw - 1) / (e0 - s0 - 1)
			for y := 0; y < dh; y += 3 {
				c.Set(layerMarker, x, y)
			}
		}
		for _, wv := range m.waves {
			layer := layerCH1
			if wv.Channel == 1 {
				layer = layerCH2
			}
			if m.stale(wv) {
				styles[layer] = styStale
			}
			s, e := m.window(wv)
			drawTrace(c, layer, wv.Samples[s:e], ymap)
		}
	}
	out := c.Render(styles)
	if stale {
		msg := m.noWave
		if msg == "" {
			msg = "waiting for the first capture..."
		}
		box := lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, styDim.Render(msg))
		return box
	}
	return out
}

// drawTrace draws samples across the canvas width as a min/max envelope per
// dot column, joined to the previous column so the trace stays continuous.
func drawTrace(c *Canvas, layer int, s []byte, ymap func(float64) int) {
	dw := c.DotsW()
	n := len(s)
	if n == 0 {
		return
	}
	prev := -1
	for x := 0; x < dw; x++ {
		i0 := x * n / dw
		i1 := (x + 1) * n / dw
		if i1 <= i0 {
			i1 = i0 + 1
		}
		if i1 > n {
			i1 = n
		}
		lo, hi := 255, 0
		for _, b := range s[i0:i1] {
			lo, hi = min(lo, int(b)), max(hi, int(b))
		}
		ylo, yhi := ymap(float64(hi)), ymap(float64(lo))
		if prev >= 0 {
			ylo, yhi = min(ylo, prev), max(yhi, prev)
		}
		c.VLine(layer, x, ylo, yhi)
		prev = ymap(float64(s[i1-1]))
	}
}

func (m *model) footerView() string {
	if len(m.waves) == 0 || m.noWave != "" {
		return styDim.Render("no measurements")
	}
	var lines []string
	for _, w := range m.waves {
		s := measure.Summarize(w)
		sty := styCH1
		if w.Channel == 1 {
			sty = styCH2
		}
		vpp := fmt.Sprintf("span %d counts", s.Span)
		if s.VppVolts != nil {
			v := *s.VppVolts
			if m.st.Int(proto.KeyCh(w.Channel, proto.KeyChProbe), 0) == 1 {
				v *= 10
			}
			mark := ""
			if w.VdivTier() == "provisional" {
				mark = "~"
			}
			vpp = "Vpp " + mark + params.FormatVolts(v)
		}
		freq := "f --"
		if s.FrequencyHz != nil {
			mark := ""
			if w.TimebaseTier() == "provisional" {
				mark = "~"
			}
			freq = "f " + mark + params.FormatHz(*s.FrequencyHz)
		} else if s.PeriodSmp != nil {
			freq = fmt.Sprintf("period %.1f samples (no rate)", *s.PeriodSmp)
		}
		extra := ""
		if s.Clipped {
			extra += styErr.Render("  CLIPPED")
		}
		if m.stale(w) {
			sty = styStale
			extra += styDim.Render("  (previous setting)")
		}
		lines = append(lines, sty.Render(fmt.Sprintf("%s  %s  %s  mean %.1f  min %d max %d", w.ChannelName(), vpp, freq, s.Mean, s.Min, s.Max))+extra)
	}
	return strings.Join(lines, "\n")
}

// hintView is the key reminder on the status line.
func hintView() string {
	pairs := [][2]string{{"?", "keys"}, {"␣", "run/stop"}, {"←→", "time/div"}, {"↑↓", "V/div"}, {"tab", "channel"}, {"S", "screenshot"}, {"q", "quit"}}
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = styKey.Render(p[0]) + " " + styDim.Render(p[1])
	}
	return strings.Join(parts, "   ")
}

func (m *model) statusView() string {
	age := ""
	if !m.waveAt.IsZero() && m.st.Int(proto.KeyRunning, 1) == 1 {
		if d := time.Since(m.waveAt); d > 2*time.Second {
			age = styKey.Render(fmt.Sprintf("no new capture for %.0f s", d.Seconds()))
		}
	}
	msg := ""
	switch {
	case m.linkErr != "":
		msg = styErr.Render("link: " + m.linkErr)
	case m.shooting:
		msg = styKey.Render("taking a screenshot of the device...")
	case m.status != "" && time.Since(m.statusAt) < 4*time.Second:
		if m.statusOK {
			msg = styOK.Render(m.status)
		} else {
			msg = styErr.Render(m.status)
		}
	}
	var parts []string
	for _, p := range []string{age, msg} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	parts = append(parts, hintView())
	return strings.Join(parts, "   ")
}

// ─── help ───────────────────────────────────────────────────────────

type helpGroup struct {
	title string
	keys  [][2]string
}

var helpGroups = []helpGroup{
	{"Acquisition", [][2]string{
		{"space", "run / stop"},
		{"← →", "time/div shorter / longer"},
		{"m", "switch the device to scope mode"},
	}},
	{"Channels", [][2]string{
		{"tab", "select CH1 / CH2"},
		{"↑ ↓", "V/div larger / smaller"},
		{"1  2", "CH1 / CH2 on or off"},
		{"c", "coupling DC / AC"},
		{"p", "probe x1 / x10"},
	}},
	{"Trigger", [][2]string{
		{"t", "mode auto / normal / single"},
		{"e", "edge rising / falling"},
		{"s", "source CH1 / CH2"},
		{"[  ]", "level -5 / +5"},
	}},
	{"View and tools", [][2]string{
		{"+  -", "show 10 / 20 / 28 divisions"},
		{"z", "vertical autofit"},
		{"f", "freeze (stop fetching captures)"},
		{"S", "save a device screenshot (PNG)"},
		{"?", "this help"},
		{"q", "quit"},
	}},
}

func renderHelpGroup(g helpGroup) string {
	head := lipgloss.NewStyle().Bold(true).Foreground(colCH1)
	key := lipgloss.NewStyle().Foreground(colMarker).Width(7)
	lines := []string{head.Render(g.title)}
	for _, k := range g.keys {
		lines = append(lines, key.Render(k[0])+k[1])
	}
	return strings.Join(lines, "\n")
}

func (m *model) helpView() string {
	g := make([]string, len(helpGroups))
	for i, hg := range helpGroups {
		g[i] = renderHelpGroup(hg)
	}
	left := lipgloss.JoinVertical(lipgloss.Left, g[0], "", g[1])
	right := lipgloss.JoinVertical(lipgloss.Left, g[2], "", g[3])
	body := lipgloss.JoinHorizontal(lipgloss.Top, left, "      ", right)
	if lipgloss.Width(body)+8 > m.width {
		body = lipgloss.JoinVertical(lipgloss.Left, g[0], "", g[1], "", g[2], "", g[3])
	}
	w := lipgloss.Width(body)
	note := lipgloss.NewStyle().Foreground(colDim).Width(w).Render(
		"Keys in the first three groups change the device; the screen shows the state it reads back. " +
			"Tap or hold: presses add up while the device catches up. " +
			"Volts and hertz appear only where the firmware has a measured gain or rate; ~ marks provisional values.")
	title := styTitle.Render("OpenScope live") + styDim.Render("  ·  keys")
	foot := styDim.Render("any key closes this help")
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colGrid).Padding(1, 3).
		Render(lipgloss.JoinVertical(lipgloss.Left, title, "", body, "", note, "", foot))
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, box)
}
