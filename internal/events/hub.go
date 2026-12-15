// Package events is the panel's in-process publish/subscribe bus. Modules push
// events into it; the SSE endpoint fans them out to browsers over a single
// multiplexed connection per session.
package events

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

var (
	ErrUnknownChannel = errors.New("events: unknown channel")
	ErrDuplicate      = errors.New("events: channel already registered")
)

// Delivery describes what to do when a subscriber cannot keep up.
type Delivery int

const (
	// Lossy drops the oldest queued events and tells the subscriber a gap
	// occurred. Correct for sampled data such as metrics: a chart would rather
	// show a discontinuity than stall.
	Lossy Delivery = iota
	// Lossless disconnects a subscriber that falls behind, so it must
	// reconnect and replay. Correct for job output and state transitions,
	// where a silently missing event is a correctness bug.
	Lossless
)

// Channel declares a stream and the permission required to read it.
type Channel struct {
	Name string
	// Perm is the rbac permission a subscriber must hold.
	Perm string
	// Desc is shown in the UI channel inventory.
	Desc string
	// Delivery selects the backpressure policy.
	Delivery Delivery
	// Replay is how many recent events are retained for Last-Event-ID resume.
	Replay int
}

// Event is one published item.
type Event struct {
	ID      uint64          `json:"id"`
	Channel string          `json:"channel"`
	Type    string          `json:"type"`
	TS      time.Time       `json:"ts"`
	Data    json.RawMessage `json:"data"`
}

type channelState struct {
	def  Channel
	mu   sync.RWMutex
	ring []*Event
	next int
}

func (cs *channelState) push(e *Event) {
	if cs.def.Replay <= 0 {
		return
	}
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if len(cs.ring) < cs.def.Replay {
		cs.ring = append(cs.ring, e)
		return
	}
	cs.ring[cs.next] = e
	cs.next = (cs.next + 1) % len(cs.ring)
}

// since returns retained events with ID greater than after, oldest first.
func (cs *channelState) since(after uint64) []*Event {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	out := make([]*Event, 0, len(cs.ring))
	for _, e := range cs.ring {
		if e != nil && e.ID > after {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Hub owns the channel registry and the set of live subscribers.
type Hub struct {
	mu       sync.RWMutex
	channels map[string]*channelState
	subs     map[*Sub]struct{}
	seq      atomic.Uint64
}

func NewHub() *Hub {
	return &Hub{
		channels: map[string]*channelState{},
		subs:     map[*Sub]struct{}{},
	}
}

// Register declares a channel. Modules call this at load time; registering the
// same name twice is an error so two modules cannot collide.
func (h *Hub) Register(c Channel) error {
	if c.Name == "" || c.Perm == "" {
		return fmt.Errorf("events: channel needs a name and a permission")
	}
	if c.Replay < 0 {
		c.Replay = 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, dup := h.channels[c.Name]; dup {
		return fmt.Errorf("%w: %s", ErrDuplicate, c.Name)
	}
	h.channels[c.Name] = &channelState{def: c}
	return nil
}

// Unregister removes a channel and detaches its subscribers. Used when a module
// is disabled at runtime.
func (h *Hub) Unregister(name string) {
	h.mu.Lock()
	delete(h.channels, name)
	victims := make([]*Sub, 0)
	for s := range h.subs {
		if s.channels[name] {
			victims = append(victims, s)
		}
	}
	h.mu.Unlock()
	for _, s := range victims {
		s.closeWith("channel " + name + " went away")
	}
}

// Channels lists the registry, sorted, for the module inventory endpoint.
func (h *Hub) Channels() []Channel {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]Channel, 0, len(h.channels))
	for _, cs := range h.channels {
		out = append(out, cs.def)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Lookup returns a channel definition.
func (h *Hub) Lookup(name string) (Channel, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	cs, ok := h.channels[name]
	if !ok {
		return Channel{}, false
	}
	return cs.def, true
}

// Publish delivers data to every subscriber of channel.
func (h *Hub) Publish(channel, typ string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	h.mu.RLock()
	cs, ok := h.channels[channel]
	if !ok {
		h.mu.RUnlock()
		return fmt.Errorf("%w: %s", ErrUnknownChannel, channel)
	}
	targets := make([]*Sub, 0, len(h.subs))
	for s := range h.subs {
		if s.channels[channel] {
			targets = append(targets, s)
		}
	}
	h.mu.RUnlock()

	e := &Event{
		ID:      h.seq.Add(1),
		Channel: channel,
		Type:    typ,
		TS:      time.Now(),
		Data:    raw,
	}
	cs.push(e)

	for _, s := range targets {
		s.deliver(e, cs.def.Delivery)
	}
	return nil
}

/* Listeners reports how many subscribers want a given channel.
 *
 * A publisher that produces on a ticker does its work whether or not
 * anybody is watching, which for a channel backed by `ip neigh show` and
 * `nft list counters` would be worse than the polling it replaces: a
 * router with no browser open would run three processes a second for
 * nobody.
 *
 * So a publisher asks first. That is the whole reason pushing is cheaper
 * than polling here rather than merely faster -- the work stops when the
 * last tab closes, which a poll loop cannot know.
 */
func (h *Hub) Listeners(channel string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	n := 0
	for s := range h.subs {
		if s.channels[channel] {
			n++
		}
	}
	return n
}

// SubCount reports live subscribers, for the health endpoint.
func (h *Hub) SubCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.subs)
}
