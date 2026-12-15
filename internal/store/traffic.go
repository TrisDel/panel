package store

import (
	"context"
	"time"
)

/* TrafficRetention is how long a one-minute reading is kept.
 *
 * This was 24 hours, with a note that a week or a month would want a
 * coarser second tier the way RRD-style tools do it. That tier exists now
 * -- net_traffic_5m, thirty days of five-minute buckets -- and this is the
 * fine tier beneath it.
 *
 * It is TrafficFineRetention, not a number of its own: RecordTraffic
 * prunes on every insert, and if it pruned at 24 hours while the rollup
 * expected 48 the readings would be deleted before being folded in and
 * lost from BOTH tiers, with nothing to show that they ever existed.
 * One constant so the two cannot disagree.
 */
const TrafficRetention = TrafficFineRetention

// TrafficSample is one reading: cumulative counters, not a rate. See the
// comment on the net_traffic table for why a rate is computed by the reader
// rather than stored.
type TrafficSample struct {
	At       time.Time
	BytesIn  int64
	BytesOut int64
}

// RecordTraffic appends one reading and prunes anything older than
// TrafficRetention in the same call, so no separate ticker is needed to keep
// this table from growing forever.
func (s *Store) RecordTraffic(ctx context.Context, iface string, bytesIn, bytesOut int64) error {
	now := time.Now()
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO net_traffic (ts, interface, bytes_in, bytes_out) VALUES (?, ?, ?, ?)`,
		now.Unix(), iface, bytesIn, bytesOut); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM net_traffic WHERE interface = ? AND ts < ?`,
		iface, now.Add(-TrafficRetention).Unix())
	return err
}

// TrafficHistory returns every reading kept for iface, oldest first -- the
// order a chart wants to draw them in.
func (s *Store) TrafficHistory(ctx context.Context, iface string) ([]TrafficSample, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT ts, bytes_in, bytes_out FROM net_traffic WHERE interface = ? ORDER BY ts ASC`,
		iface)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []TrafficSample
	for rows.Next() {
		var ts, in, outB int64
		if err := rows.Scan(&ts, &in, &outB); err != nil {
			return nil, err
		}
		out = append(out, TrafficSample{At: time.Unix(ts, 0), BytesIn: in, BytesOut: outB})
	}
	return out, rows.Err()
}
