package store

import (
	"context"
	"strings"
	"time"
)

// Result values recorded in the audit trail.
const (
	ResultOK      = "ok"
	ResultDenied  = "denied"
	ResultError   = "error"
	ResultAttempt = "attempt"
)

// Tier names which process recorded the entry. The root broker keeps its own
// separate log; anything with tier "api" was written by panel-api.
const TierAPI = "api"

// AuditEntry is one immutable record.
type AuditEntry struct {
	ID         int64     `json:"id"`
	TS         time.Time `json:"ts"`
	Tier       string    `json:"tier"`
	Actor      string    `json:"actor"`
	ActorID    *int64    `json:"actor_id,omitempty"`
	Action     string    `json:"action"`
	Target     string    `json:"target,omitempty"`
	Result     string    `json:"result"`
	Detail     string    `json:"detail,omitempty"`
	RemoteAddr string    `json:"remote_addr,omitempty"`
	RequestID  string    `json:"request_id,omitempty"`
}

// Audit appends one record. It never returns an error to the caller's control
// flow decision: audit failure is logged by the caller but must not be a way to
// suppress an action's record by making the write fail.
func (s *Store) Audit(ctx context.Context, e AuditEntry) error {
	_, err := s.AuditID(ctx, e)
	return err
}

// AuditID appends one record and says its id, which the Activity card links to (1.120.0).
func (s *Store) AuditID(ctx context.Context, e AuditEntry) (int64, error) {
	if e.TS.IsZero() {
		e.TS = time.Now()
	}
	if e.Tier == "" {
		e.Tier = TierAPI
	}
	if e.Actor == "" {
		e.Actor = "-"
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO audit (ts, tier, actor, actor_id, action, target, result, detail, remote_addr, request_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.TS.Unix(), e.Tier, e.Actor, e.ActorID, e.Action, e.Target, e.Result,
		e.Detail, e.RemoteAddr, e.RequestID)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// AuditQuery filters a page of the trail.
type AuditQuery struct {
	Actor  string
	Action string
	Before int64 // id cursor; 0 means newest
	Limit  int

	/* Text matches any of actor, action, target or detail.
	 *
	 * The trail is append-only and only grows, so a page that cannot be
	 * searched becomes unusable by arithmetic rather than by design. The
	 * existing Actor and Action filters need somebody to know the exact
	 * value; this is for the ordinary case of remembering one word of
	 * what happened.
	 *
	 * Server-side, because the table outgrows the browser long before it
	 * outgrows SQLite -- filtering in the page would mean fetching
	 * everything in order to hide most of it.
	 */
	Text string
}

func (s *Store) ListAudit(ctx context.Context, q AuditQuery) ([]AuditEntry, error) {
	if q.Limit <= 0 || q.Limit > 500 {
		q.Limit = 100
	}
	sqlStr := `SELECT id, ts, tier, actor, actor_id, action, target, result, detail, remote_addr, request_id
	           FROM audit WHERE 1 = 1`
	args := []any{}
	if q.Actor != "" {
		sqlStr += ` AND actor = ?`
		args = append(args, q.Actor)
	}
	if q.Action != "" {
		sqlStr += ` AND action = ?`
		args = append(args, q.Action)
	}
	if q.Text != "" {
		/* LIKE with the wildcards in the ARGUMENT, not the SQL: the
		 * pattern is user input, and building it into the statement
		 * would be the one place this file stopped using placeholders.
		 *
		 * `%` and `_` in what somebody typed are escaped, or searching
		 * for "100%" would match everything. ESCAPE names the character
		 * that does it, since SQLite has no default. */
		like := "%" + escapeLike(q.Text) + "%"
		sqlStr += ` AND (actor LIKE ? ESCAPE '\' OR action LIKE ? ESCAPE '\'` +
			` OR target LIKE ? ESCAPE '\' OR detail LIKE ? ESCAPE '\')`
		args = append(args, like, like, like, like)
	}
	if q.Before > 0 {
		sqlStr += ` AND id < ?`
		args = append(args, q.Before)
	}
	sqlStr += ` ORDER BY id DESC LIMIT ?`
	args = append(args, q.Limit)

	rows, err := s.db.QueryContext(ctx, sqlStr, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		var ts int64
		if err := rows.Scan(&e.ID, &ts, &e.Tier, &e.Actor, &e.ActorID, &e.Action,
			&e.Target, &e.Result, &e.Detail, &e.RemoteAddr, &e.RequestID); err != nil {
			return nil, err
		}
		e.TS = time.Unix(ts, 0)
		out = append(out, e)
	}
	return out, rows.Err()
}

/* escapeLike neutralises the wildcards LIKE understands.
 *
 * Without it, searching for "100%" matches every row -- the % is a
 * wildcard, so the pattern becomes "%100%%" and means "anything". A
 * search box that silently ignores part of what was typed is worse than
 * one that finds nothing.
 */
func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}
