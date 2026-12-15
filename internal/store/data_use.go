package store

/* Data use per device (1.206.0): a row a day for each device, its bytes
 * down and up added to as the panel reads the counters (internal/api,
 * data_use.go). */

import (
	"context"
	"strings"
)

// DataUse is one device's bytes in a span: a day, or a month.
type DataUse struct {
	Span string `json:"span"` // YYYY-MM-DD or YYYY-MM
	MAC  string `json:"mac"`
	Down int64  `json:"down"`
	Up   int64  `json:"up"`
}

// AddDataUse adds each device's bytes to its day.
func (s *Store) AddDataUse(ctx context.Context, day string, use map[string][2]int64) error {
	if len(use) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for mac, b := range use {
		if b[0] <= 0 && b[1] <= 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO device_data_use (day, mac, down, up) VALUES (?, ?, ?, ?)
			ON CONFLICT (day, mac) DO UPDATE SET down = down + excluded.down, up = up + excluded.up`,
			day, strings.ToLower(mac), max(b[0], 0), max(b[1], 0)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

/* DataUseMonths is each device's months from fromDay on (YYYY-MM-DD), or
 * one device's when mac is given; newest month first. */
func (s *Store) DataUseMonths(ctx context.Context, fromDay, mac string) ([]DataUse, error) {
	q := `SELECT substr(day, 1, 7) AS month, mac, SUM(down), SUM(up) FROM device_data_use WHERE day >= ?`
	args := []any{fromDay}
	if mac != "" {
		q += ` AND mac = ?`
		args = append(args, strings.ToLower(mac))
	}
	q += ` GROUP BY month, mac ORDER BY month DESC, mac`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DataUse
	for rows.Next() {
		var d DataUse
		if err := rows.Scan(&d.Span, &d.MAC, &d.Down, &d.Up); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// DataUseFirstDay is the first day counted, "" when none is.
func (s *Store) DataUseFirstDay(ctx context.Context) (string, error) {
	var d *string
	if err := s.db.QueryRowContext(ctx, `SELECT MIN(day) FROM device_data_use`).Scan(&d); err != nil || d == nil {
		return "", err
	}
	return *d, nil
}

// PruneDataUse forgets the days before beforeDay.
func (s *Store) PruneDataUse(ctx context.Context, beforeDay string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM device_data_use WHERE day < ?`, beforeDay)
	return err
}
