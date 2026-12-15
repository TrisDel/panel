package store

import (
	"context"
	"time"
)

/* Panels seen through another (1.177.0; design/appliances.md, decisions
 * 334-336; schema/0023_fleet_through.sql). */

// Through is a panel as a paired one tells of it.
type Through struct {
	Fingerprint string `json:"fingerprint"`
	Cert        []byte `json:"cert"`
	Name        string `json:"name"`
	Address     string `json:"address"`
	Hops        int    `json:"hops"` // from the panel telling: 1, paired with it
}

/* SetThrough replaces what the paired panel via tells of. nil takes it all
 * away: via was unpaired. What no paired panel tells of any more is
 * forgotten whole, what it last said too. */
func (s *Store) SetThrough(ctx context.Context, via string, list []Through) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM fleet_through WHERE via = ?`, via); err != nil {
		return err
	}
	for _, t := range list {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO fleet_through (fingerprint, via, cert, name, address, hops) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(fingerprint, via) DO UPDATE SET cert = excluded.cert, name = excluded.name,
				address = excluded.address, hops = MIN(hops, excluded.hops)`,
			t.Fingerprint, via, t.Cert, t.Name, t.Address, t.Hops+1); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM fleet_far WHERE fingerprint NOT IN (SELECT fingerprint FROM fleet_through)`); err != nil {
		return err
	}
	return tx.Commit()
}

/* ThroughPeers is every panel seen through another and not paired with
 * this one: each through the nearest paired panel that tells of it (by
 * name after that), with what it last said. */
func (s *Store) ThroughPeers(ctx context.Context) ([]Peer, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.fingerprint, t.via, v.name, t.cert, t.name, t.address, t.hops,
		       COALESCE(f.address, ''), COALESCE(f.last_seen, 0), COALESCE(f.facts, ''), COALESCE(f.facts_at, 0)
		  FROM fleet_through t
		  JOIN fleet_peers v ON v.fingerprint = t.via
		  LEFT JOIN fleet_far f ON f.fingerprint = t.fingerprint
		 WHERE t.fingerprint NOT IN (SELECT fingerprint FROM fleet_peers)
		 ORDER BY t.fingerprint, t.hops, v.name, t.via`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Peer
	for rows.Next() {
		var p Peer
		var told, farAddr string
		var seen, factsAt int64
		if err := rows.Scan(&p.Fingerprint, &p.Via, &p.ViaName, &p.Cert, &p.Name, &told, &p.Hops,
			&farAddr, &seen, &p.Facts, &factsAt); err != nil {
			return nil, err
		}
		if len(out) > 0 && out[len(out)-1].Fingerprint == p.Fingerprint {
			continue // a farther telling of one already had
		}
		// Where it answered this panel itself, before where via reaches it.
		p.Address = told
		if farAddr != "" {
			p.Address = farAddr
		}
		p.Share = "see"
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

// ThroughPeer is one panel seen through another.
func (s *Store) ThroughPeer(ctx context.Context, fp string) (Peer, error) {
	ps, err := s.ThroughPeers(ctx)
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

/* FarSeen records an answer from a panel seen through another: what it
 * said, and -- when it answered this panel itself -- where. */
func (s *Store) FarSeen(ctx context.Context, fp, address, facts string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO fleet_far (fingerprint, address, last_seen, facts, facts_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(fingerprint) DO UPDATE SET last_seen = excluded.last_seen, facts = excluded.facts,
			facts_at = excluded.facts_at,
			address = CASE WHEN excluded.address = '' THEN address ELSE excluded.address END`,
		fp, address, at.Unix(), facts, at.Unix())
	return err
}
