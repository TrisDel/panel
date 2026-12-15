package api

import (
	"testing"
	"time"

	"panel/internal/store"
)

func sampleAt(t time.Time, in, out int64) store.TrafficSample {
	return store.TrafficSample{At: t, BytesIn: in, BytesOut: out}
}

func TestRatesFromHistoryBasic(t *testing.T) {
	base := time.Unix(1_000_000, 0)
	samples := []store.TrafficSample{
		sampleAt(base, 1000, 200),
		sampleAt(base.Add(10*time.Second), 2000, 400),
	}
	got := ratesFromHistory(samples)
	if len(got) != 1 {
		t.Fatalf("expected 1 rate point, got %d", len(got))
	}
	if got[0].In != 100 || got[0].Out != 20 {
		t.Fatalf("expected 100 in / 20 out (1000/10s, 200/10s), got %+v", got[0])
	}
}

func TestRatesFromHistorySkipsCounterReset(t *testing.T) {
	base := time.Unix(1_000_000, 0)
	samples := []store.TrafficSample{
		sampleAt(base, 5000, 5000),
		// The interface reset between these two readings -- bytes_in went
		// backwards, which real traffic cannot do.
		sampleAt(base.Add(10*time.Second), 100, 100),
		sampleAt(base.Add(20*time.Second), 300, 300),
	}
	got := ratesFromHistory(samples)
	if len(got) != 1 {
		t.Fatalf("expected the reset pair to be skipped and only the recovery pair kept, got %d points: %+v", len(got), got)
	}
	if got[0].In != 20 {
		t.Fatalf("expected 20 (200 bytes over 10s), got %+v", got[0])
	}
}

func TestRatesFromHistorySkipsNonPositiveInterval(t *testing.T) {
	base := time.Unix(1_000_000, 0)
	samples := []store.TrafficSample{
		sampleAt(base, 1000, 1000),
		// Same timestamp twice -- dt is zero, which would be a division by
		// zero if not guarded against explicitly.
		sampleAt(base, 2000, 2000),
	}
	got := ratesFromHistory(samples)
	if len(got) != 0 {
		t.Fatalf("expected a zero-duration interval to be skipped, got %+v", got)
	}
}

func TestRatesFromHistoryEmptyAndSingle(t *testing.T) {
	if got := ratesFromHistory(nil); len(got) != 0 {
		t.Fatalf("expected no rate points from no samples, got %+v", got)
	}
	if got := ratesFromHistory([]store.TrafficSample{sampleAt(time.Now(), 1, 1)}); len(got) != 0 {
		t.Fatalf("expected no rate points from a single sample -- a rate needs two, got %+v", got)
	}
}
