package store

import (
	"context"
	"time"
)

/* The internet's outages (1.190.0; internal/outage finds them, panel-api
 * keeps them here). A year of them: OutageRetention. */

// OutageRetention is how long an outage is kept.
const OutageRetention = 365 * 24 * time.Hour

// Outage is one kept: see internal/outage.Outage, which it is made from.
type Outage struct {
	Start, End                      time.Time
	Rounds, GatewayAsked, GatewayUp int
	Cut                             bool
}

// AddOutage keeps one; one with the same start is already kept, and is left. It says whether it was new.
func (s *Store) AddOutage(ctx context.Context, o Outage) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO internet_outages (start_ts, end_ts, rounds, gateway_asked, gateway_up, cut)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		o.Start.Unix(), o.End.Unix(), o.Rounds, o.GatewayAsked, o.GatewayUp, boolToInt(o.Cut))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ListOutages is those that began at or after since, newest first.
func (s *Store) ListOutages(ctx context.Context, since time.Time) ([]Outage, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT start_ts, end_ts, rounds, gateway_asked, gateway_up, cut FROM internet_outages
		  WHERE start_ts >= ? ORDER BY start_ts DESC`, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Outage{}
	for rows.Next() {
		var o Outage
		var start, end int64
		var cut int
		if err := rows.Scan(&start, &end, &o.Rounds, &o.GatewayAsked, &o.GatewayUp, &cut); err != nil {
			return nil, err
		}
		o.Start, o.End, o.Cut = time.Unix(start, 0).UTC(), time.Unix(end, 0).UTC(), cut == 1
		out = append(out, o)
	}
	return out, rows.Err()
}

// PruneOutages forgets those that began longer than OutageRetention before now.
func (s *Store) PruneOutages(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM internet_outages WHERE start_ts < ?`, now.Add(-OutageRetention).Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
