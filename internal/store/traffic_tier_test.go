package store

import (
	"context"
	"testing"
	"time"
)

func TestTrafficTierSummaryRefusesAnyOtherTable(t *testing.T) {
	/* The table name cannot be a SQL placeholder, so it is interpolated --
	 * which is only safe because it is checked against a fixed list first.
	 * A caller must not be able to name anything else.
	 */
	s, _ := testStore(t)
	for _, bad := range []string{"users", "net_traffic; DROP TABLE users", "", "sqlite_master"} {
		if _, _, err := s.TrafficTierSummary(context.Background(), bad); err == nil {
			t.Errorf("%q was accepted as a traffic table", bad)
		}
	}
}

func TestTrafficTierSummaryCountsAndDates(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()

	n, newest, err := s.TrafficTierSummary(ctx, "net_traffic")
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 || !newest.IsZero() {
		t.Fatalf("a fresh store reports %d rows, newest %v", n, newest)
	}

	at := time.Now().Add(-90 * time.Second).Truncate(time.Second)
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO net_traffic (ts, interface, bytes_in, bytes_out) VALUES (?,?,?,?)`,
		at.Unix(), "eth0", 1, 2); err != nil {
		t.Fatal(err)
	}
	n, newest, err = s.TrafficTierSummary(ctx, "net_traffic")
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || !newest.Equal(at) {
		t.Fatalf("got %d rows newest %v, want 1 at %v", n, newest, at)
	}
}
