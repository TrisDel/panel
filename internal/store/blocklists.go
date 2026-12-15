package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Blocklist is one list the panel fetches.
//
// The domains are not here -- see the note on the table. This is what the
// panel needs to decide when to fetch and what to tell somebody about a
// list.
type Blocklist struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Enabled bool   `json:"enabled"`

	// LastTry is the last attempt; LastOK the last one that worked. Both,
	// because "fetched six hours ago, and the attempt twenty minutes ago
	// failed" is the sentence somebody needs and one timestamp cannot say
	// it.
	LastTry time.Time `json:"last_try,omitempty"`
	LastOK  time.Time `json:"last_ok,omitempty"`
	// LastError is why the last attempt failed, empty when it did not. A
	// list can have both a LastError and a healthy name count: the names
	// from the previous good fetch are still loaded and still blocking.
	LastError string `json:"last_error,omitempty"`

	Names int `json:"names"`

	// ETag and Modified are sent back on the next fetch so an unchanged
	// list costs a 304 rather than a download.
	ETag     string `json:"-"`
	Modified string `json:"-"`

	Added time.Time `json:"added"`
}

// Blocklists returns every list, enabled or not, oldest first.
//
// Order by when it was added rather than by name: the page shows them as a
// list somebody has built up, and a set that reorders itself when a list
// is renamed is harder to keep track of than one that does not.
func (s *Store) Blocklists(ctx context.Context) ([]Blocklist, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, url, enabled, last_try_ts, last_ok_ts, last_error,
		        names, etag, modified, added_ts
		   FROM blocklists ORDER BY seq ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	// A list rather than nil, so a page mapping over it on a fresh install
	// gets an empty table instead of a type error.
	out := []Blocklist{}
	for rows.Next() {
		var b Blocklist
		var lastTry, lastOK sql.NullInt64
		var added int64
		if err := rows.Scan(&b.ID, &b.Name, &b.URL, &b.Enabled,
			&lastTry, &lastOK, &b.LastError, &b.Names,
			&b.ETag, &b.Modified, &added); err != nil {
			return nil, err
		}
		if lastTry.Valid {
			b.LastTry = time.Unix(lastTry.Int64, 0).UTC()
		}
		if lastOK.Valid {
			b.LastOK = time.Unix(lastOK.Int64, 0).UTC()
		}
		b.Added = time.Unix(added, 0).UTC()
		out = append(out, b)
	}
	return out, rows.Err()
}

// AddBlocklist records a new list. The id is the caller's to choose.
func (s *Store) AddBlocklist(ctx context.Context, id, name, url string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO blocklists (id, name, url, enabled, added_ts)
		 VALUES (?, ?, ?, 1, ?)`,
		id, name, url, time.Now().Unix())
	return err
}

// RemoveBlocklist forgets a list entirely.
func (s *Store) RemoveBlocklist(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM blocklists WHERE id = ?`, id)
	return err
}

// SetBlocklistEnabled turns a list on or off without forgetting it.
//
// Separate from removing because they mean different things: turning a
// list off is a decision somebody may reverse, and losing the URL to do it
// would make the off switch a delete with extra steps.
func (s *Store) SetBlocklistEnabled(ctx context.Context, id string, on bool) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE blocklists SET enabled = ? WHERE id = ?`, on, id)
	return err
}

/* RecordFetch stores the outcome of an attempt.
 *
 * names is only written when err is nil, and this is the point of the
 * method: a failed fetch must not reduce a list's name count to zero. The
 * names from the last good fetch are still on disk and still blocking, and
 * a page showing "0 names" beside "could not fetch" would say the blocking
 * had stopped when it had not.
 *
 * The same reasoning covers etag and modified: a failed conditional
 * request must not clear the validators that would make the next one
 * conditional too.
 */
func (s *Store) RecordFetch(ctx context.Context, id string, names int,
	etag, modified string, fetchErr error) error {
	now := time.Now().Unix()
	if fetchErr != nil {
		_, err := s.db.ExecContext(ctx,
			`UPDATE blocklists SET last_try_ts = ?, last_error = ? WHERE id = ?`,
			now, fetchErr.Error(), id)
		return err
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE blocklists
		    SET last_try_ts = ?, last_ok_ts = ?, last_error = '',
		        names = ?, etag = ?, modified = ?
		  WHERE id = ?`,
		now, now, names, etag, modified, id)
	return err
}

/* RecordUnchanged marks a conditional fetch that came back 304.
 *
 * Not the same as a successful fetch and not the same as a failure: the
 * list is current, nothing was downloaded, and the name count from the
 * last real fetch still stands. Recording it as a success would be
 * accurate about the outcome and wrong about the names, since none were
 * counted.
 */
func (s *Store) RecordUnchanged(ctx context.Context, id string) error {
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx,
		`UPDATE blocklists SET last_try_ts = ?, last_ok_ts = ?, last_error = ''
		  WHERE id = ?`, now, now, id)
	return err
}

// ErrNoBlocklist is returned when an id does not name a list.
var ErrNoBlocklist = errors.New("no such blocklist")

// Blocklist returns one list by id.
func (s *Store) Blocklist(ctx context.Context, id string) (Blocklist, error) {
	lists, err := s.Blocklists(ctx)
	if err != nil {
		return Blocklist{}, err
	}
	for _, b := range lists {
		if b.ID == id {
			return b, nil
		}
	}
	return Blocklist{}, ErrNoBlocklist
}
