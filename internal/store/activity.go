package store

import (
	"context"
	"encoding/json"
	"time"
)

/* Home's Activity card: what happened, a line each (1.100.0; see
 * schema/0010_activity.sql). */

// ActivityRetention is how long a moment is kept (decision 42).
const ActivityRetention = 7 * 24 * time.Hour

// Moment is one line of the Activity card.
type Moment struct {
	ID     int64     `json:"id"`
	TS     time.Time `json:"ts"`
	Source string    `json:"source"`
	Kind   string    `json:"kind"`
	Level  string    `json:"level"`
	Text   string    `json:"text"`
	Detail string    `json:"detail,omitempty"`
	// Link is the page it opens (1.120.0): "audit/123"; empty for one worked out from its kind.
	Link string `json:"link,omitempty"`
	// Lines are what a firewall change added and took away (1.199.6).
	Lines []string `json:"lines,omitempty"`
	// Dedupe, when set, makes a second offer of the same moment a no-op.
	Dedupe string `json:"-"`
	/* Words and Facts are for its notification only, not kept (1.210.0):
	 * what it says in place of Detail, and the details an email shows in a
	 * box ("Down at 17:16"). */
	Words string `json:"-"`
	Facts []Fact `json:"-"`
}

// Fact is one detail of a moment's notification.
type Fact struct{ Name, Value string }

// AddMoment records a moment. It says whether it was new: a moment whose
// dedupe key is already recorded is not recorded again.
func (s *Store) AddMoment(ctx context.Context, m Moment) (bool, error) {
	if m.TS.IsZero() {
		m.TS = time.Now()
	}
	if m.Level == "" {
		m.Level = "good"
	}
	var dedupe any
	if m.Dedupe != "" {
		dedupe = m.Dedupe
	}
	lines := ""
	if len(m.Lines) > 0 {
		b, _ := json.Marshal(m.Lines)
		lines = string(b)
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO activity (ts, source, kind, level, text, detail, link, lines, dedupe)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		m.TS.UnixMilli(), m.Source, m.Kind, m.Level, m.Text, m.Detail, m.Link, lines, dedupe)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ListMoments is the newest moments, newest first.
func (s *Store) ListMoments(ctx context.Context, limit int) ([]Moment, error) {
	return s.ListMomentsBefore(ctx, 0, limit)
}

/* ListMomentsBefore is a page of them, newest first, older than the moment
 * before names (0: from the newest) -- the Activity page's Recent tab
 * (1.120.0). */
func (s *Store) ListMomentsBefore(ctx context.Context, before int64, limit int) ([]Moment, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	q := `SELECT id, ts, source, kind, level, text, detail, link, lines FROM activity`
	args := []any{}
	if before > 0 {
		q += ` WHERE (ts, id) < (SELECT ts, id FROM activity WHERE id = ?)`
		args = append(args, before)
	}
	q += ` ORDER BY ts DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Moment
	for rows.Next() {
		var m Moment
		var ts int64
		var lines string
		if err := rows.Scan(&m.ID, &ts, &m.Source, &m.Kind, &m.Level, &m.Text, &m.Detail, &m.Link, &lines); err != nil {
			return nil, err
		}
		if lines != "" {
			_ = json.Unmarshal([]byte(lines), &m.Lines)
		}
		m.TS = time.UnixMilli(ts).UTC()
		out = append(out, m)
	}
	return out, rows.Err()
}

// PruneMoments forgets moments older than the retention.
func (s *Store) PruneMoments(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM activity WHERE ts < ?`,
		now.Add(-ActivityRetention).UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
