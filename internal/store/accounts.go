package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"panel/internal/rbac"
	"slices"
	"sort"
	"strings"
	"time"
)

/* Sharing accounts between paired panels (1.113.0; design/appliances.md,
 * decisions 81-88; schema/0013).
 *
 * # THE MODEL
 *
 * Every account and every role is one item, whole: the latest version of
 * it wins (decision 85). A version is when it was changed, to the
 * millisecond, and where (the panel's fingerprint), compared in that
 * order; a change made here is always later than the one it replaces,
 * whatever the clock says. Panels exchange their whole set -- a panel has
 * tens of accounts, not thousands -- and each keeps what is newer.
 *
 * Each item also carries the version it replaced ("base"). An item that
 * arrives newer than ours, but not built on ours, was made without having
 * seen ours: ours is dropped, and the merge says so, for the Activity page
 * (decision 85). One made after ours simply replaces it.
 *
 * A deletion is a tombstone with its own version (decision 84), so it
 * travels and an older copy elsewhere does not bring the account back. An
 * account made again later is newer than its tombstone.
 *
 * # WHAT IS NOT AN ITEM'S
 *
 * Failed sign-ins, lock-outs and sessions are each panel's (decision 83).
 * Of the preferences only Home's layout travels -- the "home" key of the
 * "core" scope -- which keeps the cards a panel does not have in its list
 * (the Home page does not drop them), so a layout carries each panel's
 * cards through the others.
 *
 * # WHAT IS REFUSED
 *
 * A change that would leave no enabled administrator here is not applied,
 * and said: the one guarantee every panel keeps, whatever arrives. The
 * next exchange offers it again.
 */

// Stamp is a version: when, in Unix milliseconds, and on which panel.
type Stamp struct {
	At int64  `json:"at"`
	By string `json:"by"`
}

// After says whether a is a later version than b.
func (a Stamp) After(b Stamp) bool {
	if a.At != b.At {
		return a.At > b.At
	}
	return a.By > b.By
}

// SharedAccount is an account as panels share it -- WITH ITS SECRETS: the
// password hash and the two-factor secret. Like BackupUser, only for the
// paired link and nothing else.
type SharedAccount struct {
	Username    string          `json:"username"`
	Deleted     bool            `json:"deleted,omitempty"`
	DisplayName string          `json:"display_name,omitempty"`
	PwHash      string          `json:"pw_hash,omitempty"`
	TOTPSecret  string          `json:"totp_secret,omitempty"`
	NTHash      string          `json:"nt_hash,omitempty"` // the share password (1.116.0)
	TOTPEnabled bool            `json:"totp_enabled,omitempty"`
	TOTPHomeAsk bool            `json:"totp_home_ask,omitempty"` // the code asked at home too (1.187.0)
	Disabled    bool            `json:"disabled,omitempty"`
	MustChange  bool            `json:"must_change,omitempty"`
	Roles       []string        `json:"roles,omitempty"`
	Home        json.RawMessage `json:"home,omitempty"`     // the "home" key of the core preferences
	SSHKeys     *[]string       `json:"ssh_keys,omitempty"` // nil: not known here
	Ver         Stamp           `json:"ver"`
	Base        Stamp           `json:"base"`
	Updated     int64           `json:"updated,omitempty"` // unix seconds, for the page only
}

// SharedRole is a role as panels share it (decision 83: custom ones too).
type SharedRole struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Builtin     bool     `json:"builtin,omitempty"`
	Grants      []string `json:"grants"`
	Ver         Stamp    `json:"ver"`
	Base        Stamp    `json:"base"`
}

// AccountSet is everything a panel shares.
type AccountSet struct {
	Accounts []SharedAccount `json:"accounts"`
	Roles    []SharedRole    `json:"roles"`
}

// Change is one thing a merge did, or did not do.
type Change struct {
	Kind string `json:"kind"` // "account" or "role"
	Name string `json:"name"`
	What string `json:"what"` // "made", "changed", "deleted"; or why it was refused
	By   string `json:"by"`   // the panel it was made on
	At   int64  `json:"at"`
}

// MergeResult is what a merge applied, what it replaced that had not been
// seen elsewhere, and what it refused.
type MergeResult struct {
	Applied []Change `json:"applied,omitempty"`
	Dropped []Change `json:"dropped,omitempty"` // ours, replaced by a change made without seeing it
	Refused []Change `json:"refused,omitempty"`
	// KeysChanged are accounts whose SSH keys arrived changed: the broker
	// is told (the caller's business).
	KeysChanged []string `json:"-"`
}

