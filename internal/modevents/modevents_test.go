package modevents

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func open(t *testing.T, url string) (*bufio.Scanner, func()) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	return bufio.NewScanner(resp.Body), func() { resp.Body.Close() }
}

func next(t *testing.T, sc *bufio.Scanner) Event {
	t.Helper()
	done := make(chan Event, 1)
	go func() {
		var ev Event
		if sc.Scan() {
			json.Unmarshal(sc.Bytes(), &ev)
		}
		done <- ev
	}()
	select {
	case ev := <-done:
		return ev
	case <-time.After(2 * time.Second):
		t.Fatal("nothing arrived")
	}
	return Event{}
}

func TestAStreamHearsWhatHappensAndCatchesUpOnReturn(t *testing.T) {
	h := NewHub()
	stop := make(chan struct{})
	defer close(stop)
	var wanted int32
	h.OnWant("conntrack", func(on bool) {
		if on {
			atomic.AddInt32(&wanted, 1)
		} else {
			atomic.AddInt32(&wanted, -1)
		}
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.Serve(w, r, stop) }))
	defer srv.Close()

	h.Publish(Event{Moment: &Moment{Kind: "link", Text: "before anyone listened"}})
	sc, closeIt := open(t, srv.URL+"/events?want=conntrack")
	if ev := next(t, sc); ev.Epoch != h.Epoch() {
		t.Fatalf("hello: %+v", ev)
	}
	// A new listener is given the moments it has not seen.
	if ev := next(t, sc); ev.Moment == nil || ev.Seq != 1 {
		t.Fatalf("replay: %+v", ev)
	}
	if atomic.LoadInt32(&wanted) != 1 {
		t.Error("asking for conntrack did not start it")
	}
	h.Publish(Event{Cards: []string{"internet"}})
	if ev := next(t, sc); len(ev.Cards) != 1 || ev.Cards[0] != "internet" {
		t.Errorf("%+v", ev)
	}
	h.Publish(Event{Moment: &Moment{Kind: "link", Level: "bad", Text: "cable out"}})
	if ev := next(t, sc); ev.Seq != 2 || ev.Moment.At == 0 {
		t.Errorf("%+v", ev)
	}
	closeIt()
	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(&wanted) != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if atomic.LoadInt32(&wanted) != 0 {
		t.Error("conntrack is still listened to with nobody asking")
	}

	// Back, having seen up to 1: only 2 and what came after.
	h.Publish(Event{Moment: &Moment{Kind: "route", Text: "way out back"}})
	sc, closeIt = open(t, srv.URL+"/events?since="+h.Epoch()+":1")
	defer closeIt()
	next(t, sc)
	if ev := next(t, sc); ev.Seq != 2 {
		t.Errorf("caught up from %d", ev.Seq)
	}
	if ev := next(t, sc); ev.Seq != 3 {
		t.Errorf("caught up from %d", ev.Seq)
	}
	// Another epoch: everything kept.
	sc2, close2 := open(t, srv.URL+"/events?since=older:5")
	defer close2()
	next(t, sc2)
	if ev := next(t, sc2); ev.Seq != 1 {
		t.Errorf("another epoch starts at %d", ev.Seq)
	}
}

// A reader that falls behind is told everything may have changed.
func TestASlowReaderIsToldToResync(t *testing.T) {
	h := NewHub()
	s := &sub{ch: make(chan Event, 1)}
	h.subs[s] = true
	h.Publish(Event{Cards: []string{"a"}})
	h.Publish(Event{Cards: []string{"b"}})
	if !s.lost {
		t.Error("a dropped event went unnoticed")
	}
}
