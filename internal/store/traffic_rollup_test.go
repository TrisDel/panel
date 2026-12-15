package store

import (
	"context"
	"testing"
	"time"
)

/* A steady 1MB/s for fifteen minutes, sampled once a minute.
 *
 * The arithmetic is where a silent error would sit for a month before
 * anybody noticed -- a coarse chart is not checked against anything, it
 * IS the record.
 */
func TestRollUpAveragesARealRate(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()

	base := time.Now().UTC().Add(-time.Hour).Truncate(5 * time.Minute)
	const perSec = 1 << 20 // 1MB/s
	var in, out int64
	for i := 0; i <= 15; i++ {
		at := base.Add(time.Duration(i) * time.Minute)
		if i > 0 {
			in += perSec * 60
			out += perSec * 60 / 2
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO net_traffic (ts, interface, bytes_in, bytes_out) VALUES (?,?,?,?)`,
			at.Unix(), "eth0", in, out); err != nil {
			t.Fatal(err)
		}
	}

	if err := s.RollUpTraffic(ctx, base.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}

	got, err := s.TrafficCoarse(ctx, "eth0", 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) < 2 {
		t.Fatalf("rolled up %d buckets from fifteen minutes of readings", len(got))
	}
	for _, b := range got {
		if b.InAvg < perSec*0.95 || b.InAvg > perSec*1.05 {
			t.Errorf("bucket at %v averaged %.0f B/s, want about %d", b.At, b.InAvg, perSec)
		}
		if b.OutAvg < perSec*0.45 || b.OutAvg > perSec*0.55 {
			t.Errorf("bucket at %v out-averaged %.0f B/s, want about %d", b.At, b.OutAvg, perSec/2)
		}
	}
}

func TestRollUpKeepsThePeakTheAverageHides(t *testing.T) {
	/* A five-minute average hides a one-minute burst almost entirely, and
	 * on a month view the burst is often the thing somebody is looking
	 * for. Idle for four minutes, then one minute at 10MB/s: the average
	 * is a fifth of the burst and the peak is the burst.
	 */
	s, _ := testStore(t)
	ctx := context.Background()

	/* The burst sits INSIDE a bucket, at minute 3 of 0-4.
	 *
	 * My first version put it at minute 5, which is a bucket boundary --
	 * so it landed alone in the next bucket, where the average correctly
	 * equals the peak and the assertion was nonsense. The code was right
	 * and the fixture was wrong, which is the more dangerous way round.
	 */
	base := time.Now().UTC().Add(-time.Hour).Truncate(5 * time.Minute)
	const burst = 10 << 20
	var in int64
	for i := 0; i <= 5; i++ {
		at := base.Add(time.Duration(i) * time.Minute)
		if i == 3 {
			in += burst * 60
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO net_traffic (ts, interface, bytes_in, bytes_out) VALUES (?,?,?,?)`,
			at.Unix(), "eth0", in, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RollUpTraffic(ctx, base.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, _ := s.TrafficCoarse(ctx, "eth0", 2*time.Hour)
	var sawPeak bool
	for _, b := range got {
		if b.InPeak > burst*0.9 {
			sawPeak = true
			if b.InAvg > burst*0.5 {
				t.Errorf("the average %.0f is not an average of a bucket with one burst", b.InAvg)
			}
		}
	}
	if !sawPeak {
		t.Error("the burst does not appear as a peak in any bucket, so a month view would not show it")
	}
}

func TestRollUpSkipsACounterReset(t *testing.T) {
	/* An interface brought down and up starts its counters again. Neither
	 * a negative rate nor the enormous positive one an unsigned
	 * subtraction gives is true, and either would dominate a month.
	 */
	s, _ := testStore(t)
	ctx := context.Background()

	base := time.Now().UTC().Add(-time.Hour).Truncate(5 * time.Minute)
	for i, v := range []int64{0, 60_000, 120_000, 10, 60_010, 120_010} {
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO net_traffic (ts, interface, bytes_in, bytes_out) VALUES (?,?,?,?)`,
			base.Add(time.Duration(i)*time.Minute).Unix(), "eth0", v, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RollUpTraffic(ctx, base.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, _ := s.TrafficCoarse(ctx, "eth0", 2*time.Hour)
	for _, b := range got {
		if b.InAvg < 0 || b.InPeak > 100_000 {
			t.Fatalf("a reset produced avg %.0f peak %.0f B/s", b.InAvg, b.InPeak)
		}
	}
}

func TestRollUpIsSafeToRunTwice(t *testing.T) {
	// It runs on a ticker that may fire twice after a clock change, so a
	// second pass over the same range must rewrite rather than duplicate.
	s, _ := testStore(t)
	ctx := context.Background()

	base := time.Now().UTC().Add(-time.Hour).Truncate(5 * time.Minute)
	var in int64
	for i := 0; i <= 10; i++ {
		in += 60_000
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO net_traffic (ts, interface, bytes_in, bytes_out) VALUES (?,?,?,?)`,
			base.Add(time.Duration(i)*time.Minute).Unix(), "eth0", in, in); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RollUpTraffic(ctx, base.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	first, _ := s.TrafficCoarse(ctx, "eth0", 2*time.Hour)
	if err := s.RollUpTraffic(ctx, base.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	second, _ := s.TrafficCoarse(ctx, "eth0", 2*time.Hour)

	if len(first) != len(second) {
		t.Fatalf("a second run turned %d buckets into %d", len(first), len(second))
	}
}

func TestRollUpDoesNotPruneWhatItHasNotFoldedIn(t *testing.T) {
	/* The ordering that matters: prune AFTER the rollup. A reading deleted
	 * before it is folded in is gone from both tiers, and the gap is
	 * invisible -- the coarse chart simply has nothing there.
	 */
	s, _ := testStore(t)
	ctx := context.Background()

	old := time.Now().UTC().Add(-47 * time.Hour).Truncate(5 * time.Minute)
	var in int64
	for i := 0; i <= 10; i++ {
		in += 60_000
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO net_traffic (ts, interface, bytes_in, bytes_out) VALUES (?,?,?,?)`,
			old.Add(time.Duration(i)*time.Minute).Unix(), "eth0", in, in); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RollUpTraffic(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	got, _ := s.TrafficCoarse(ctx, "eth0", 48*time.Hour)
	if len(got) == 0 {
		t.Fatal("readings close to the fine tier's edge were pruned before being rolled up")
	}
}
