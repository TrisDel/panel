package store

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

/* Far names (1.156.0; decision 268): what somebody called a far end the
 * panel did not recognise ("Work VPN"), applied wherever it shows up. */

// FarName is one name given.
type FarName struct {
	Key   string    `json:"key"`
	Name  string    `json:"name"`
	SetBy string    `json:"set_by,omitempty"`
	SetAt time.Time `json:"set_at"`
}

// ErrFarName is a key or a name that will not do.
var ErrFarName = errors.New("a far end's name is 1 to 40 characters, for a key of name: or addr:")

// FarNames is every name given, by key.
func (s *Store) FarNames(ctx context.Context) (map[string]FarName, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, name, set_by, set_at FROM far_names`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]FarName{}
	for rows.Next() {
		var f FarName
		var at int64
		if err := rows.Scan(&f.Key, &f.Name, &f.SetBy, &at); err != nil {
			return nil, err
		}
		f.SetAt = time.Unix(at, 0)
		out[f.Key] = f
	}
	return out, rows.Err()
}

// SetFarName names a far end; an empty name takes the name away.
func (s *Store) SetFarName(ctx context.Context, key, name, by string, now time.Time) error {
	key, name = strings.TrimSpace(key), strings.TrimSpace(name)
	if (!strings.HasPrefix(key, "name:") && !strings.HasPrefix(key, "addr:")) || len(key) <= 5 || len(key) > 300 {
		return ErrFarName
	}
	if name == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM far_names WHERE key = ?`, key)
		return err
	}
	if utf8.RuneCountInString(name) > 40 || strings.ContainsAny(name, "\n\r\t") {
		return ErrFarName
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO far_names (key, name, set_by, set_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET name = excluded.name, set_by = excluded.set_by, set_at = excluded.set_at`,
		key, name, by, now.Unix())
	return err
}
