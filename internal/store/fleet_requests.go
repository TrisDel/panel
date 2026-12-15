package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

/* What one panel asks of another (1.180.0; design/appliances.md, decisions
 * 352-358; schema/0024_fleet_requests.sql). */

// FleetRequest is a request as this panel knows it.
type FleetRequest struct {
	ID        string    `json:"id"`
	Direction string    `json:"direction"` // "in": asked of this panel; "out": asked by it
	Peer      string    `json:"peer"`
	PeerName  string    `json:"peer_name"`
	Kind      string    `json:"kind"`
	Name      string    `json:"name,omitempty"`
	Address   string    `json:"address,omitempty"`
	MAC       string    `json:"mac,omitempty"`
	State     string    `json:"state"`
	Problem   string    `json:"problem,omitempty"`
	MadeBy    string    `json:"made_by,omitempty"`
	DecidedBy string    `json:"decided_by,omitempty"`
	MadeAt    time.Time `json:"made_at"`
	DecidedAt time.Time `json:"decided_at,omitempty"`
	Token     string    `json:"-"`
	Closed    bool      `json:"closed,omitempty"`
	// A share from the NAS (1.182.0, schema 0025).
	Write   bool   `json:"write,omitempty"`
	Account string `json:"account,omitempty"`
	Secret  string `json:"-"`
	Mount   string `json:"mount,omitempty"`
	// Backups to the NAS (1.183.0, schema 0026): the last one kept there, and what it held.
	LastAt time.Time `json:"last_at,omitempty"`
	Digest string    `json:"-"`
}

/* MarshalJSON leaves out the times not yet come: omitempty does not, for
 * a time, so a backup never sent read "the last 1 Jan 1" (1.183.1). */
func (r FleetRequest) MarshalJSON() ([]byte, error) {
	type plain FleetRequest
	at := func(t time.Time) *time.Time {
		if t.IsZero() {
			return nil
		}
		return &t
	}
	return json.Marshal(struct {
		plain
		DecidedAt *time.Time `json:"decided_at,omitempty"`
		LastAt    *time.Time `json:"last_at,omitempty"`
	}{plain(r), at(r.DecidedAt), at(r.LastAt)})
}

// The states of a request.
const (
	RequestWaiting  = "waiting"
	RequestApplying = "applying" // approved; the change waits to be kept
	RequestDone     = "done"
	RequestRefused  = "refused"
	RequestEnded    = "ended" // stopped being used by the panel that asked (1.182.0)
)

// PutFleetRequest records a request, or its new state.
func (s *Store) PutFleetRequest(ctx context.Context, r FleetRequest) error {
	if r.MadeAt.IsZero() {
		r.MadeAt = time.Now()
	}
	var decided, last int64
	if !r.DecidedAt.IsZero() {
		decided = r.DecidedAt.Unix()
	}
	if !r.LastAt.IsZero() {
		last = r.LastAt.Unix()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO fleet_requests (id, direction, peer, peer_name, kind, name, address, mac, state, problem,
			made_by, decided_by, made_at, decided_at, token, closed, write, account, secret, mount, last_at, digest)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id, direction) DO UPDATE SET peer_name = excluded.peer_name, name = excluded.name,
			address = excluded.address, mac = excluded.mac, state = excluded.state, problem = excluded.problem,
			decided_by = excluded.decided_by, decided_at = excluded.decided_at, token = excluded.token,
			closed = excluded.closed, write = excluded.write, account = excluded.account, secret = excluded.secret,
			mount = excluded.mount, last_at = excluded.last_at, digest = excluded.digest`,
		r.ID, r.Direction, r.Peer, r.PeerName, r.Kind, r.Name, r.Address, r.MAC, r.State, r.Problem,
		r.MadeBy, r.DecidedBy, r.MadeAt.Unix(), decided, r.Token, r.Closed, r.Write, r.Account, r.Secret, r.Mount, last, r.Digest)
	return err
}

// requestsKept is how many requests are listed, newest first.
const requestsKept = 50

// FleetRequests is the requests this panel knows, newest first.
func (s *Store) FleetRequests(ctx context.Context) ([]FleetRequest, error) {
	return s.fleetRequests(ctx, `ORDER BY made_at DESC, id LIMIT ?`, requestsKept)
}

// ErrNoRequest is a request this panel does not know.
var ErrNoRequest = errors.New("no such request")

// FleetRequest is one request, by its id and which way it went.
func (s *Store) FleetRequest(ctx context.Context, direction, id string) (FleetRequest, error) {
	rs, err := s.fleetRequests(ctx, `WHERE direction = ? AND id = ?`, direction, id)
	if err != nil {
		return FleetRequest{}, err
	}
	if len(rs) == 0 {
		return FleetRequest{}, ErrNoRequest
	}
	return rs[0], nil
}

func (s *Store) fleetRequests(ctx context.Context, tail string, args ...any) ([]FleetRequest, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, direction, peer, peer_name, kind, name, address, mac, state, problem,
		       made_by, decided_by, made_at, decided_at, token, closed, write, account, secret, mount, last_at, digest
		  FROM fleet_requests `+tail, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FleetRequest{}
	for rows.Next() {
		var r FleetRequest
		var made, decided, last int64
		if err := rows.Scan(&r.ID, &r.Direction, &r.Peer, &r.PeerName, &r.Kind, &r.Name, &r.Address, &r.MAC,
			&r.State, &r.Problem, &r.MadeBy, &r.DecidedBy, &made, &decided, &r.Token, &r.Closed,
			&r.Write, &r.Account, &r.Secret, &r.Mount, &last, &r.Digest); err != nil {
			return nil, err
		}
		if last > 0 {
			r.LastAt = time.Unix(last, 0).UTC()
		}
		r.MadeAt = time.Unix(made, 0).UTC()
		if decided > 0 {
			r.DecidedAt = time.Unix(decided, 0).UTC()
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

/* endRequestsOf ends what waits between this panel and one no longer
 * paired: asked of it or by it, it can be neither answered nor asked
 * after. One already approved is left to settle: its change was made. */
func (s *Store) endRequestsOf(ctx context.Context, fp string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE fleet_requests SET state = ?, problem = 'No longer paired.', decided_at = ?
		 WHERE peer = ? AND state = ?`, RequestRefused, now.Unix(), fp, RequestWaiting)
	return err
}
