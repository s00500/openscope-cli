package web

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/s00500/openscope-cli/internal/params"
	"github.com/s00500/openscope-cli/internal/proto"
)

const (
	reopenEvery = 2 * time.Second        // retry period while no device opens
	meterEvery  = 200 * time.Millisecond // the meter updates at ~4 Hz
	statusEvery = 5 * time.Second        // battery, uptime, USB health
)

// worker is the only goroutine that talks to the device.
type worker struct {
	s          *Server
	d          Instrument
	lastGen    uint32
	lastMask   byte
	lastFetch  time.Time
	lastMeter  time.Time
	meterCount uint32
	meterSeen  bool
	lastStatus time.Time
}

// Run owns the device until ctx ends. It opens it (retrying until one
// appears), runs queued requests first, and otherwise polls STATE, fetching a
// capture only when the capture generation moves and a meter reading only in
// meter mode. While no page is connected it leaves the device alone.
func (s *Server) Run(ctx context.Context) {
	w := &worker{s: s}
	defer func() {
		if w.d != nil {
			w.d.Close()
		}
	}()
	for ctx.Err() == nil {
		if w.d == nil {
			if !w.open() {
				sleepCtx(ctx, reopenEvery)
			}
			continue
		}
		if o := s.sess.next(); o != nil {
			w.run(o)
			continue
		}
		if s.hub.count() == 0 {
			s.wait(ctx, time.Minute)
			continue
		}
		w.poll(ctx)
		s.wait(ctx, s.opt.PollInterval)
	}
}