// SetOrigin says which panel this is: the "by" of changes made here.
func (s *Store) SetOrigin(fp string) {
	s.shareMu.Lock()
	s.origin = fp
	s.shareMu.Unlock()
}

// Origin is this panel's fingerprint, as SetOrigin said.
func (s *Store) Origin() string {
	s.shareMu.Lock()
	defer s.shareMu.Unlock()
	return s.origin
}

// OnAccountsChanged is called after any change to an account or a role.
func (s *Store) OnAccountsChanged(f func()) {
	s.shareMu.Lock()
	s.touched = f
	s.shareMu.Unlock()
}

func (s *Store) touch(err error) {
	if err != nil {
		return
	}
	s.shareMu.Lock()
	f := s.touched
	s.shareMu.Unlock()
	if f != nil {
		f()
	}
}

func (s *Store) commitTouched(tx *sql.Tx) error {
	err := tx.Commit()
	s.touch(err)
	return err
}

/* verSet is the SET clause for "this item was just changed here": the
 * version it had becomes its base, and the new one is now -- or, if the
 * clock is behind the version it had, one millisecond after it. */
const verSet = `base_at = ver_at, base_by = ver_by, ver_at = MAX(?, ver_at + 1), ver_by = ?`

func (s *Store) verArgs() []any { return []any{time.Now().UnixMilli(), s.Origin()} }

func (s *Store) bumpUserTx(ctx context.Context, tx *sql.Tx, id int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE users SET `+verSet+` WHERE id = ?`, append(s.verArgs(), id)...)
	return err
}

/* newVersionTx is a new account's version: now, and later than any
 * tombstone of the same name, which it replaces. */
func (s *Store) newVersionTx(ctx context.Context, tx *sql.Tx, username string) (Stamp, Stamp, error) {
	ver := Stamp{At: time.Now().UnixMilli(), By: s.Origin()}
	var base Stamp
	err := tx.QueryRowContext(ctx, `SELECT ver_at, ver_by FROM account_tombstones WHERE username = ?`,
		username).Scan(&base.At, &base.By)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ver, Stamp{}, nil
	case err != nil:
		return ver, base, err
	}
	if ver.At <= base.At {
		ver.At = base.At + 1
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM account_tombstones WHERE username = ?`, username)
	return ver, base, err
}

// buryTx leaves the tombstone of an account about to be deleted here.
func (s *Store) buryTx(ctx context.Context, tx *sql.Tx, id int64) error {
	now := s.verArgs()
	_, err := tx.ExecContext(ctx, `
		INSERT INTO account_tombstones (username, ver_at, ver_by, base_at, base_by)
		SELECT username, MAX(?, ver_at + 1), ?, ver_at, ver_by FROM users WHERE id = ?
		ON CONFLICT (username) DO UPDATE SET ver_at = excluded.ver_at, ver_by = excluded.ver_by,
			base_at = excluded.base_at, base_by = excluded.base_by`, now[0], now[1], id)
	return err
}

// SetSSHKeys records an administrator's SSH keys, as set here.
func (s *Store) SetSSHKeys(ctx context.Context, userID int64, keys []string) error {
	if keys == nil {
		keys = []string{}
	}
	b, _ := json.Marshal(keys)
	_, err := s.db.ExecContext(ctx, `UPDATE users SET ssh_keys = ?, `+verSet+` WHERE id = ?`,
		append(append([]any{string(b)}, s.verArgs()...), userID)...)
	s.touch(err)
	return err
}

/* NoteSSHKeys records keys read from the machine for an account whose
 * keys were never recorded (set before 1.113.0): not a change, so no new
 * version. */
func (s *Store) NoteSSHKeys(ctx context.Context, username string, keys []string) error {
	if keys == nil {
		keys = []string{}
	}
	b, _ := json.Marshal(keys)
	_, err := s.db.ExecContext(ctx, `UPDATE users SET ssh_keys = ? WHERE username = ? AND ssh_keys IS NULL`,
		string(b), username)
	return err
}

