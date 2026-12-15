package store

import (
	"context"
	"path/filepath"
	"testing"
)

// A device's days add up to its month; another's stay apart; old days go.
func TestDataUseAddsUpByMonth(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	st.AddDataUse(ctx, "2026-10-31", map[string][2]int64{"AA:BB:CC:00:00:01": {100, 10}})
	st.AddDataUse(ctx, "2026-11-01", map[string][2]int64{"aa:bb:cc:00:00:01": {5, 1}, "aa:bb:cc:00:00:02": {7, 0}})
	st.AddDataUse(ctx, "2026-11-01", map[string][2]int64{"aa:bb:cc:00:00:01": {5, 1}})
	st.AddDataUse(ctx, "2026-11-04", map[string][2]int64{"aa:bb:cc:00:00:01": {-3, 0}, "aa:bb:cc:00:00:03": {0, 0}})
	got, err := st.DataUseMonths(ctx, "2025-11-01", "")
	if err != nil {
		t.Fatal(err)
	}
	want := []DataUse{{"2026-11", "aa:bb:cc:00:00:01", 10, 2}, {"2026-11", "aa:bb:cc:00:00:02", 7, 0}, {"2026-10", "aa:bb:cc:00:00:01", 100, 10}}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%d: got %+v, want %+v", i, got[i], want[i])
		}
	}
	one, _ := st.DataUseMonths(ctx, "2025-11-01", "AA:BB:CC:00:00:02")
	if len(one) != 1 || one[0].Down != 7 {
		t.Errorf("one device: %+v", one)
	}
	if d, _ := st.DataUseFirstDay(ctx); d != "2026-10-31" {
		t.Errorf("first day %q", d)
	}
	st.PruneDataUse(ctx, "2026-11-01")
	if d, _ := st.DataUseFirstDay(ctx); d != "2026-11-01" {
		t.Errorf("after pruning, first day %q", d)
	}
}
