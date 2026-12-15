package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"panel/internal/secret"
)

/* Share-only accounts (1.119.0; decisions 112, 116): they open shares and
 * nothing else. Their names are panel accounts' kind of name, and never one
 * a panel account has: Samba knows both as nas-<name>. */

// ShareAccount is one, as the page lists it.
type ShareAccount struct {
	Name    string    `json:"name"`
	Note    string    `json:"note,omitempty"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
}

// MaxShareAccountName is the longest name: Samba's account is nas-<name>, 32 at most.
const MaxShareAccountName = 28

var (
	ErrShareAccountExists  = errors.New("there is already an account with that name")
	ErrShareAccountMissing = errors.New("there is no share-only account with that name")
)

func checkShareName(name string) error {
	if !usernameRE.MatchString(name) || len(name) > MaxShareAccountName {
		return fmt.Errorf("a name is lower-case letters, digits, - and _, starting with a letter, 2 to %d long: %q is not",
			MaxShareAccountName, name)
	}
	return nil
}

func checkSharePassword(pw string) error {
	if n := len([]rune(pw)); n < secret.MinPasswordRunes || n == 0 {
		return fmt.Errorf("%w: a password is needed", secret.ErrWeakPassword)
	}
	return nil
}

// ListShareAccounts are the share-only accounts, by name.
func (s *Store) ListShareAccounts(ctx context.Context) ([]ShareAccount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, note, created_at, updated_at FROM share_accounts ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ShareAccount{}
	for rows.Next() {
		var a ShareAccount
		var c, u int64
		if err := rows.Scan(&a.Name, &a.Note, &c, &u); err != nil {
			return nil, err
		}
		a.Created, a.Updated = time.Unix(c, 0).UTC(), time.Unix(u, 0).UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// ShareAccountLogins are their names and share passwords, for Samba.
func (s *Store) ShareAccountLogins(ctx context.Context) ([]ShareLogin, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, nt_hash FROM share_accounts ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ShareLogin{}
	for rows.Next() {
		var l ShareLogin
		if err := rows.Scan(&l.Username, &l.NTHash); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// ShareAccountExists says whether a share-only account has this name.
func (s *Store) ShareAccountExists(ctx context.Context, name string) bool {
	var n int
	s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM share_accounts WHERE name = ?`, name).Scan(&n)
	return n > 0
}

// AddShareAccount makes one; not with a name a panel account has.
func (s *Store) AddShareAccount(ctx context.Context, name, note, password string) error {
	name, note = strings.TrimSpace(name), strings.TrimSpace(note)
	if err := checkShareName(name); err != nil {
		return err
	}
	if len(note) > 80 {
		return errors.New("the description is 80 characters at most")
	}
	if err := checkSharePassword(password); err != nil {
		return err
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE username = ?`, name).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w: a panel account is called %s, and opens shares with its own password", ErrShareAccountExists, name)
	}
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, `INSERT INTO share_accounts (name, note, nt_hash, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		name, note, secret.NTHash(password), now, now)
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return ErrShareAccountExists
	}
	return err
}

/* PutShareAccountHash makes a share-only account with a password given as
 * its NT hash, or gives the one there that hash (1.182.0): for a panel that
 * asked the NAS for a share, whose password never leaves it. */
func (s *Store) PutShareAccountHash(ctx context.Context, name, note, ntHash string) error {
	if err := checkShareName(name); err != nil {
		return err
	}
	if !ntHashRE.MatchString(ntHash) {
		return errors.New("that is not an NT hash")
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE username = ?`, name).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return fmt.Errorf("%w: a panel account is called %s", ErrShareAccountExists, name)
	}
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO share_accounts (name, note, nt_hash, created_at, updated_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET nt_hash = excluded.nt_hash, updated_at = excluded.updated_at`,
		name, strings.TrimSpace(note), strings.ToUpper(ntHash), now, now)
	return err
}

var ntHashRE = regexp.MustCompile(`^[0-9A-Fa-f]{32}$`)

// SetShareAccountPassword gives one a new password.
func (s *Store) SetShareAccountPassword(ctx context.Context, name, password string) error {
	if err := checkSharePassword(password); err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE share_accounts SET nt_hash = ?, updated_at = ? WHERE name = ?`,
		secret.NTHash(password), time.Now().Unix(), name)
	return oneRow(res, err)
}

// SetShareAccountNote changes what it says it is for.
func (s *Store) SetShareAccountNote(ctx context.Context, name, note string) error {
	note = strings.TrimSpace(note)
	if len(note) > 80 {
		return errors.New("the description is 80 characters at most")
	}
	res, err := s.db.ExecContext(ctx, `UPDATE share_accounts SET note = ?, updated_at = ? WHERE name = ?`,
		note, time.Now().Unix(), name)
	return oneRow(res, err)
}

// DeleteShareAccount removes one.
func (s *Store) DeleteShareAccount(ctx context.Context, name string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM share_accounts WHERE name = ?`, name)
	return oneRow(res, err)
}

func oneRow(res interface{ RowsAffected() (int64, error) }, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrShareAccountMissing
	}
	return nil
}