// SSHKeysUnknown lists the accounts whose keys were never recorded.
func (s *Store) SSHKeysUnknown(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT username FROM users WHERE ssh_keys IS NULL ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// homeOf is the "home" key of a core preferences body, or nil.
func homeOf(body string) json.RawMessage {
	var m map[string]json.RawMessage
	if body == "" || json.Unmarshal([]byte(body), &m) != nil {
		return nil
	}
	if h, ok := m["home"]; ok && string(h) != "null" {
		return h
	}
	return nil
}

// Accounts is this panel's set, to be shared.
func (s *Store) Accounts(ctx context.Context) (AccountSet, error) { return accountsFrom(ctx, s.db) }

type queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// column reads one column of strings.
func column(ctx context.Context, q queryer, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

/* accountsFrom reads the set through q: the database, or a transaction a
 * merge is making its changes in -- so it compares against what is there
 * when it writes, not what was there a moment before (review, 1.113.0). */
func accountsFrom(ctx context.Context, q queryer) (AccountSet, error) {
	out := AccountSet{Accounts: []SharedAccount{}, Roles: []SharedRole{}}
	rows, err := q.QueryContext(ctx, `
		SELECT u.id, u.username, u.display_name, u.pw_hash, u.totp_secret, u.totp_enabled,
		       u.disabled, u.must_change_pw, u.ssh_keys, u.ver_at, u.ver_by, u.base_at, u.base_by,
		       u.updated_at, COALESCE(p.body, ''), u.nt_hash, u.totp_home_ask
		  FROM users u LEFT JOIN user_prefs p ON p.user_id = u.id AND p.scope = 'core'
		 ORDER BY u.username`)
	if err != nil {
		return out, err
	}
	ids := map[string]int64{}
	for rows.Next() {
		var a SharedAccount
		var id int64
		var totp, dis, must, lan int
		var keys sql.NullString
		var prefs string
		if err := rows.Scan(&id, &a.Username, &a.DisplayName, &a.PwHash, &a.TOTPSecret, &totp, &dis, &must,
			&keys, &a.Ver.At, &a.Ver.By, &a.Base.At, &a.Base.By, &a.Updated, &prefs, &a.NTHash, &lan); err != nil {
			rows.Close()
			return out, err
		}
		a.TOTPEnabled, a.Disabled, a.MustChange = totp == 1, dis == 1, must == 1
		a.TOTPHomeAsk = lan == 1
		if keys.Valid {
			var k []string
			if json.Unmarshal([]byte(keys.String), &k) == nil {
				a.SSHKeys = &k
			}
		}
		a.Home = homeOf(prefs)
		ids[a.Username] = id
		out.Accounts = append(out.Accounts, a)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}
	for i := range out.Accounts {
		r, err := column(ctx, q, `SELECT r.name FROM user_roles ur JOIN roles r ON r.id = ur.role_id
			WHERE ur.user_id = ? ORDER BY r.name`, ids[out.Accounts[i].Username])
		if err != nil {
			return out, err
		}
		sort.Strings(r)
		out.Accounts[i].Roles = r
	}
	trows, err := q.QueryContext(ctx,
		`SELECT username, ver_at, ver_by, base_at, base_by FROM account_tombstones ORDER BY username`)
	if err != nil {
		return out, err
	}
	for trows.Next() {
		a := SharedAccount{Deleted: true}
		if err := trows.Scan(&a.Username, &a.Ver.At, &a.Ver.By, &a.Base.At, &a.Base.By); err != nil {
			trows.Close()
			return out, err
		}
		out.Accounts = append(out.Accounts, a)
	}
	trows.Close()
	if err := trows.Err(); err != nil {
		return out, err
	}
	rrows, err := q.QueryContext(ctx,
		`SELECT id, name, description, builtin, ver_at, ver_by, base_at, base_by FROM roles ORDER BY name`)
	if err != nil {
		return out, err
	}
	rids := map[string]int64{}
	for rrows.Next() {
		var r SharedRole
		var id int64
		var b int
		if err := rrows.Scan(&id, &r.Name, &r.Description, &b, &r.Ver.At, &r.Ver.By, &r.Base.At, &r.Base.By); err != nil {
			rrows.Close()
			return out, err
		}
		r.Builtin = b == 1
		rids[r.Name] = id
		out.Roles = append(out.Roles, r)
	}
	rrows.Close()
	if err := rrows.Err(); err != nil {
		return out, err
	}
	for i := range out.Roles {
		g, err := column(ctx, q, `SELECT pattern FROM role_grants WHERE role_id = ? ORDER BY pattern`,
			rids[out.Roles[i].Name])
		if err != nil {
			return out, err
		}
		out.Roles[i].Grants = g
	}
	return out, nil
}

/* MergeAccounts takes what another panel shares: every item newer than
 * ours replaces ours, each in a savepoint of its own, so one refused item
 * does not stop the rest. Roles first, since accounts name them. */
func (s *Store) MergeAccounts(ctx context.Context, in AccountSet) (MergeResult, error) {
	var res MergeResult
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()
	here, err := accountsFrom(ctx, tx)
	if err != nil {
		return res, err
	}
	accounts := map[string]SharedAccount{}
	for _, a := range here.Accounts {
		accounts[a.Username] = a
	}
	roles := map[string]SharedRole{}
	for _, r := range here.Roles {
		roles[r.Name] = r
	}
	/* A version from further ahead than any clock should be is refused:
	 * a panel whose clock is years ahead would win every change until
	 * time caught up (review, 1.113.0). */
	limit := time.Now().Add(maxAhead).UnixMilli()

	for _, r := range in.Roles {
		if !validRoleName(r.Name) {
			continue
		}
		mine, have := roles[r.Name]
		if have && !r.Ver.After(mine.Ver) {
			continue
		}
		if r.Base.At > limit {
			r.Base = Stamp{} // only for telling a drop: forgotten, not trusted
		}
		if r.Ver.At > limit {
			res.Refused = append(res.Refused, Change{Kind: "role", Name: r.Name, What: aheadWhat(r.Ver), By: r.Ver.By, At: r.Ver.At})
			continue
		}
		if have && sameRole(mine, r) {
			continue // the same, versioned differently: nothing to do
		}
		if err := s.item(ctx, tx, func() error { return applyRoleTx(ctx, tx, r) }); err != nil {
			res.Refused = append(res.Refused, Change{Kind: "role", Name: r.Name, What: err.Error(), By: r.Ver.By, At: r.Ver.At})
			continue
		}
		what := "changed"
		if !have {
			what = "made"
		}
		res.Applied = append(res.Applied, Change{Kind: "role", Name: r.Name, What: what, By: r.Ver.By, At: r.Ver.At})
		if have && mine.Ver.At > 0 && mine.Ver.After(r.Base) {
			res.Dropped = append(res.Dropped, Change{Kind: "role", Name: r.Name, What: "changed", By: mine.Ver.By, At: mine.Ver.At})
		}
	}
	for _, a := range in.Accounts {
		if !ValidUsername(a.Username) {
			continue
		}
		mine, have := accounts[a.Username]
		if have && !a.Ver.After(mine.Ver) {
			continue
		}
		if a.Base.At > limit {
			a.Base = Stamp{}
		}
		if a.Ver.At > limit {
			res.Refused = append(res.Refused, Change{Kind: "account", Name: a.Username, What: aheadWhat(a.Ver), By: a.Ver.By, At: a.Ver.At})
			continue
		}
		if !have && a.Deleted {
			// A deletion of an account never here: kept, so it travels on.
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO account_tombstones (username, ver_at, ver_by, base_at, base_by) VALUES (?, ?, ?, ?, ?)
				ON CONFLICT (username) DO NOTHING`, a.Username, a.Ver.At, a.Ver.By, a.Base.At, a.Base.By); err != nil {
				return res, err
			}
			continue
		}
		if have && sameAccount(mine, a, true) {
			// The same account, versioned differently: take the version,
			// so the two stop comparing as different.
			if _, err := tx.ExecContext(ctx, `UPDATE users SET ver_at = ?, ver_by = ?, base_at = ?, base_by = ? WHERE username = ?`,
				a.Ver.At, a.Ver.By, a.Base.At, a.Base.By, a.Username); err != nil {
				return res, err
			}
			continue
		}
		if err := s.item(ctx, tx, func() error { return applyAccountTx(ctx, tx, a) }); err != nil {
			res.Refused = append(res.Refused, Change{Kind: "account", Name: a.Username, What: err.Error(), By: a.Ver.By, At: a.Ver.At})
			continue
		}
		what := "changed"
		switch {
		case a.Deleted:
			what = "deleted"
		case !have || mine.Deleted:
			what = "made"
		}
		res.Applied = append(res.Applied, Change{Kind: "account", Name: a.Username, What: what, By: a.Ver.By, At: a.Ver.At})
		if have && mine.Ver.At > 0 && mine.Ver.After(a.Base) {
			w := "changed"
			if mine.Deleted {
				w = "deleted"
			}
			res.Dropped = append(res.Dropped, Change{Kind: "account", Name: a.Username, What: w, By: mine.Ver.By, At: mine.Ver.At})
		}
		/* Keys that arrived changed go to the machine -- but not "none"
		 * over keys this panel never read: that would empty an
		 * administrator's key file on a word that knows nothing of it
		 * (review, 1.113.0). */
		known := have && mine.SSHKeys != nil
		if !a.Deleted && a.SSHKeys != nil && !(known && slices.Equal(*mine.SSHKeys, *a.SSHKeys)) &&
			(known || len(*a.SSHKeys) > 0) {
			res.KeysChanged = append(res.KeysChanged, a.Username)
		}
	}
	if err := tx.Commit(); err != nil {
		return MergeResult{}, err
	}
	if len(res.Applied) > 0 {
		s.touch(nil) // passed on: one account list (decision 86)
	}
	return res, nil
}

/* item runs one item's change in a savepoint, and keeps it only if it
 * does not take this panel from having an enabled administrator to having
 * none. */
func (s *Store) item(ctx context.Context, tx *sql.Tx, f func() error) error {
	hadAdmin := adminKeptTx(ctx, tx)
	if _, err := tx.ExecContext(ctx, `SAVEPOINT item`); err != nil {
		return err
	}
	err := f()
	if err == nil && hadAdmin && !adminKeptTx(ctx, tx) {
		err = errors.New("it would leave no administrator here")
	}
	if err != nil {
		tx.ExecContext(ctx, `ROLLBACK TO item`)
		tx.ExecContext(ctx, `RELEASE item`)
		return err
	}
	_, err = tx.ExecContext(ctx, `RELEASE item`)
	return err
}

/* fullControlHeldTx says whether an enabled account holds "**" -- the
 * guarantee RemoveRoleGrants keeps for a change made here, kept for one
 * that arrives: a role that loses "**", or the last account holding it
 * disabled, deleted or moved to another role (review, 1.113.0). */
func fullControlHeldTx(ctx context.Context, tx *sql.Tx) bool {
	var n int
	err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM role_grants rg
		JOIN user_roles ur ON ur.role_id = rg.role_id
		JOIN users u ON u.id = ur.user_id
		WHERE rg.pattern = '**' AND u.disabled = 0`).Scan(&n)
	return err == nil && n > 0
}

/* adminKeptTx is both rules a change made here keeps: an enabled member
 * of the admin role (SetRoles, SetDisabled, DeleteUser), and "**" held
 * (RemoveRoleGrants). A change that arrives keeps both, or the panel is
 * left where nobody can be disabled or deleted (review, 1.113.0). */
func adminKeptTx(ctx context.Context, tx *sql.Tx) bool {
	return assertAdminRemainsTx(ctx, tx) == nil && fullControlHeldTx(ctx, tx)
}

// maxAhead is how far ahead of this panel's clock a version may be.
const maxAhead = 24 * time.Hour

func aheadWhat(v Stamp) string {
	return "it was made at " + time.UnixMilli(v.At).UTC().Format("2 Jan 2006, 15:04") +
		" UTC by that panel's clock, which is further ahead of this one's than a day"
}

func validRoleName(n string) bool { return usernameRE.MatchString(n) }

func applyRoleTx(ctx context.Context, tx *sql.Tx, r SharedRole) error {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM roles WHERE name = ?`, r.Name).Scan(&id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		res, err := tx.ExecContext(ctx, `INSERT INTO roles (name, description, builtin, ver_at, ver_by, base_at, base_by)
			VALUES (?, ?, 0, ?, ?, ?, ?)`, r.Name, r.Description, r.Ver.At, r.Ver.By, r.Base.At, r.Base.By)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		if _, err := tx.ExecContext(ctx, `UPDATE roles SET description = ?, ver_at = ?, ver_by = ?, base_at = ?, base_by = ?
			WHERE id = ?`, r.Description, r.Ver.At, r.Ver.By, r.Base.At, r.Base.By, id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM role_grants WHERE role_id = ?`, id); err != nil {
		return err
	}
	for _, g := range r.Grants {
		if !validGrant(g) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO role_grants (role_id, pattern) VALUES (?, ?)`, id, g); err != nil {
			return err
		}
	}
	return nil
}

func applyAccountTx(ctx context.Context, tx *sql.Tx, a SharedAccount) error {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE username = ?`, a.Username).Scan(&id)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if a.Deleted {
		if exists {
			for _, q := range []string{
				`DELETE FROM sessions WHERE user_id = ?`,
				`DELETE FROM user_roles WHERE user_id = ?`,
				`DELETE FROM user_prefs WHERE user_id = ?`,
				`DELETE FROM users WHERE id = ?`,
			} {
				if _, err := tx.ExecContext(ctx, q, id); err != nil {
					return err
				}
			}
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO account_tombstones (username, ver_at, ver_by, base_at, base_by) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (username) DO UPDATE SET ver_at = excluded.ver_at, ver_by = excluded.ver_by,
				base_at = excluded.base_at, base_by = excluded.base_by`,
			a.Username, a.Ver.At, a.Ver.By, a.Base.At, a.Base.By)
		return err
	}
	if a.PwHash == "" {
		return errors.New("it has no password")
	}
	var keys any // NULL: not known
	if a.SSHKeys != nil {
		b, _ := json.Marshal(*a.SSHKeys)
		keys = string(b)
	}
	now := time.Now().Unix()
	if exists {
		/* The share password goes with the password: what the other panel
		 * has, or none -- a panel that does not know it sends none, and
		 * the hash here may be of the password it has just replaced. */
		if _, err := tx.ExecContext(ctx, `UPDATE users SET display_name = ?, pw_hash = ?, nt_hash = ?, totp_secret = ?,
				totp_enabled = ?, totp_home_ask = ?, disabled = ?, must_change_pw = ?,
				ssh_keys = CASE WHEN ssh_keys IS NULL AND ? = '[]' THEN NULL ELSE COALESCE(?, ssh_keys) END, updated_at = ?,
				ver_at = ?, ver_by = ?, base_at = ?, base_by = ?
			WHERE id = ?`, a.DisplayName, a.PwHash, ntOf(a.NTHash), a.TOTPSecret, boolToInt(a.TOTPEnabled), boolToInt(a.TOTPHomeAsk),
			boolToInt(a.Disabled), boolToInt(a.MustChange), keys, keys, now, a.Ver.At, a.Ver.By, a.Base.At, a.Base.By, id); err != nil {
			return err
		}
	} else {
		res, err := tx.ExecContext(ctx, `INSERT INTO users (username, display_name, pw_hash, nt_hash, totp_secret,
				totp_enabled, totp_home_ask, disabled, must_change_pw, ssh_keys, created_at, updated_at, ver_at, ver_by, base_at, base_by)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, a.Username, a.DisplayName, a.PwHash, ntOf(a.NTHash), a.TOTPSecret,
			boolToInt(a.TOTPEnabled), boolToInt(a.TOTPHomeAsk), boolToInt(a.Disabled), boolToInt(a.MustChange), keys, now, now,
			a.Ver.At, a.Ver.By, a.Base.At, a.Base.By)
		if err != nil {
			return err
		}
		if id, err = res.LastInsertId(); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM account_tombstones WHERE username = ?`, a.Username); err != nil {
		return err
	}
	if a.Disabled {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, id); err != nil {
			return err
		}
		// Its phones, as when it is disabled here (1.130.0).
		if err := deletePhonesTx(ctx, tx, `user_id = ?`, id); err != nil {
			return err
		}
	}
	/* Its roles, every one. Roles travel first; one missing here was
	 * refused, and the account is refused with it -- offered again at the
	 * next exchange -- rather than taken without it and passed on so
	 * (review, 1.113.0: it lost the role everywhere). */
	if _, err := tx.ExecContext(ctx, `DELETE FROM user_roles WHERE user_id = ?`, id); err != nil {
		return err
	}
	for _, r := range a.Roles {
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO user_roles (user_id, role_id)
			SELECT ?, id FROM roles WHERE name = ?`, id, r)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			var there int
			tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM roles WHERE name = ?`, r).Scan(&there)
			if there == 0 {
				return fmt.Errorf("its role %s is not on this panel", r)
			}
		}
	}
	return setHomeTx(ctx, tx, id, a.Home)
}

/* setHomeTx puts a layout into the "home" key of an account's core
 * preferences, keeping the rest of them (they are this panel's). */
func setHomeTx(ctx context.Context, tx *sql.Tx, id int64, home json.RawMessage) error {
	var body string
	err := tx.QueryRowContext(ctx, `SELECT body FROM user_prefs WHERE user_id = ? AND scope = 'core'`, id).Scan(&body)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	m := map[string]json.RawMessage{}
	if body != "" {
		json.Unmarshal([]byte(body), &m)
	}
	if home == nil {
		if _, ok := m["home"]; !ok {
			return nil
		}
		delete(m, "home")
	} else {
		if !json.Valid(home) || len(home) > MaxPrefBytes {
			return nil
		}
		m["home"] = home
	}
	b, _ := json.Marshal(m)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO user_prefs (user_id, scope, body, updated_at) VALUES (?, 'core', ?, ?)
		ON CONFLICT (user_id, scope) DO UPDATE SET body = excluded.body, updated_at = excluded.updated_at`,
		id, string(b), time.Now().Unix())
	return err
}

// validGrant is a permission as a change made here would take it, and no
// longer or stranger than one ever is.
func validGrant(g string) bool {
	return rbac.Valid(g) && len(g) < 200 && !strings.ContainsAny(g, " \t\r\n")
}

// sameRole says whether two roles are the same but for their versions.
func sameRole(a, b SharedRole) bool {
	return a.Description == b.Description && slices.Equal(sortedCopy(a.Grants), sortedCopy(b.Grants))
}

/* sameAccount says whether two accounts are the same but for their
 * versions. withHome: the Home layout counts too -- not when asking
 * whether two panels' accounts clash, which is about who can sign in and
 * with what. */
func sameAccount(a, b SharedAccount, withHome bool) bool {
	if a.Deleted || b.Deleted {
		return a.Deleted == b.Deleted
	}
	keysSame := (a.SSHKeys == nil && b.SSHKeys == nil) ||
		(a.SSHKeys != nil && b.SSHKeys != nil && slices.Equal(*a.SSHKeys, *b.SSHKeys))
	same := a.DisplayName == b.DisplayName && a.PwHash == b.PwHash && a.TOTPSecret == b.TOTPSecret &&
		a.TOTPEnabled == b.TOTPEnabled && a.TOTPHomeAsk == b.TOTPHomeAsk && a.Disabled == b.Disabled && a.MustChange == b.MustChange &&
		slices.Equal(sortedCopy(a.Roles), sortedCopy(b.Roles)) && keysSame
	if withHome {
		/* And the share password: not when asking whether two panels'
		 * accounts clash -- one may simply not have it yet. */
		same = same && jsonEqual(a.Home, b.Home) && a.NTHash == b.NTHash
	}
	return same
}

func jsonEqual(a, b json.RawMessage) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	xa, _ := json.Marshal(x)
	ya, _ := json.Marshal(y)
	return bytes.Equal(xa, ya)
}

