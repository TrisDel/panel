package store

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"time"
)

/* Rolling the fine traffic tier up into a coarse one.
 *
 * net_traffic holds one-minute readings for 48 hours; net_traffic_5m holds
 * five-minute buckets for thirty days. The fine tier answers "what
 * happened this afternoon" and the coarse one answers "what has this
 * month looked like", and keeping a month at one-minute resolution would
 * be 43,200 rows per interface to draw a chart 600 pixels wide.
 *
 * # WHY THE ROLLUP DIFFERENCES, AND THE FINE TIER DOES NOT
 *
 * net_traffic stores cumulative counters and leaves the differencing to
 * the reader, because a rate needs two points and a decision about what a
 * counter going backwards means. That is right for raw readings: it bakes
 * no assumption into what is written forever.
 *
 * A rollup cannot do that. The average of five cumulative readings is not
 * a counter, and a bucket boundary is exactly where a reset would hide.
 * So the rollup differences while it still has the fine data either side
 * of every gap, and stores bytes per second. The decision is made once,
 * at the moment there is enough information to make it correctly.
 */

// TrafficCoarseRetention is how long a five-minute bucket is kept.
const TrafficCoarseRetention = 30 * 24 * time.Hour

// trafficBucket is the coarse tier's resolution.
const trafficBucket = 5 * time.Minute

/* TrafficFineRetention is how long the one-minute readings are kept.
 *
 * Longer than the coarse tier's resolution by a wide margin, so the rollup
 * always has complete buckets to work from -- a reading deleted before it
 * was rolled up is lost from both tiers.
 *
 * 48 hours rather than 24: the fine tier is what the 24-hour view draws,
 * so keeping exactly 24 hours means the left edge of that view is always
 * about to vanish.
 */
const TrafficFineRetention = 48 * time.Hour

/* CoarseSample is one five-minute bucket, in bytes per second.
 *
 * Tagged, because this is marshalled straight onto the wire and every
 * other type in this API is snake_case. Without tags Go sends `InAvg`,
 * which works and makes this one endpoint answer in a different dialect
 * from the rest -- the sort of inconsistency nobody notices until they
 * are writing a client against it.
 */
type CoarseSample struct {
	At      time.Time `json:"at"`
	InAvg   float64   `json:"in_avg"`
	OutAvg  float64   `json:"out_avg"`
	InPeak  float64   `json:"in_peak"`
	OutPeak float64   `json:"out_peak"`
}

/* RollUpTraffic folds completed five-minute buckets into the coarse tier
 * and prunes what each tier no longer needs to hold.
 *
 * Only COMPLETED buckets: a bucket still being filled would be written
 * with a partial average and then, on the next run, written again with a
 * different one. The UNIQUE index makes that harmless rather than
 * duplicating, but a figure that changes after the fact is a figure
 * somebody cannot trust.
 */
