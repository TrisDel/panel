package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"panel/internal/secret"
)

var (
	ErrBadCredentials = errors.New("store: bad credentials")
	ErrAccountLocked  = errors.New("store: account temporarily locked")
	ErrAccountOff     = errors.New("store: account disabled")
	ErrTOTPRequired   = errors.New("store: second factor required")
	ErrTOTPInvalid    = errors.New("store: second factor incorrect")
	// ErrTOTPUsed is a right code given again (1.153.0, decision 249).
	ErrTOTPUsed = errors.New("store: second factor code already used")
)

const (
	// MaxFailedLogins is how many wrong passwords are tolerated before the
	// account is locked out for LockoutWindow.
	MaxFailedLogins = 5
	LockoutWindow   = 15 * time.Minute
)

// dummyHash is verified when the username does not exist, so that a probe for
// valid usernames cannot distinguish the two cases by response time.
var dummyHash string

func init() {
	h, err := secret.NewHash("not-a-real-password-placeholder")
	if err == nil {
		dummyHash = h
	}
}

// Authenticate checks a username, password and (if enrolled) TOTP code.
//
// Every failure path costs roughly the same amount of work: an unknown username
// still runs a full password verification against a throwaway hash.
func (s *Store) Authenticate(ctx context.Context, username, password, totpCode string) (*User, error) {
	return s.AuthenticateFrom(ctx, username, password, totpCode, false)
}

/* AuthenticateFrom is Authenticate, saying whether the sign-in came from
 * outside, through the relay (1.153.0, decision 248). Failures from
 * outside are counted and locked apart from those at home: somebody on
 * the internet who fails five times locks the account for the internet
 * only, never for its owner at home -- and a success at home does not
 * reset what the internet has spent. */