func sortedCopy(v []string) []string {
	c := slices.Clone(v)
	sort.Strings(c)
	return c
}

// Clash is an account or role both panels have, and that differs
// (decision 82): the person chooses whose to keep.
type Clash struct {
	Kind  string         `json:"kind"`
	Name  string         `json:"name"`
	Here  map[string]any `json:"here"`
	There map[string]any `json:"there"`
}

/* Clashes lists what differs between two panels' sets before they first
 * share (decision 82). Deleted accounts do not clash -- a deletion is not
 * something one panel has -- and nor do the built-in roles that neither
 * panel has changed: their permissions come with each panel's version. */
func Clashes(here, there AccountSet) []Clash {
	out := []Clash{}
	theirs := map[string]SharedRole{}
	for _, r := range there.Roles {
		theirs[r.Name] = r
	}
	for _, r := range here.Roles {
		t, ok := theirs[r.Name]
		if !ok || sameRole(r, t) || (r.Builtin && t.Builtin && r.Ver.At == 0 && t.Ver.At == 0) {
			continue
		}
		out = append(out, Clash{Kind: "role", Name: r.Name,
			Here: roleSummary(r), There: roleSummary(t)})
	}
	accts := map[string]SharedAccount{}
	for _, a := range there.Accounts {
		accts[a.Username] = a
	}
	for _, a := range here.Accounts {
		t, ok := accts[a.Username]
		/* Deleted on one and there on the other clashes too: the
		 * deletion would otherwise win on its version alone, and take an
		 * account the other panel has (review, 1.113.0). */
		if !ok || (a.Deleted && t.Deleted) || sameAccount(a, t, false) {
			continue
		}
		out = append(out, Clash{Kind: "account", Name: a.Username,
			Here: accountSummary(a), There: accountSummary(t)})
	}
	return out
}

