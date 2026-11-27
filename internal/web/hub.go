package web

import (
	"bytes"
	"encoding/json"
	"sort"
	"sync"
)

// subBuffer is how many events a browser may fall behind by before it is
// dropped. A dropped EventSource reconnects by itself and is sent the kept
// events again, so falling behind costs a moment, never a wrong picture.
const subBuffer = 64

// hub fans Server-Sent Events out to every connected page.
type hub struct {
	mu   sync.Mutex
	subs map[chan []byte]struct{}
	kept map[string]keptEvent
	seq  uint64
}

type keptEvent struct {
	seq uint64
	msg []byte
}

func newHub() *hub {
	return &hub{subs: map[chan []byte]struct{}{}, kept: map[string]keptEvent{}}
}

// publish sends an event to every page. A kept event is also replayed to
// pages that connect later (the latest of each name, in publishing order),
// and is not sent again while it is unchanged.
func (h *hub) publish(name string, v any, keep bool) {
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	msg := make([]byte, 0, len(name)+len(data)+16)
	msg = append(msg, "event: "+name+"\ndata: "...)
	msg = append(msg, data...)
	msg = append(msg, "\n\n"...)

	h.mu.Lock()
	defer h.mu.Unlock()
	if keep {
		if k, ok := h.kept[name]; ok && bytes.Equal(k.msg, msg) {
			return
		}
		h.seq++
		h.kept[name] = keptEvent{h.seq, msg}
	}
	for ch := range h.subs {
		select {
		case ch <- msg:
		default:
			delete(h.subs, ch)
			close(ch)
		}
	}
}

// forget stops replaying an event.
func (h *hub) forget(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.kept, name)
}

// join subscribes a page and returns the kept events to send it first.
func (h *hub) join() (chan []byte, [][]byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch := make(chan []byte, subBuffer)
	h.subs[ch] = struct{}{}
	ks := make([]keptEvent, 0, len(h.kept))
	for _, k := range h.kept {
		ks = append(ks, k)
	}
	sort.Slice(ks, func(i, j int) bool { return ks[i].seq < ks[j].seq })
	replay := make([][]byte, len(ks))
	for i, k := range ks {
		replay[i] = k.msg
	}
	return ch, replay
}

// leave unsubscribes a page (a no-op if it was already dropped).
func (h *hub) leave(ch chan []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.subs[ch]; ok {
		delete(h.subs, ch)
		close(ch)
	}
}

// count is the number of connected pages.
func (h *hub) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}
