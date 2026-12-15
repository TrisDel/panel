package events

import (
	"testing"
	"time"
)

func TestLossyDropsOldestAndReportsGap(t *testing.T) {
	h := NewHub()
	must(t, h.Register(Channel{Name: "m.metrics", Perm: "m.read", Delivery: Lossy, Replay: 4}))

	sub, err := h.Subscribe([]string{"m.metrics"})
	must(t, err)

	// Overrun the queue without draining it.
	for i := 0; i < queueDepth+50; i++ {
		must(t, h.Publish("m.metrics", "sample", i))
	}

	select {
	case <-sub.Done():
		t.Fatal("a lossy subscriber must not be disconnected for falling behind")
	default:
	}
	gaps := sub.TakeGaps()
	if gaps["m.metrics"] == 0 {
		t.Fatal("expected a gap to be recorded")
	}
	if second := sub.TakeGaps(); second != nil {
		t.Error("TakeGaps should clear the counters")
	}
}

func TestLosslessDisconnectsSlowSubscriber(t *testing.T) {
	h := NewHub()
	must(t, h.Register(Channel{Name: "m.jobs", Perm: "m.read", Delivery: Lossless}))

	sub, err := h.Subscribe([]string{"m.jobs"})
	must(t, err)

	for i := 0; i < queueDepth+10; i++ {
		_ = h.Publish("m.jobs", "line", i)
	}

	select {
	case <-sub.Done():
		if sub.Reason() == "" {
			t.Error("a disconnected subscriber should be told why")
		}
	case <-time.After(time.Second):
		t.Fatal("a lossless subscriber that falls behind must be disconnected, not silently truncated")
	}
}

func TestReplayReturnsRetainedEvents(t *testing.T) {
	h := NewHub()
	must(t, h.Register(Channel{Name: "m.metrics", Perm: "m.read", Delivery: Lossy, Replay: 8}))

	for i := 0; i < 5; i++ {
		must(t, h.Publish("m.metrics", "sample", i))
	}
	sub, err := h.Subscribe([]string{"m.metrics"})
	must(t, err)

	got := sub.Replay(2)
	if len(got) != 3 {
		t.Fatalf("replay after id 2 returned %d events, want 3", len(got))
	}
	for i := 1; i < len(got); i++ {
		if got[i].ID <= got[i-1].ID {
			t.Fatal("replayed events must be in ascending id order")
		}
	}
}

func TestDuplicateChannelRejected(t *testing.T) {
	h := NewHub()
	must(t, h.Register(Channel{Name: "m.x", Perm: "m.read"}))
	if err := h.Register(Channel{Name: "m.x", Perm: "m.read"}); err == nil {
		t.Fatal("two modules must not be able to claim the same channel")
	}
}

func TestUnknownChannelRejected(t *testing.T) {
	h := NewHub()
	if _, err := h.Subscribe([]string{"nope"}); err == nil {
		t.Fatal("subscribing to an unregistered channel should fail")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
