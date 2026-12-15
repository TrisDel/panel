package store

import (
	"context"
	"errors"
	"strings"
	"time"
)

/* Wi-Fi speed tests (1.220.0; schema 0036): between a device and this
 * panel, with where the device was. The last SpeedTestsKept are kept. */

// SpeedTestsKept is how many tests are kept, newest.
const SpeedTestsKept = 100

// SpeedTest is one test.
type SpeedTest struct {
	ID       int64     `json:"id"`
	At       time.Time `json:"at"`
	MAC      string    `json:"mac"`
	Device   string    `json:"device"`
	Via      string    `json:"via,omitempty"`
	Network  string    `json:"network,omitempty"`
	Band     string    `json:"band,omitempty"`
	Signal   int       `json:"signal_dbm,omitempty"`
	Cable    bool      `json:"cable,omitempty"`
	DownKbit int64     `json:"down_kbit"`
	UpKbit   int64     `json:"up_kbit"`
	PingMS   int       `json:"ping_ms"`
	App      bool      `json:"app,omitempty"`
	By       string    `json:"by,omitempty"`
}

// MaxSpeedKbit is the fastest a test may say: 10 Gbit/s.
const MaxSpeedKbit = 10_000_000

// AddSpeedTest records a test and lets go of those past the last SpeedTestsKept.
func (s *Store) AddSpeedTest(ctx context.Context, t SpeedTest) (SpeedTest, error) {
	if t.DownKbit < 0 || t.UpKbit < 0 || t.DownKbit > MaxSpeedKbit || t.UpKbit > MaxSpeedKbit || t.PingMS < 0 || t.PingMS > 60_000 {
		return t, errors.New("a speed out of range")
	}
	t.MAC = strings.ToLower(strings.TrimSpace(t.MAC))
	if t.At.IsZero() {
		t.At = time.Now()
	}
	b := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return t, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `INSERT INTO speed_tests (at, mac, device, via, network, band, signal, cable, down_kbit, up_kbit, ping_ms, app, by_user)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, t.At.Unix(), t.MAC, t.Device, t.Via, t.Network, t.Band, t.Signal, b(t.Cable),
		t.DownKbit, t.UpKbit, t.PingMS, b(t.App), t.By)
	if err != nil {
		return t, err
	}
	t.ID, _ = res.LastInsertId()
	if _, err := tx.ExecContext(ctx, `DELETE FROM speed_tests WHERE id NOT IN (SELECT id FROM speed_tests ORDER BY id DESC LIMIT ?)`, SpeedTestsKept); err != nil {
		return t, err
	}
	return t, tx.Commit()
}

// SpeedTests are the tests kept, newest first; mac, when not "", only that device's.
func (s *Store) SpeedTests(ctx context.Context, mac string) ([]SpeedTest, error) {
	q := `SELECT id, at, mac, device, via, network, band, signal, cable, down_kbit, up_kbit, ping_ms, app, by_user FROM speed_tests`
	var args []any
	if mac != "" {
		q += ` WHERE mac = ?`
		args = append(args, strings.ToLower(mac))
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY id DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SpeedTest{}
	for rows.Next() {
		var t SpeedTest
		var at int64
		var cable, app int
		if err := rows.Scan(&t.ID, &at, &t.MAC, &t.Device, &t.Via, &t.Network, &t.Band, &t.Signal, &cable, &t.DownKbit, &t.UpKbit,
			&t.PingMS, &app, &t.By); err != nil {
			return nil, err
		}
		t.At, t.Cable, t.App = time.Unix(at, 0), cable != 0, app != 0
		out = append(out, t)
	}
	return out, rows.Err()
}
