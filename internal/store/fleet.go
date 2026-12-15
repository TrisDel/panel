package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

/* The panels this one is paired with, and the pairing codes (1.101.0; see
 * schema/0011_fleet.sql). */

// Peer is a paired panel.
type Peer struct {
	Fingerprint string    `json:"fingerprint"`
	Cert        []byte    `json:"-"`
	Name        string    `json:"name"`
	Address     string    `json:"address"`
	PairedAt    time.Time `json:"paired_at"`
	PairedBy    string    `json:"paired_by"`
	LastSeen    time.Time `json:"last_seen"`
	Facts       string    `json:"-"`
	FactsAt     time.Time `json:"facts_at"`
	// Share is "see" or "accounts" (1.113.0, decision 81).
	Share string `json:"share"`
	/* Via is set on a panel seen through another (1.177.0, decisions
	 * 334-336): the paired panel that tells of it, by key and by name,
	 * and how many panels away it is (2: paired with one paired here).
	 * Empty on a panel paired with this one. */
	Via     string `json:"via,omitempty"`
	ViaName string `json:"via_name,omitempty"`
	Hops    int    `json:"hops,omitempty"`
}

// PutPeer records a pairing, or renews one with the same key.
func (s *Store) PutPeer(ctx context.Context, p Peer) error {
	if p.PairedAt.IsZero() {
		p.PairedAt = time.Now()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO fleet_peers (fingerprint, cert, name, address, paired_at, paired_by, last_seen)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(fingerprint) DO UPDATE SET
			cert = excluded.cert, name = excluded.name, address = excluded.address,
			paired_at = excluded.paired_at, paired_by = excluded.paired_by, last_seen = excluded.last_seen,
			share = 'see'`,
		p.Fingerprint, p.Cert, p.Name, p.Address, p.PairedAt.Unix(), p.PairedBy, lastSeen(p))
	return err
}

// Peers is every paired panel, by name.
func (s *Store) Peers(ctx context.Context) ([]Peer, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT fingerprint, cert, name, address, paired_at, paired_by, last_seen, facts, facts_at, share
		  FROM fleet_peers ORDER BY name, fingerprint`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Peer
	for rows.Next() {
		var p Peer
		var paired, seen, factsAt int64
		if err := rows.Scan(&p.Fingerprint, &p.Cert, &p.Name, &p.Address, &paired, &p.PairedBy, &seen, &p.Facts, &factsAt, &p.Share); err != nil {
			return nil, err
		}
		p.PairedAt = time.Unix(paired, 0).UTC()
		if seen > 0 {
			p.LastSeen = time.Unix(seen, 0).UTC()
		}
		if factsAt > 0 {
			p.FactsAt = time.Unix(factsAt, 0).UTC()
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ErrNoPeer is a fingerprint this panel is not paired with.
var ErrNoPeer = errors.New("not paired with that panel")

// Peer is one paired panel.
func (s *Store) Peer(ctx context.Context, fp string) (Peer, error) {
	ps, err := s.Peers(ctx)
	if err != nil {
		return Peer{}, err
	}
	for _, p := range ps {
		if p.Fingerprint == fp {
			return p, nil
		}
	}
	return Peer{}, ErrNoPeer
}

// DeletePeer forgets a pairing. It says whether there was one.
func (s *Store) DeletePeer(ctx context.Context, fp string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM fleet_peers WHERE fingerprint = ?`, fp)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	// What it told of goes with it (decision 336).
	if err := s.SetThrough(ctx, fp, nil); err != nil {
		return n > 0, err
	}
	// And what waits between them ends (1.180.0).
	if err := s.endRequestsOf(ctx, fp, time.Now()); err != nil {
		return n > 0, err
	}
	return n > 0, nil
}

// PeerSeen records an answer from a peer: its facts, and where it was.
func (s *Store) PeerSeen(ctx context.Context, fp, name, address, facts string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE fleet_peers SET last_seen = ?, facts = ?, facts_at = ?,
			name = CASE WHEN ? = '' THEN name ELSE ? END,
			address = CASE WHEN ? = '' THEN address ELSE ? END
		 WHERE fingerprint = ?`,
		at.Unix(), facts, at.Unix(), name, name, address, address, fp)
	return err
}

// CodeValidity is how long a pairing code lasts (decision 33).
const CodeValidity = 10 * time.Minute

/* PutCode records a code to be typed on another panel. One code at a time:
 * making a new one ends any other, so an old code read over somebody's
 * shoulder is not still waiting. */
func (s *Store) PutCode(ctx context.Context, code, by string, now time.Time) (time.Time, error) {
	return s.PutCodeFor(ctx, code, by, CodePair, now)
}

// CodePair is a code's purpose when it pairs; "share:<fingerprint>" when
// it raises one pairing to sharing accounts (1.113.0).
const CodePair = "pair"

// PutCodeFor records a code for a purpose.
func (s *Store) PutCodeFor(ctx context.Context, code, by, purpose string, now time.Time) (time.Time, error) {
	/* To the second, as it is kept (1.110.1): the code's maker was told
	 * 12:10:07.482 and the page then read 12:10:07 back, took them for two
	 * different codes, and put its code away within a second of showing
	 * it. */
	exp := now.Add(CodeValidity).Truncate(time.Second)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return time.Time{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM fleet_codes`); err != nil {
		return time.Time{}, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO fleet_codes (code, expires, tries, made_by, purpose) VALUES (?, ?, ?, ?, ?)`,
		code, exp.Unix(), CodeTries, by, purpose); err != nil {
		return time.Time{}, err
	}
	return exp, tx.Commit()
}

// CurrentCode is the code waiting, if one is and it is still valid.
func (s *Store) CurrentCode(ctx context.Context, now time.Time) (code string, expires time.Time, ok bool, err error) {
	var exp int64
	err = s.db.QueryRowContext(ctx,
		`SELECT code, expires FROM fleet_codes WHERE expires > ? AND tries > 0 LIMIT 1`, now.Unix()).Scan(&code, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, false, nil
	}
	if err != nil {
		return "", time.Time{}, false, err
	}
	return code, time.Unix(exp, 0), true, nil
}

// SpendCode uses the code up: it paired a panel.
func (s *Store) SpendCode(ctx context.Context, code string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM fleet_codes WHERE code = ?`, code)
	return err
}

// CodePurpose is what the code is for.
func (s *Store) CodePurpose(ctx context.Context, code string) string {
	var p string
	s.db.QueryRowContext(ctx, `SELECT purpose FROM fleet_codes WHERE code = ?`, code).Scan(&p)
	return p
}

// CodeTries is how many wrong proofs, from anywhere, spend a code.
const CodeTries = 20

// CodeMadeBy is who made the code, for the audit trail.
func (s *Store) CodeMadeBy(ctx context.Context, code string) string {
	var by string
	s.db.QueryRowContext(ctx, `SELECT made_by FROM fleet_codes WHERE code = ?`, code).Scan(&by)
	return by
}

// MissCode counts a wrong proof against the code; the CodeTries-th spends it.
func (s *Store) MissCode(ctx context.Context, code string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE fleet_codes SET tries = tries - 1 WHERE code = ?`, code); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM fleet_codes WHERE tries <= 0`)
	return err
}

// EndCode takes the waiting code away (the person closed it).
func (s *Store) EndCode(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM fleet_codes`)
	return err
}

/* lastSeen is when a panel was last heard from, as recorded: a pairing
 * just made on the host's side is not yet "answering" -- the other side
 * may not have finished (it checks the host's proof after the host has
 * recorded it) -- until it is read from. */
func lastSeen(p Peer) int64 {
	if p.LastSeen.IsZero() {
		return 0
	}
	return p.LastSeen.Unix()
}
