package events

import (
	"sync"
	"testing"
)

/* Closing a subscriber while events are being published to it: no send on
 * a closed channel (go test -race, and a panic without it). */
func TestClosingWhilePublishingIsSafe(t *testing.T) {
	h := NewHub()
	if err := h.Register(Channel{Name: "t.x", Perm: "t.read", Delivery: Lossy}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		s, err := h.Subscribe([]string{"t.x"})
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				h.Publish("t.x", "e", j)
			}
		}()
		go func() { defer wg.Done(); s.Close() }()
		wg.Wait()
	}
}
