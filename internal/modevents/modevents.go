/* Package modevents is how a module tells the web tier that something
 * happened, as it happens (1.100.0; design/appliances.md, decision 40 B):
 * which of its cards changed, what the core should look at again, and the
 * moments for Home's Activity card.
 *
 * One stream, GET /events on the module's socket, one JSON object a line.
 * The web tier keeps it open all the time -- the Activity card is kept for
 * seven days whether or not anybody has Home open -- and the module sends
 * nothing but a heartbeat while nothing happens.
 *
 * A moment is numbered, and the module keeps its newest few: a web tier
 * that reconnects (it restarted, or the module did) asks for what came
 * after the last it saw, and the epoch -- when this module started -- says
 * whether that numbering is still the one it knew.
 */
package modevents

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Moment is a line for the Activity card.
type Moment struct {
	At     int64  `json:"at"` // Unix milliseconds
	Kind   string `json:"kind"`
	Level  string `json:"level"` // "good", "warn", "bad"
	Text   string `json:"text"`
	Detail string `json:"detail,omitempty"`
}

// Event is one line of the stream.
type Event struct {
	// Hello is the first line: this module's epoch.
	Epoch string `json:"epoch,omitempty"`
	// Cards: this module's cards that changed (their ids).
	Cards []string `json:"cards,omitempty"`
	// Topics: something the core joins changed ("neighbours", "leases").
	Topics []string `json:"topics,omitempty"`
	// Moment, numbered Seq.
	Moment *Moment `json:"moment,omitempty"`
	Seq    int64   `json:"seq,omitempty"`
	// Resync: events were dropped for a slow reader; everything may have
	// changed.
	Resync bool `json:"resync,omitempty"`
}

const (
	keep      = 64
	queue     = 256
	heartbeat = 15 * time.Second
)

// Hub is a module's side.
type Hub struct {
	mu      sync.Mutex
	epoch   string
	seq     int64
	moments []Event
	subs    map[*sub]bool
	wants   map[string]int
	onWant  map[string]func(active bool)
}

type sub struct {
	ch    chan Event
	lost  bool
	wants []string
}

// NewHub starts a hub whose epoch is now.
func NewHub() *Hub {
	return &Hub{epoch: strconv.FormatInt(time.Now().UnixNano(), 36), subs: map[*sub]bool{},
		wants: map[string]int{}, onWant: map[string]func(bool){}}
}

/* OnWant is told when the first stream asks for something extra (a noisy
 * source, such as every connection the kernel tracks) and when the last
 * one that asked goes: it is only listened to while somebody wants it. */
func (h *Hub) OnWant(name string, fn func(active bool)) {
	h.mu.Lock()
	h.onWant[name] = fn
	h.mu.Unlock()
}

// Publish sends an event to every stream; a moment is numbered and kept.
func (h *Hub) Publish(ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if ev.Moment != nil {
		if ev.Moment.At == 0 {
			ev.Moment.At = time.Now().UnixMilli()
		}
		h.seq++
		ev.Seq = h.seq
		h.moments = append(h.moments, ev)
		if len(h.moments) > keep {
			h.moments = append([]Event(nil), h.moments[len(h.moments)-keep:]...)
		}
	}
	for s := range h.subs {
		select {
		case s.ch <- ev:
		default:
			s.lost = true
		}
	}
}

// Epoch is this hub's.
func (h *Hub) Epoch() string { return h.epoch }

/* ServeHTTP is GET /events?since=<epoch>:<seq>&want=a,b. The caller checks
 * the permission first. It returns when the client goes or stop closes. */
func (h *Hub) Serve(w http.ResponseWriter, r *http.Request, stop <-chan struct{}) {
	var sinceEpoch string
	var sinceSeq int64
	if v := r.URL.Query().Get("since"); v != "" {
		if i := strings.LastIndexByte(v, ':'); i > 0 {
			sinceEpoch = v[:i]
			sinceSeq, _ = strconv.ParseInt(v[i+1:], 10, 64)
		}
	}
	var wants []string
	for _, n := range strings.Split(r.URL.Query().Get("want"), ",") {
		if n = strings.TrimSpace(n); n != "" && len(n) <= 32 {
			wants = append(wants, n)
		}
	}
	s := &sub{ch: make(chan Event, queue), wants: wants}

	h.mu.Lock()
	var replay []Event
	for _, m := range h.moments {
		if sinceEpoch != h.epoch || m.Seq > sinceSeq {
			replay = append(replay, m)
		}
	}
	h.subs[s] = true
	var started []func(bool)
	for _, n := range wants {
		h.wants[n]++
		if h.wants[n] == 1 && h.onWant[n] != nil {
			started = append(started, h.onWant[n])
		}
	}
	epoch := h.epoch
	h.mu.Unlock()
	for _, fn := range started {
		fn(true)
	}
	defer func() {
		h.mu.Lock()
		delete(h.subs, s)
		var ended []func(bool)
		for _, n := range wants {
			h.wants[n]--
			if h.wants[n] == 0 && h.onWant[n] != nil {
				ended = append(ended, h.onWant[n])
			}
		}
		h.mu.Unlock()
		for _, fn := range ended {
			fn(false)
		}
	}()

	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	send := func(ev Event) bool {
		// The server's write timeout is for requests; this is a stream.
		rc.SetWriteDeadline(time.Now().Add(heartbeat + 5*time.Second))
		if err := enc.Encode(ev); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !send(Event{Epoch: epoch}) {
		return
	}
	for _, m := range replay {
		if !send(m) {
			return
		}
	}
	t := time.NewTicker(heartbeat)
	defer t.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-stop:
			return
		case <-t.C:
			if !send(Event{}) {
				return
			}
		case ev := <-s.ch:
			h.mu.Lock()
			lost := s.lost
			s.lost = false
			h.mu.Unlock()
			if lost && !send(Event{Resync: true}) {
				return
			}
			if !send(ev) {
				return
			}
		}
	}
}