func (s *Store) AuthenticateFrom(ctx context.Context, username, password, totpCode string, outside bool) (*User, error) {
	now := time.Now()

	u, err := s.userByName(ctx, username)
	if errors.Is(err, ErrNotFound) {
		_ = secret.CheckPass(password, dummyHash)
		return nil, ErrBadCredentials
	}
	if err != nil {
		return nil, err
	}

	if u.Disabled {
		_ = secret.CheckPass(password, dummyHash)
		return nil, ErrAccountOff
	}
	locked := u.LockedUntil != nil && u.LockedUntil.After(now)
	fail := func() { s.noteFailedLogin(ctx, u.ID, now) }
	if outside {
		locked = u.outsideLocked.After(now)
		fail = func() { s.noteFailedOutside(ctx, u.ID, now) }
	}
	if locked {
		_ = secret.CheckPass(password, dummyHash)
		return nil, ErrAccountLocked
	}

	if err := secret.CheckPass(password, u.pwHash); err != nil {
		fail()
		return nil, ErrBadCredentials
	}

	/* A second factor is needed from outside only, unless the account asks
	 * for it at home too (1.187.0, decision 376). */
	if u.TOTPEnabled && (outside || u.TOTPHomeAsk) {
		if totpCode == "" {
			return nil, ErrTOTPRequired
		}
		step, ok := secret.CheckTOTPStep(u.totpSecret, totpCode, now)
		if !ok {
			fail()
			s.sayTOTP(TOTPEvent{Username: u.Username, Wrong: true, Outside: outside, At: now})
			return nil, ErrTOTPInvalid
		}
		if !s.useTOTPStep(ctx, u.ID, step) {
			fail()
			s.sayTOTP(TOTPEvent{Username: u.Username, Wrong: true, Outside: outside, At: now})
			return nil, ErrTOTPUsed
		}
		s.sayTOTP(TOTPEvent{Username: u.Username, Step: step, Outside: outside, At: now})
	}

	if outside {
		_, _ = s.db.ExecContext(ctx,
			`UPDATE users SET outside_failed_logins = 0, outside_locked_until = 0 WHERE id = ?`, u.ID)
	} else {
		_, _ = s.db.ExecContext(ctx,
			`UPDATE users SET failed_logins = 0, locked_until = 0 WHERE id = ?`, u.ID)
	}

	// Opportunistic upgrade: a hash written by the development fallback is
	// replaced with the platform scheme on the next good login.
	if secret.NeedsRehash(u.pwHash) {
		_ = s.SetPassword(ctx, u.ID, password)
	}
	/* The share password (1.116.0): an account whose password was set
	 * before the panel kept it gets it now, as it signs in. */
	if u.ntHash != secret.NTHash(password) {
		_ = s.NoteSharePassword(ctx, u.ID, password)
	}

	full, err := s.GetUser(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	return full, nil
}

// noteFailedOutside is noteFailedLogin for sign-ins from outside: its own count and lock.
func (s *Store) noteFailedOutside(ctx context.Context, userID int64, now time.Time) {
	_, _ = s.db.ExecContext(ctx,
		`UPDATE users SET outside_failed_logins = outside_failed_logins + 1,
			outside_locked_until = CASE WHEN outside_failed_logins + 1 >= ? THEN ? ELSE 0 END WHERE id = ?`,
		MaxFailedLogins, now.Add(LockoutWindow).Unix(), userID)
}

/* noteFailedLogin counts one more failure, in the one statement (1.177.0):
 * a wrong code another panel tells of (decision 338) can arrive while a
 * sign-in here is counting its own, and read-then-write lost one of them. */
func (s *Store) noteFailedLogin(ctx context.Context, userID int64, now time.Time) {
	_, _ = s.db.ExecContext(ctx,
		`UPDATE users SET failed_logins = failed_logins + 1,
			locked_until = CASE WHEN failed_logins + 1 >= ? THEN ? ELSE 0 END WHERE id = ?`,
		MaxFailedLogins, now.Add(LockoutWindow).Unix(), userID)
}

// Session is a live login. Token and CSRF are returned once, at creation, and
// only their fingerprints are persisted.
type Session struct {
	Token      string    `json:"-"`
	CSRF       string    `json:"-"`
	TokenFP    string    `json:"id"`
	UserID     int64     `json:"user_id"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeen   time.Time `json:"last_seen"`
	ExpiresAt  time.Time `json:"expires_at"`
	RemoteAddr string    `json:"remote_addr"`
	UserAgent  string    `json:"user_agent"`
	// PhoneID is the phone the session was made for (1.130.0), 0 for a
	// browser's.
	PhoneID int64 `json:"phone_id,omitempty"`
	// SecondFactor: a second factor proved it (1.151.1, decision 244) --
	// from outside, through the relay, only such a session is let in.
	SecondFactor bool `json:"second_factor"`
}

// CreateSession issues a new session for a user.
func (s *Store) CreateSession(ctx context.Context, userID int64, ttl time.Duration, addr, ua string) (*Session, error) {
	return s.CreatePhoneSession(ctx, userID, 0, ttl, addr, ua)
}

// CreatePhoneSession issues a session made for a phone (1.130.0), which
// ends when the phone is revoked. phoneID 0 is a browser's session.
func (s *Store) CreatePhoneSession(ctx context.Context, userID, phoneID int64, ttl time.Duration, addr, ua string) (*Session, error) {
	token, err := secret.Token(32)
	if err != nil {
		return nil, err
	}
	csrf, err := secret.Token(32)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	sess := &Session{
		Token:      token,
		CSRF:       csrf,
		TokenFP:    secret.Fingerprint(token),
		UserID:     userID,
		CreatedAt:  now,
		LastSeen:   now,
		ExpiresAt:  now.Add(ttl),
		RemoteAddr: addr,
		UserAgent:  ua,
		PhoneID:    phoneID,
	}
	var phone any
	if phoneID != 0 {
		phone = phoneID
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO sessions (token_fp, csrf_token, user_id, created_at, last_seen, expires_at, remote_addr, user_agent, phone_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sess.TokenFP, csrf, userID,
		now.Unix(), now.Unix(), sess.ExpiresAt.Unix(), addr, ua, phone)
	if err != nil {
		return nil, err
	}
	return sess, nil
}

// LookupSession resolves a bearer token to its session and user, sliding the
// last_seen timestamp forward.
func (s *Store) LookupSession(ctx context.Context, token string) (*Session, *User, error) {
	fp := secret.Fingerprint(token)
	var (
		sess                       Session
		created, lastSeen, expires int64
		phone                      sql.NullInt64
		second                     int64
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT token_fp, csrf_token, user_id, created_at, last_seen, expires_at, remote_addr, user_agent, phone_id,
		        second_factor
		 FROM sessions WHERE token_fp = ?`, fp).
		Scan(&sess.TokenFP, &sess.CSRF, &sess.UserID, &created, &lastSeen, &expires,
			&sess.RemoteAddr, &sess.UserAgent, &phone, &second)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}

	sess.PhoneID = phone.Int64
	sess.SecondFactor = second == 1
	sess.CreatedAt = time.Unix(created, 0)
	sess.LastSeen = time.Unix(lastSeen, 0)
	sess.ExpiresAt = time.Unix(expires, 0)
	if time.Now().After(sess.ExpiresAt) {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_fp = ?`, fp)
		return nil, nil, ErrNotFound
	}

	u, err := s.GetUser(ctx, sess.UserID)
	if err != nil {
		return nil, nil, err
	}
	if u.Disabled {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_fp = ?`, fp)
		return nil, nil, ErrNotFound
	}

	if time.Since(sess.LastSeen) > time.Minute {
		_, _ = s.db.ExecContext(ctx, `UPDATE sessions SET last_seen = ? WHERE token_fp = ?`,
			time.Now().Unix(), fp)
	}
	return &sess, u, nil
}

// CheckCSRF compares a submitted CSRF token against the session's own token in
// constant time.
//
// Unlike the session bearer token this value is stored verbatim: it has to be
// handed back to the client on every page load, and on its own it grants
// nothing without the session cookie that accompanies it.
func (sess *Session) CheckCSRF(submitted string) bool {
	if submitted == "" || sess.CSRF == "" {
		return false
	}
	return secret.EqualConst(sess.CSRF, submitted)
}

/* ExtendSession moves when a session ends (1.177.0): later only, so two
 * requests at once cannot shorten it. */
func (s *Store) ExtendSession(ctx context.Context, tokenFP string, until time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET expires_at = ? WHERE token_fp = ? AND expires_at < ?`,
		until.Unix(), tokenFP, until.Unix())
	return err
}

func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_fp = ?`, secret.Fingerprint(token))
	return err
}

// PurgeExpiredSessions removes stale rows; called periodically by the API tier.
func (s *Store) PurgeExpiredSessions(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at < ?`, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

/* MarkSecondFactor records that a second factor proved a session
 * (1.151.1, decision 244). After the session is made, not in it: a
 * failure here leaves a session that works at home and is asked to sign
 * in again from outside -- the safe way round. */
func (s *Store) MarkSecondFactor(ctx context.Context, sess *Session) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET second_factor = 1 WHERE token_fp = ?`, sess.TokenFP)
	if err == nil {
		sess.SecondFactor = true
	}
	return err
}
