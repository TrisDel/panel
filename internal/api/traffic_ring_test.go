package api

import (
	"testing"
	"time"
)

func TestTheRingNeedsTwoReadingsForARate(t *testing.T) {
	/* The counters are cumulative, so a rate needs two points. Inventing
	 * one from a single reading would put a spike at the left edge of
	 * every freshly opened chart -- which is the thing this exists to
	 * stop looking wrong.
	 */
	r := newTrafficRing()
	now := time.Now()

	r.mu.Lock()
	r.last["eth0"] = [2]uint64{0, 0}
	r.lastAt = time.Time{} // never sampled
	r.mu.Unlock()

	r.sampleWith(map[string][2]uint64{"eth0": {1000, 500}}, now)
	if got := r.Recent("eth0"); len(got) != 0 {
		t.Fatalf("a first reading produced %d samples", len(got))
	}

	r.sampleWith(map[string][2]uint64{"eth0": {3000, 1500}}, now.Add(time.Second))
	got := r.Recent("eth0")
	if len(got) != 1 {
		t.Fatalf("the second reading produced %d samples", len(got))
	}
	if got[0].In != 2000 || got[0].Out != 1000 {
		t.Fatalf("rate is %v/%v, want 2000/1000 bytes per second", got[0].In, got[0].Out)
	}
}

func TestACounterGoingBackwardsIsDropped(t *testing.T) {
	/* An interface brought down and up starts its counters again. The
	 * difference is negative, and neither a negative rate nor the huge
	 * positive one an unsigned subtraction would produce is true.
	 */
	r := newTrafficRing()
	now := time.Now()
	r.sampleWith(map[string][2]uint64{"eth0": {5000, 5000}}, now)
	r.sampleWith(map[string][2]uint64{"eth0": {9000, 9000}}, now.Add(time.Second))
	r.sampleWith(map[string][2]uint64{"eth0": {10, 10}}, now.Add(2*time.Second))

	for _, s := range r.Recent("eth0") {
		if s.In < 0 || s.Out < 0 || s.In > 1e12 || s.Out > 1e12 {
			t.Fatalf("a reset produced %v/%v", s.In, s.Out)
		}
	}
	if n := len(r.Recent("eth0")); n != 1 {
		t.Fatalf("expected the reset sample to be dropped, got %d samples", n)
	}
}

func TestTheRingForgetsOldSamples(t *testing.T) {
	// It is a window, not a log: two minutes at one second is 120
	// samples per interface and must not grow.
	r := newTrafficRing()
	start := time.Now().Add(-10 * time.Minute)
	var bytes uint64
	for i := 0; i < 600; i++ {
		bytes += 1000
		r.sampleWith(map[string][2]uint64{"eth0": {bytes, bytes}}, start.Add(time.Duration(i)*time.Second))
	}
	got := r.Recent("eth0")
	if len(got) > int(trafficRingWindow/trafficRingEvery)+2 {
		t.Fatalf("the ring holds %d samples, which is more than its window", len(got))
	}
	if len(got) == 0 {
		t.Fatal("the ring is empty after ten minutes of samples")
	}
}

func TestProcNetDevParsesThisMachine(t *testing.T) {
	/* Read for real rather than from a fixture: the format is the
	 * kernel's and a fixture would only prove the parser agrees with my
	 * transcription of it.
	 */
	got, err := readProcNetDev()
	if err != nil {
		t.Skipf("no /proc/net/dev here: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("no interfaces parsed from /proc/net/dev")
	}
	if _, ok := got["lo"]; !ok {
		t.Errorf("loopback is missing; parsed %d interfaces", len(got))
	}
}

/* An interface that has gone is forgotten (1.189.0) -- a container's veth
 * kept its samples for as long as the panel ran -- and the window moves
 * down within the same array rather than into a new one each second. */
func TestTheRingForgetsInterfacesThatHaveGone(t *testing.T) {
	r := newTrafficRing()
	t0 := time.Unix(1791480000, 0)
	for i := 0; i < 200; i++ {
		c := map[string][2]uint64{"eth0": {uint64(i) * 1000, uint64(i) * 10}}
		if i < 5 {
			c["veth1a2b"] = [2]uint64{uint64(i) * 50, 0}
		}
		r.sampleWith(c, t0.Add(time.Duration(i)*time.Second))
		if i == 4 && len(r.Recent("veth1a2b")) == 0 {
			t.Fatal("the veth was never sampled")
		}
	}
	if got := r.Recent("veth1a2b"); len(got) != 0 {
		t.Errorf("a gone interface still has %d samples", len(got))
	}
	if _, ok := r.last["veth1a2b"]; ok {
		t.Error("a gone interface's counters are still kept")
	}
	got := r.Recent("eth0")
	if len(got) == 0 || len(got) > int(trafficRingWindow/time.Second)+1 || got[len(got)-1].In != 1000 {
		t.Errorf("eth0: %d samples, last %+v", len(got), got[len(got)-1])
	}
	before := &r.samples["eth0"][0]
	r.sampleWith(map[string][2]uint64{"eth0": {200 * 1000, 200 * 10}}, t0.Add(200*time.Second))
	if &r.samples["eth0"][0] != before {
		t.Error("the window was copied into a new array, not moved down in its own")
	}
}
