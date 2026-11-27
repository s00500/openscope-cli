package web

import (
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/s00500/openscope-cli/internal/broker"
	"github.com/s00500/openscope-cli/internal/params"
	"github.com/s00500/openscope-cli/internal/proto"
)

type opKind int

const (
	opSet    opKind = iota // SET_PARAM key = value
	opMode                 // SET_MODE arg
	opAction               // ACTION arg
	opPress                // BUTTON arg
	opShot                 // screenshot of the LCD, answered on done
	opCall                 // a device call from another openscope process
)

// op is one request for the worker.
type op struct {
	kind  opKind
	key   byte    // opSet
	value float64 // opSet: the target
	arg   byte    // opMode: mode, opAction: action, opPress: button
	scale int     // opShot
	done  chan shotResult
	call  *broker.Call // opCall
}

type shotResult struct {
	png  []byte
	note string
	err  error
}

// maxQueued bounds the requests waiting for the device, so a page that keeps
// sending while the device is stuck gets "busy" instead of a growing queue.
const maxQueued = 32

var errBusy = errors.New("busy: the device has not answered the last requests yet")

// session is what the server knows about the device and what it has been
// asked to do. Only the worker talks to the device; HTTP handlers queue ops
// here.
//
// Writes to one setting coalesce, as in the live view: a write still in the
// queue is retargeted instead of being joined by a second one, and a step
// starts from where the setting is heading (the last target asked for), not
// from the value last read. So a burst of clicks adds up, and a held key
// never queues more writes than the device can do.
type session struct {
	mu   sync.Mutex
	st   proto.State
	has  bool
	ops  []*op
	want map[byte]float64 // target of each key with a write queued or on the wire
	busy map[byte]int     // writes queued or on the wire, per key
}

func newSession() *session {
	return &session{want: map[byte]float64{}, busy: map[byte]int{}}
}

func (s *session) setState(st proto.State) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st, s.has = st, true
}

// set asks for key = v.
func (s *session) set(key byte, v float64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setLocked(key, v)
}

func (s *session) setLocked(key byte, v float64) error {
	for i := len(s.ops) - 1; i >= 0; i-- {
		o := s.ops[i]
		if o.kind != opSet {
			break // a write never moves across a mode switch, action or press
		}
		if o.key == key {
			o.value = v
			s.want[key] = v
			return nil
		}
	}
	if len(s.ops) >= maxQueued {
		return errBusy
	}
	s.ops = append(s.ops, &op{kind: opSet, key: key, value: v})
	s.want[key] = v
	s.busy[key]++
	return nil
}

// step moves p by delta from where it is heading: enums and switches cycle,
// numbers stop at the ends of their range. It returns the new target. A key
// the firmware does not report is never assumed: the step is refused.
func (s *session) step(p params.Param, delta int) (float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.want[p.Key]
	if !ok {
		if !s.has {
			return 0, errors.New("no state from the device yet")
		}
		v, reported := s.st.Get(p.Key)
		if !reported {
			return 0, fmt.Errorf("%s is not reported by this firmware", p.Name)
		}
		cur = v.Number()
	}
	var next float64
	switch p.Kind {
	case params.Enum, params.Bool:
		n := len(p.Enum)
		if p.Kind == params.Bool {
			n = 2
		}
		next = float64(((int(cur)+delta)%n + n) % n)
	case params.Int, params.Hex:
		next = cur + float64(delta)
		if p.Bounded() {
			next = math.Min(math.Max(next, p.Min), p.Max)
		}
		if next == cur {
			return cur, fmt.Errorf("%s is already at its limit", p.Name)
		}
	default:
		return 0, fmt.Errorf("%s takes a value, not a step", p.Name)
	}
	return next, s.setLocked(p.Key, next)
}

// push queues an op that is not a setting write.
func (s *session) push(o *op) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.ops) >= maxQueued {
		return errBusy
	}
	s.ops = append(s.ops, o)
	return nil
}

// next takes the oldest op off the queue.
func (s *session) next() *op {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.ops) == 0 {
		return nil
	}
	o := s.ops[0]
	s.ops[0] = nil
	s.ops = s.ops[1:]
	return o
}

// drain empties the queue and returns what was in it.
func (s *session) drain() []*op {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.ops
	s.ops = nil
	s.want = map[byte]float64{}
	s.busy = map[byte]int{}
	return out
}

// done records the end of an op that answered with st (or failed with err).
// For a write it reports whether the setting has arrived: no further write
// for it is queued. A failed write drops its target and the writes queued
// after it for the same key, since they were steps from a value the device
// never took.
func (s *session) done(o *op, st proto.State, err error) (settled bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil && st.Values != nil {
		s.st, s.has = st, true
	}
	if o.kind != opSet {
		return true
	}
	s.busy[o.key]--
	if err != nil {
		kept := s.ops[:0]
		for _, q := range s.ops {
			if q.kind == opSet && q.key == o.key {
				s.busy[o.key]--
				continue
			}
			kept = append(kept, q)
		}
		s.ops = kept
	}
	if s.busy[o.key] <= 0 {
		delete(s.busy, o.key)
		delete(s.want, o.key)
		return true
	}
	return false
}