func (s *Server) wait(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-s.wake:
	case <-t.C:
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func (w *worker) open() bool {
	d, err := w.s.opt.Open()
	if err != nil {
		w.s.setLink(linkView{Error: explain(err)})
		// Nothing can run without a device: answer what was asked.
		for _, o := range w.s.sess.drain() {
			w.fail(o, err)
		}
		w.s.publishState()
		return false
	}
	*w = worker{s: w.s, d: d}
	w.s.setLink(linkView{OK: true, Port: d.Port()})
	w.status()
	return true
}

func (s *Server) setLink(l linkView) {
	s.port.Store(l.Port)
	key := fmt.Sprint(l.OK, l.Port, l.Error)
	if key != s.lastLink {
		s.lastLink = key
		if l.OK {
			s.opt.Logf("connected to %s", l.Port)
		} else {
			s.opt.Logf("link: %s", l.Error)
		}
	}
	s.hub.publish("link", l, true)
}

func (w *worker) linkErr(err error) {
	w.s.setLink(linkView{Port: w.d.Port(), Error: explain(err)})
}

func (w *worker) fail(o *op, err error) {
	switch o.kind {
	case opShot:
		o.done <- shotResult{err: err}
		return
	case opCall:
		o.call.Fail(err)
		return
	}
	w.s.result(false, "not sent: "+explain(err))
}

func (w *worker) poll(ctx context.Context) {
	st, err := w.d.State()
	if err != nil {
		w.linkErr(err)
		sleepCtx(ctx, 500*time.Millisecond)
		return
	}
	w.s.setLink(linkView{OK: true, Port: w.d.Port()})
	w.s.sess.setState(st)
	w.s.publishState()

	switch mode := st.Int(proto.KeyMode, -1); mode {
	case 0:
		w.scope(st)
	case 1:
		w.noWave("the device is in meter mode")
		w.meter()
	default:
		w.noWave(fmt.Sprintf("the device is in %s mode", proto.ModeName(mode)))
	}
	if time.Since(w.lastStatus) > statusEvery {
		w.status()
	}
}

// noWave says why there is no capture to draw. The next capture is fetched
// even if its generation has not moved, so the page never keeps a reason
// that no longer holds.
func (w *worker) noWave(reason string) {
	w.lastGen = 0
	w.s.noWave(reason)
}

func (w *worker) scope(st proto.State) {
	mask := byte(0)
	if st.Int(proto.KeyCh(0, proto.KeyChEnabled), 1) != 0 {
		mask |= proto.WaveMaskCH1
	}
	if st.Int(proto.KeyCh(1, proto.KeyChEnabled), 1) != 0 {
		mask |= proto.WaveMaskCH2
	}
	gen, hasGen := st.Get(proto.KeyFrameGen)
	fresh := mask != w.lastMask ||
		(!hasGen && time.Since(w.lastFetch) > 150*time.Millisecond) || // older firmware: plain poll
		(hasGen && gen.Int != 0 && uint32(gen.Int) != w.lastGen)
	// STOP holds the trace, as the LCD does. The device's acquisition keeps
	// committing records while it is stopped (only the LCD stops redrawing),
	// so a moving capture.gen is not a reason to fetch then: only having no
	// capture yet, or a channel switched on, is.
	if st.Int(proto.KeyRunning, 1) == 0 && w.lastGen != 0 && mask == w.lastMask {
		fresh = false
	}
	switch {
	case mask == 0:
		w.noWave("both channels are off: turn CH1 or CH2 on")
	case hasGen && gen.Int == 0:
		w.noWave("no capture yet (the device never sends its demo trace)")
	case fresh:
		w.lastFetch = time.Now()
		waves, err := w.d.Waveform(mask)
		var nak *proto.NakError
		switch {
		case err == nil:
			w.lastGen, w.lastMask = waves[0].FrameID, mask
			w.s.hub.forget("nowave")
			w.s.hub.publish("capture", newCapture(waves, st), true)
		case errors.As(err, &nak):
			w.noWave(nak.Error())
		default:
			w.linkErr(err)
		}
	}
}

func (w *worker) meter() {
	if time.Since(w.lastMeter) < meterEvery {
		return
	}
	w.lastMeter = time.Now()
	r, err := w.d.Meter()
	var nak *proto.NakError
	switch {
	case errors.As(err, &nak) && nak.Code == proto.ErrNotReady:
		return
	case err != nil:
		w.linkErr(err)
		return
	}
	if !w.meterSeen || r.UpdateCount != w.meterCount {
		w.meterSeen, w.meterCount = true, r.UpdateCount
		w.s.hub.publish("meter", newMeter(r), true)
	}
}

func (w *worker) status() {
	w.lastStatus = time.Now()
	if st, err := w.d.ReadStatus(); err == nil {
		w.s.hub.publish("status", newStatus(st), true)
	}
}

func (w *worker) mode() int {
	w.s.sess.mu.Lock()
	defer w.s.sess.mu.Unlock()
	return w.s.sess.st.Int(proto.KeyMode, -1)
}

func (w *worker) run(o *op) {
	switch o.kind {
	case opSet:
		p, _ := params.ByKey(o.key)
		st, err := w.d.SetParam(o.key, o.value)
		settled := w.s.sess.done(o, st, err)
		w.s.publishState()
		switch {
		case err != nil:
			w.s.result(false, writeError(p, w.mode(), err))
		case settled:
			w.s.result(true, describe(st, p, o.value))
		}
	case opMode:
		st, err := w.d.SetMode(o.arg)
		w.s.sess.done(o, st, err)
		w.s.publishState()
		w.lastGen = 0
		if err != nil {
			w.s.result(false, "mode: "+err.Error())
			return
		}
		w.s.result(true, "device in "+proto.ModeName(st.Int(proto.KeyMode, -1))+" mode")
	case opAction:
		err := w.d.Action(o.arg, 0)
		switch {
		case err != nil:
			w.s.result(false, "action: "+err.Error())
		case o.arg == proto.ActSettingsSave:
			w.s.result(true, "settings saved to flash")
		default:
			w.s.result(true, "meter min/max/avg cleared")
		}
	case opPress:
		if err := w.d.Press(o.arg); err != nil {
			w.s.result(false, "key press: "+err.Error())
		}
	case opCall:
		o.call.Run(w.d)
	case opShot:
		png, note, err := w.d.ScreenPNG(o.scale)
		o.done <- shotResult{png, note, err}
		switch {
		case err != nil:
			w.s.result(false, "screenshot: "+err.Error())
		case note != "":
			w.s.result(true, "screenshot taken ("+note+")")
		default:
			w.s.result(true, "screenshot taken")
		}
	}
}