func roleSummary(r SharedRole) map[string]any {
	return map[string]any{"description": r.Description, "grants": r.Grants}
}

// accountSummary is what the page shows of an account to choose by: never
// its secrets.
func accountSummary(a SharedAccount) map[string]any {
	if a.Deleted {
		return map[string]any{"deleted": true, "updated": time.UnixMilli(a.Ver.At).UTC()}
	}
	m := map[string]any{"display_name": a.DisplayName, "roles": a.Roles, "two_factor": a.TOTPEnabled,
		"disabled": a.Disabled}
	if a.SSHKeys != nil {
		m["ssh_keys"] = len(*a.SSHKeys)
	}
	if a.Updated > 0 {
		m["updated"] = time.Unix(a.Updated, 0).UTC()
	}
	return m
}

/* stampOf is an item's version in a set, and whether the set has it. */
func stampOf(set AccountSet, kind, name string) (Stamp, bool) {
	if kind == "role" {
		for _, r := range set.Roles {
			if r.Name == name {
				return r.Ver, true
			}
		}
		return Stamp{}, false
	}
	for _, a := range set.Accounts {
		if a.Username == name {
			return a.Ver, true
		}
	}
	return Stamp{}, false
}

/* chosenStamp is the version of a choice made at the first share: now,
 * and later than both panels' versions of the item, so it wins on both
 * whatever their clocks say (review, 1.113.0). */
