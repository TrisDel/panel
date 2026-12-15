package store

import (
	"context"
	"testing"
	"time"
)

func TestTrafficRoundTrip(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()

	// Nothing recorded yet is an empty slice, not an error.
	got, err := st.TrafficHistory(ctx, "em0")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("expected no history yet, got %d rows", len(got))
	}

	if err := st.RecordTraffic(ctx, "em0", 1000, 200); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTraffic(ctx, "em0", 1500, 260); err != nil {
		t.Fatal(err)
	}
	// A different interface must not appear in em0's history.
	if err := st.RecordTraffic(ctx, "em1", 9000, 9000); err != nil {
		t.Fatal(err)
	}

	got, err = st.TrafficHistory(ctx, "em0")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 readings for em0, got %d", len(got))
	}
	// Oldest first: the order a chart wants to draw them in.
	if got[0].BytesIn != 1000 || got[1].BytesIn != 1500 {
		t.Fatalf("expected readings in insertion order, got %+v", got)
	}
}

func TestTrafficPruning(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()

	old := time.Now().Add(-TrafficRetention - time.Hour).Unix()
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO net_traffic (ts, interface, bytes_in, bytes_out) VALUES (?, 'em0', 1, 1)`, old); err != nil {
		t.Fatal(err)
	}

	// RecordTraffic prunes in the same call, so a fresh reading is what
	// triggers the old one's removal -- there is no separate ticker to wait
	// for in a test.
	if err := st.RecordTraffic(ctx, "em0", 2, 2); err != nil {
		t.Fatal(err)
	}

	got, err := st.TrafficHistory(ctx, "em0")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("expected the reading older than TrafficRetention to be pruned, got %d rows", len(got))
	}
	if got[0].BytesIn != 2 {
		t.Fatalf("expected the surviving row to be the fresh one, got %+v", got[0])
	}
}

func TestTrafficPruningKeepsOtherInterfaces(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()

	old := time.Now().Add(-TrafficRetention - time.Hour).Unix()
	if _, err := st.db.ExecContext(ctx,
		`INSERT INTO net_traffic (ts, interface, bytes_in, bytes_out) VALUES (?, 'em1', 1, 1)`, old); err != nil {
		t.Fatal(err)
	}

	// Pruning is scoped to the interface being recorded, not the whole
	// table: an old em0 reading recording should not be the thing that
	// decides whether an old em1 reading survives.
	if err := st.RecordTraffic(ctx, "em0", 2, 2); err != nil {
		t.Fatal(err)
	}

	got, err := st.TrafficHistory(ctx, "em1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("expected em1's old reading to survive em0's prune, got %d rows", len(got))
	}
}