func (s *Store) RollUpTraffic(ctx context.Context, now time.Time) error {
	cutoff := now.Truncate(trafficBucket)

	ifaces, err := s.trafficInterfaces(ctx)
	if err != nil {
		return err
	}

	for _, iface := range ifaces {
		if err := s.rollUpInterface(ctx, iface, cutoff); err != nil {
			return err
		}
	}

	/* Pruned after the rollup, never before: a reading deleted before it
	 * has been folded in is gone from both tiers, and the gap would be
	 * invisible -- the coarse chart would simply have nothing there. */
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM net_traffic WHERE ts < ?`,
		now.Add(-TrafficFineRetention).Unix()); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`DELETE FROM net_traffic_5m WHERE ts < ?`,
		now.Add(-TrafficCoarseRetention).Unix())
	return err
}

func (s *Store) trafficInterfaces(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT interface FROM net_traffic`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

func (s *Store) rollUpInterface(ctx context.Context, iface string, cutoff time.Time) error {
	/* Start after the newest bucket already written, so a run costs only
	 * what has arrived since the last one. Without this every run would
	 * re-read the whole fine tier -- 2,880 rows per interface -- to
	 * rewrite buckets that have not changed. */
	var since int64
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(ts), 0) FROM net_traffic_5m WHERE interface = ?`,
		iface).Scan(&since)
	if err != nil {
		return err
	}

	/* One reading BEFORE the range as well, because a rate needs a
	 * predecessor. Without it the first reading of each run has nothing to
	 * difference against and its bucket starts a sample short. */
	rows, err := s.db.QueryContext(ctx,
		`SELECT ts, bytes_in, bytes_out FROM net_traffic
		  WHERE interface = ? AND ts >= ? AND ts < ?
		  ORDER BY ts ASC`,
		iface, since, cutoff.Unix())
	if err != nil {
		return err
	}
	defer rows.Close()

	type acc struct {
		inSum, outSum   float64
		inPeak, outPeak float64
		n               int
	}
	buckets := map[int64]*acc{}

	var prevTs, prevIn, prevOut int64
	var have bool
	for rows.Next() {
		var ts, in, out int64
		if err := rows.Scan(&ts, &in, &out); err != nil {
			return err
		}
		if have {
			secs := float64(ts - prevTs)
			/* A counter that went backwards means the interface was
			 * brought down and up, or the machine rebooted. Skipped
			 * rather than recorded as a negative rate or as the enormous
			 * positive one an unsigned subtraction would give -- the same
			 * decision the live chart makes, taken here once. */
			if secs > 0 && in >= prevIn && out >= prevOut {
				inRate := float64(in-prevIn) / secs
				outRate := float64(out-prevOut) / secs
				key := time.Unix(ts, 0).UTC().Truncate(trafficBucket).Unix()
				b := buckets[key]
				if b == nil {
					b = &acc{}
					buckets[key] = b
				}
				b.inSum += inRate
				b.outSum += outRate
				b.inPeak = math.Max(b.inPeak, inRate)
				b.outPeak = math.Max(b.outPeak, outRate)
				b.n++
			}
		}
		prevTs, prevIn, prevOut = ts, in, out
		have = true
	}
	if err := rows.Err(); err != nil {
		return err
	}

	for key, b := range buckets {
		if b.n == 0 {
			continue
		}
		/* INSERT OR REPLACE against the UNIQUE index, so re-running over a
		 * range already covered rewrites rather than duplicating. That is
		 * what makes this safe on a ticker that may fire twice after a
		 * clock change. */
		if _, err := s.db.ExecContext(ctx,
			`INSERT OR REPLACE INTO net_traffic_5m
			   (ts, interface, in_avg, out_avg, in_peak, out_peak)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			key, iface,
			b.inSum/float64(b.n), b.outSum/float64(b.n),
			b.inPeak, b.outPeak); err != nil {
			return err
		}
	}
	return nil
}

/* TrafficCoarse returns the five-minute buckets for one interface, oldest
 * first, limited to the given span.
 *
 * Already rates, so unlike TrafficHistory the caller does no
 * differencing -- and must not, or it would difference an average.
 */
func (s *Store) TrafficCoarse(ctx context.Context, iface string, span time.Duration) ([]CoarseSample, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT ts, in_avg, out_avg, in_peak, out_peak FROM net_traffic_5m
		  WHERE interface = ? AND ts >= ?
		  ORDER BY ts ASC`,
		iface, time.Now().Add(-span).Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []CoarseSample
	for rows.Next() {
		var ts int64
		var c CoarseSample
		if err := rows.Scan(&ts, &c.InAvg, &c.OutAvg, &c.InPeak, &c.OutPeak); err != nil {
			return nil, err
		}
		c.At = time.Unix(ts, 0).UTC()
		out = append(out, c)
	}
	return out, rows.Err()
}

/* TrafficTierSummary reports how many rows a traffic tier holds and when
 * the newest was written.
 *
 * The table name is a parameter, which SQL placeholders cannot carry --
 * so it is checked against a fixed list rather than interpolated. A
 * caller cannot pass anything that is not one of the two tiers, which is
 * the only safe way to take a table name from anywhere.
 */
func (s *Store) TrafficTierSummary(ctx context.Context, table string) (int, time.Time, error) {
	switch table {
	case "net_traffic", "net_traffic_5m":
	default:
		return 0, time.Time{}, fmt.Errorf("%q is not a traffic table", table)
	}

	var n int
	var newest sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*), MAX(ts) FROM `+table).Scan(&n, &newest)
	if err != nil {
		return 0, time.Time{}, err
	}
	if !newest.Valid {
		return n, time.Time{}, nil
	}
	return n, time.Unix(newest.Int64, 0), nil
}
