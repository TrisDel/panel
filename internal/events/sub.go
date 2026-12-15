package events

import (
	"sync"
)

// queueDepth is how many events may be buffered per subscriber before the
// delivery policy kicks in. One SSE connection carries every channel a session
// watches, so this is a whole-session budget.
const queueDepth = 256

// Sub is one subscriber, normally one browser tab's SSE connection.
type Sub struct {
	hub      *Hub
	channels map[string]bool
	out      chan *Event

	closeOnce sync.Once
	done      chan struct{}
	/* outMu is held to send on out and to close it (1.102.0): Publish
	 * delivers outside the hub's lock, and a Close between its looking
	 * and its sending closed the channel it was about to send on -- a
	 * panic in whoever published, found by the race detector. */
	outMu    sync.Mutex
	closed   bool
	reasonMu sync.Mutex
	reason   string

	gapMu sync.Mutex
	gaps  map[string]uint64 // channel -> events dropped since last report
}

// Subscribe attaches to the named channels. Permission checks happen in the
// HTTP layer, which knows the caller; the hub only enforces existence.
func (h *Hub) Subscribe(channels []string) (*Sub, error) {
	set := map[string]bool{}
	h.mu.RLock()
	for _, c := range channels {
		if _, ok := h.channels[c]; !ok {
			h.mu.RUnlock()
			return nil, ErrUnknownChannel
		}
		set[c] = true
	}
	h.mu.RUnlock()

	s := &Sub{
		hub:      h,
		channels: set,
		out:      make(chan *Event, queueDepth),
		done:     make(chan struct{}),
		gaps:     map[string]uint64{},
	}
	h.mu.Lock()
	h.subs[s] = struct{}{}
	h.mu.Unlock()
	return s, nil
}

// Events is the stream the SSE writer ranges over.
func (s *Sub) Events() <-chan *Event { return s.out }

// Done closes when the subscriber has been detached.
func (s *Sub) Done() <-chan struct{} { return s.done }

// Reason explains why the hub detached the subscriber, if it did.
func (s *Sub) Reason() string {
	s.reasonMu.Lock()
	defer s.reasonMu.Unlock()
	return s.reason
}

// Close detaches the subscriber. Safe to call more than once.
func (s *Sub) Close() { s.closeWith("") }

func (s *Sub) closeWith(reason string) {
	s.closeOnce.Do(func() {
		s.reasonMu.Lock()
		s.reason = reason
		s.reasonMu.Unlock()

		s.hub.mu.Lock()
		delete(s.hub.subs, s)
		s.hub.mu.Unlock()

		close(s.done)
		s.outMu.Lock()
		s.closed = true
		close(s.out)
		s.outMu.Unlock()
	})
}

// deliver applies the channel's backpressure policy.
func (s *Sub) deliver(e *Event, policy Delivery) {
	s.outMu.Lock()
	if s.closed {
		s.outMu.Unlock()
		return
	}
	select {
	case s.out <- e:
		s.outMu.Unlock()
		return
	default:
	}

	// The queue is full.
	if policy == Lossless {
		s.outMu.Unlock()
		s.closeWith("subscriber fell behind on a lossless channel")
		return
	}
	defer s.outMu.Unlock()

	// Lossy: discard the oldest event to make room, and remember that we did.
	select {
	case dropped := <-s.out:
		s.noteGap(dropped.Channel)
	default:
	}
	select {
	case s.out <- e:
	default:
		s.noteGap(e.Channel)
	}
}

func (s *Sub) noteGap(channel string) {
	s.gapMu.Lock()
	s.gaps[channel]++
	s.gapMu.Unlock()
}

// TakeGaps returns and clears the pending gap counters, so the SSE writer can
// emit a "gap" event and let the chart draw a discontinuity.
func (s *Sub) TakeGaps() map[string]uint64 {
	s.gapMu.Lock()
	defer s.gapMu.Unlock()
	if len(s.gaps) == 0 {
		return nil
	}
	out := s.gaps
	s.gaps = map[string]uint64{}
	return out
}

// Replay returns retained events newer than after across the subscribed
// channels, for Last-Event-ID resume.
func (s *Sub) Replay(after uint64) []*Event {
	if after == 0 {
		return nil
	}
	var out []*Event
	s.hub.mu.RLock()
	for name := range s.channels {
		if cs, ok := s.hub.channels[name]; ok {
			out = append(out, cs.since(after)...)
		}
	}
	s.hub.mu.RUnlock()
	return out
}
