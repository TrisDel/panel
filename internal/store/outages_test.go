package store

import (
	"context"
	"testing"
	"time"
)

// Kept once however often offered, newest first, and forgotten after a year (1.190.0).
func TestOutagesAreKeptOnceAndForAYear(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()
	now := time.Unix(1791480000, 0).UTC()
	a := Outage{Start: now.Add(-2 * time.Hour), End: now.Add(-2*time.Hour + 4*time.Minute), Rounds: 24, GatewayAsked: 24, GatewayUp: 24}
	b := Outage{Start: now.Add(-400 * 24 * time.Hour), End: now.Add(-400*24*time.Hour + time.Minute), Rounds: 6, Cut: true}
	for _, o := range []Outage{a, a, b} {
		if _, err := st.AddOutage(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	if added, _ := st.AddOutage(ctx, a); added {
		t.Error("the same outage was kept twice")
	}
	got, err := st.ListOutages(ctx, time.Time{})
	if err != nil || len(got) != 2 || !got[0].Start.Equal(a.Start) || got[0].GatewayUp != 24 || !got[1].Cut {
		t.Fatalf("listed: %+v %v", got, err)
	}
	if n, _ := st.PruneOutages(ctx, now); n != 1 {
		t.Errorf("pruned %d, want the one from over a year ago", n)
	}
	if got, _ := st.ListOutages(ctx, now.Add(-24*time.Hour)); len(got) != 1 {
		t.Errorf("since a day ago: %+v", got)
	}
}
