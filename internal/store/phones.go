package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"panel/internal/secret"
)

/* Phones (1.130.0; design/appliances.md, decisions 169-174).
 *
 * The mobile app signs in with an account once, and is paired by it: the
 * panel hands it a token of its own, shown that once, and keeps only the
 * token's fingerprint. Afterwards the app swaps the token for an ordinary
 * session (PhoneSession) whenever it needs one, so nothing past the door
 * knows a phone from a browser: the cookie, the CSRF token, the event
 * stream, the modules and another panel's pages all work as they do.
 *
 * A phone acts as its account: the account's grants, and nothing a
 * browser signed in to that account could not do. It stops working when
 * it is revoked, or when its account is disabled or deleted -- here, or on
 * a panel sharing accounts with this one, whose change arrives here.
 *
 * Not when a password changes. A password set on the other panel arrives
 * as a new hash, and from here an administrator's reset and a person's own
 * change look alike; a rule this panel could only keep for changes made on
 * it would be a rule nobody could rely on. An administrator who means a
 * phone to stop revokes it.
 */

// ErrTooManyPhones is returned once an account has MaxPhonesPerAccount.
var ErrTooManyPhones = errors.New("store: this account has as many phones as it may")

// MaxPhonesPerAccount bounds the list. A household has a handful; a
// client that pairs in a loop must not fill the database.
const MaxPhonesPerAccount = 20

// MaxPhoneName is the longest name kept, in characters.
const MaxPhoneName = 64

// Phone is a paired phone. The token itself is never kept.
type Phone struct {
	ID        int64     `json:"id"`
	UserID    int64     `json:"user_id"`
	Username  string    `json:"username"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	LastSeen  time.Time `json:"last_seen"`
	LastAddr  string    `json:"last_addr"`
	// SecondFactor: paired by a sign-in a second factor proved (1.151.1).
	SecondFactor bool `json:"second_factor"`
}

// CleanPhoneName is the name as kept: trimmed, one line, at most
// MaxPhoneName characters, "Phone" if nothing is left.
func CleanPhoneName(name string) string {
	name = strings.Join(strings.Fields(name), " ")
	if utf8.RuneCountInString(name) > MaxPhoneName {
		name = string([]rune(name)[:MaxPhoneName])
	}
	if name == "" {
		name = "Phone"
	}
	return name
}

// CreatePhone pairs a phone with an account and returns its token, once.
func (s *Store) CreatePhone(ctx context.Context, userID int64, name, addr string) (*Phone, string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback()

	/* Disabled meanwhile -- between signing in and this -- gets no phone
	 * (review, 1.130.3): disabling has removed its phones already, and one
	 * added now would come back with the account. In this transaction,
	 * which the database serialises against the one disabling it. */
	var disabled bool
	if err := tx.QueryRowContext(ctx, `SELECT disabled FROM users WHERE id = ?`, userID).Scan(&disabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", ErrNotFound
		}
		return nil, "", err
	}
	if disabled {
		return nil, "", ErrAccountOff
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM phones WHERE user_id = ?`, userID).Scan(&n); err != nil {
		return nil, "", err
	}
	if n >= MaxPhonesPerAccount {
		return nil, "", ErrTooManyPhones
	}
	token, err := secret.Token(32)
	if err != nil {
		return nil, "", err
	}
	now := time.Now()
	p := &Phone{UserID: userID, Name: CleanPhoneName(name), CreatedAt: now, LastSeen: now, LastAddr: addr}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO phones (user_id, name, token_fp, created_at, last_seen, last_addr) VALUES (?, ?, ?, ?, ?, ?)`,
		userID, p.Name, secret.Fingerprint(token), now.Unix(), now.Unix(), addr)
	if err != nil {
		return nil, "", err
	}
	if p.ID, err = res.LastInsertId(); err != nil {
		return nil, "", err
	}
	if err := tx.QueryRowContext(ctx, `SELECT username FROM users WHERE id = ?`, userID).Scan(&p.Username); err != nil {
		return nil, "", err
	}
	if err := tx.Commit(); err != nil {
		return nil, "", err
	}
	return p, token, nil
}

/* PhoneByToken finds the phone a token was given to, and its account.
 *
 * ErrNotFound for a token nobody holds, a revoked one, and one whose
 * account is disabled: the app is told the same thing for all three,
 * which is "pair again". */
func (s *Store) PhoneByToken(ctx context.Context, token string) (*Phone, *User, error) {
	if token == "" {
		return nil, nil, ErrNotFound
	}
	p, err := s.phoneWhere(ctx, `p.token_fp = ?`, secret.Fingerprint(token))
	if err != nil {
		return nil, nil, err
	}
	u, err := s.GetUser(ctx, p.UserID)
	if err != nil {
		return nil, nil, err
	}
	if u.Disabled {
		return nil, nil, ErrNotFound
	}
	return p, u, nil
}

// NotePhoneSeen records when and from where a phone last asked for a session.
func (s *Store) NotePhoneSeen(ctx context.Context, id int64, addr string) {
	_, _ = s.db.ExecContext(ctx, `UPDATE phones SET last_seen = ?, last_addr = ? WHERE id = ?`,
		time.Now().Unix(), addr, id)
}

// Phone reads one phone.
func (s *Store) Phone(ctx context.Context, id int64) (*Phone, error) {
	return s.phoneWhere(ctx, `p.id = ?`, id)
}

func (s *Store) phoneWhere(ctx context.Context, where string, arg any) (*Phone, error) {
	var (
		p                         Phone
		created, lastSeen, second int64
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT p.id, p.user_id, u.username, p.name, p.created_at, p.last_seen, p.last_addr, p.second_factor
		 FROM phones p JOIN users u ON u.id = p.user_id WHERE `+where, arg).
		Scan(&p.ID, &p.UserID, &p.Username, &p.Name, &created, &lastSeen, &p.LastAddr, &second)
	p.SecondFactor = second == 1
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.CreatedAt, p.LastSeen = time.Unix(created, 0), time.Unix(lastSeen, 0)
	return &p, nil
}