func (s *Store) chosenStamp(vs ...Stamp) Stamp {
	now := time.Now().UnixMilli()
	at := now
	for _, v := range vs {
		if v.At >= at {
			at = v.At + 1
		}
	}
	// Never so far ahead that the other panels refuse it.
	if cap := now + (maxAhead / 2).Milliseconds(); at > cap {
		at = cap
	}
	return Stamp{At: at, By: s.Origin()}
}

/* HealClock brings this panel's own versions back from a clock that was
 * ahead -- a Pi that started before its time was set, say. Left alone,
 * such a version is refused everywhere and newer than every change made
 * anywhere else, and the item never agrees again (review, 1.113.0). The
 * change keeps its content: it is only dated now. */
func (s *Store) HealClock(ctx context.Context) (int64, error) {
	now := time.Now()
	limit := now.Add(maxAhead).UnixMilli()
	var n int64
	for _, t := range []string{"users", "roles", "account_tombstones"} {
		res, err := s.db.ExecContext(ctx, `UPDATE `+t+` SET ver_at = ? WHERE ver_by = ? AND ver_at > ?`,
			now.UnixMilli(), s.Origin(), limit)
		if err != nil {
			return n, err
		}
		// And a replaced version from then: only for telling a drop.
		if _, err := s.db.ExecContext(ctx, `UPDATE `+t+` SET base_at = 0, base_by = '' WHERE base_at > ?`, limit); err != nil {
			return n, err
		}
		k, _ := res.RowsAffected()
		n += k
	}
	if n > 0 {
		s.touch(nil)
	}
	return n, nil
}