// Phones lists the paired phones, every account's when userID is 0.
func (s *Store) Phones(ctx context.Context, userID int64) ([]Phone, error) {
	q := `SELECT p.id, p.user_id, u.username, p.name, p.created_at, p.last_seen, p.last_addr
	      FROM phones p JOIN users u ON u.id = p.user_id`
	var args []any
	if userID != 0 {
		q += ` WHERE p.user_id = ?`
		args = append(args, userID)
	}
	rows, err := s.db.QueryContext(ctx, q+` ORDER BY u.username, p.created_at`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Phone{}
	for rows.Next() {
		var (
			p                 Phone
			created, lastSeen int64
		)
		if err := rows.Scan(&p.ID, &p.UserID, &p.Username, &p.Name, &created, &lastSeen, &p.LastAddr); err != nil {
			return nil, err
		}
		p.CreatedAt, p.LastSeen = time.Unix(created, 0), time.Unix(lastSeen, 0)
		out = append(out, p)
	}
	return out, rows.Err()
}

/* DeletePhone revokes a phone: its token, and every session made for it.
 *
 * The sessions explicitly, not only by the foreign key's cascade, so
 * revoking does not depend on how the database was opened. (Deleting an
 * account does rest on the cascade, as its sessions always have: the panel
 * opens the database with foreign keys on, and TestAPhoneEndsWithItsAccount
 * holds it to that.) */
func (s *Store) DeletePhone(ctx context.Context, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deletePhonesTx(ctx, tx, `id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// DeletePhonesOf revokes every phone of an account.
func (s *Store) DeletePhonesOf(ctx context.Context, userID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deletePhonesTx(ctx, tx, `user_id = ?`, userID); err != nil {
		return err
	}
	return tx.Commit()
}

func deletePhonesTx(ctx context.Context, tx *sql.Tx, where string, arg any) error {
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM sessions WHERE phone_id IN (SELECT id FROM phones WHERE `+where+`)`, arg); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM phones WHERE `+where, arg)
	if err != nil {
		return err
	}
	if where == `id = ?` {
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
	}
	return nil
}

// MarkPhoneSecondFactor records that the sign-in pairing a phone was proved by a second factor (1.151.1).
func (s *Store) MarkPhoneSecondFactor(ctx context.Context, p *Phone) error {
	_, err := s.db.ExecContext(ctx, `UPDATE phones SET second_factor = 1 WHERE id = ?`, p.ID)
	if err == nil {
		p.SecondFactor = true
	}
	return err
}

/* SetPhonePush keeps the address a phone's notifications go to (1.214.0):
 * its Expo push token, "" for none. Another phone holding the same token
 * -- the app paired again on the same phone -- gives it up: one phone, one
 * buzz. */
func (s *Store) SetPhonePush(ctx context.Context, id int64, token string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if token != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE phones SET push_token = '' WHERE push_token = ? AND id != ?`, token, id); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE phones SET push_token = ? WHERE id = ?`, token, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// PhonePush is a phone notifications can reach.
type PhonePush struct {
	ID    int64
	Name  string
	Token string
}

// PushPhones is an account's phones with an address for notifications.
func (s *Store) PushPhones(ctx context.Context, userID int64) ([]PhonePush, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, push_token FROM phones WHERE user_id = ? AND push_token != '' ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PhonePush
	for rows.Next() {
		var p PhonePush
		if err := rows.Scan(&p.ID, &p.Name, &p.Token); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ForgetPushToken clears a token Expo says no longer reaches a phone.
func (s *Store) ForgetPushToken(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE phones SET push_token = '' WHERE push_token = ?`, token)
	return err
}