// KeepTheirs takes the other panel's version of an item -- an account or
// role, or an account's deletion -- as a change made here now: it then
// wins everywhere (decision 82).
func (s *Store) KeepTheirs(ctx context.Context, there AccountSet, kind, name string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	here, err := accountsFrom(ctx, tx)
	if err != nil {
		return err
	}
	ours, _ := stampOf(here, kind, name)
	theirs, ok := stampOf(there, kind, name)
	if !ok {
		return fmt.Errorf("the other panel has no %s %q", kind, name)
	}
	now := s.chosenStamp(ours, theirs)
	switch kind {
	case "role":
		for _, r := range there.Roles {
			if r.Name == name {
				r.Base, r.Ver = ours, now
				if err := s.item(ctx, tx, func() error { return applyRoleTx(ctx, tx, r) }); err != nil {
					return fmt.Errorf("the role %s: %w", name, err)
				}
			}
		}
	default:
		for _, a := range there.Accounts {
			if a.Username == name {
				a.Base, a.Ver = ours, now
				if err := s.item(ctx, tx, func() error { return applyAccountTx(ctx, tx, a) }); err != nil {
					return fmt.Errorf("%s: %w", name, err)
				}
			}
		}
	}
	return s.commitTouched(tx)
}

// KeepOurs makes this panel's version of an item -- or its deletion --
// later than both panels' (decision 82).
func (s *Store) KeepOurs(ctx context.Context, there AccountSet, kind, name string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	here, err := accountsFrom(ctx, tx)
	if err != nil {
		return err
	}
	ours, ok := stampOf(here, kind, name)
	if !ok {
		return fmt.Errorf("this panel has no %s %q", kind, name)
	}
	theirs, _ := stampOf(there, kind, name)
	now := s.chosenStamp(ours, theirs)
	q := `UPDATE users SET base_at = ver_at, base_by = ver_by, ver_at = ?, ver_by = ? WHERE username = ?`
	switch {
	case kind == "role":
		q = `UPDATE roles SET base_at = ver_at, base_by = ver_by, ver_at = ?, ver_by = ? WHERE name = ?`
	default:
		for _, a := range here.Accounts {
			if a.Username == name && a.Deleted {
				q = `UPDATE account_tombstones SET base_at = ver_at, base_by = ver_by, ver_at = ?, ver_by = ? WHERE username = ?`
			}
		}
	}
	if _, err := tx.ExecContext(ctx, q, now.At, now.By, name); err != nil {
		return err
	}
	return s.commitTouched(tx)
}

// PeerShare is how a pairing shares: "see" or "accounts" (decision 81).
func (s *Store) SetPeerShare(ctx context.Context, fp, share string) error {
	if share != "see" && share != "accounts" {
		return fmt.Errorf("store: %q is not a way to share", share)
	}
	res, err := s.db.ExecContext(ctx, `UPDATE fleet_peers SET share = ? WHERE fingerprint = ?`, share, fp)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoPeer
	}
	return nil
}
