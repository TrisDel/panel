package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"panel/internal/rbac"
	"panel/internal/secret"
)

var (
	ErrNotFound  = errors.New("store: not found")
	ErrDuplicate = errors.New("store: already exists")
	ErrLastAdmin = errors.New("store: refusing to leave the panel without an admin")
)

var usernameRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{1,31}$`)

type User struct {
	ID          int64  `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	TOTPEnabled bool   `json:"totp_enabled"`
	// TOTPHomeAsk: the code is asked at home too; otherwise only from outside (1.187.0, decision 376).
	TOTPHomeAsk bool       `json:"totp_home_ask"`
	Disabled    bool       `json:"disabled"`
	LockedUntil *time.Time `json:"locked_until,omitempty"`
	// MustChangePassword: see schema/0009 (1.92.2).
	MustChangePassword bool `json:"must_change_password"`
	// SharePassword: it has the NT hash shares sign in with (1.116.0).
	SharePassword bool      `json:"share_password"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
	Roles         []string  `json:"roles"`
}

type userRow struct {
	User
	pwHash      string
	totpSecret  string
	ntHash      string
	failedLogin int
	// From outside, counted apart (1.153.0, decision 248).
	outsideFailed int
	outsideLocked time.Time
	// The step of the last code accepted (decision 249).
	totpLastStep int64
}

func ValidUsername(s string) bool { return usernameRE.MatchString(s) }

// CreateUser inserts a user and attaches roles. Password is hashed with the
// platform scheme before it reaches the database.
func (s *Store) CreateUser(ctx context.Context, username, display, password string, roles []string) (int64, error) {
	if !ValidUsername(username) {
		return 0, fmt.Errorf("store: %q is not a valid username", username)
	}
	hash, err := secret.NewHash(password)
	if err != nil {
		return 0, err
	}
	nt := secret.NTHash(password)
	now := time.Now().Unix()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	ver, base, err := s.newVersionTx(ctx, tx, username)
	if err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO users (username, display_name, pw_hash, nt_hash, created_at, updated_at,
		                    ver_at, ver_by, base_at, base_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, username, display, hash, nt, now, now,
		ver.At, ver.By, base.At, base.By)
	if err != nil {
		if isUnique(err) {
			return 0, ErrDuplicate
		}
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := setRolesTx(ctx, tx, id, roles); err != nil {
		return 0, err
	}
	return id, s.commitTouched(tx)
}

func setRolesTx(ctx context.Context, tx *sql.Tx, userID int64, roles []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM user_roles WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, r := range roles {
		var roleID int64
		err := tx.QueryRowContext(ctx, `SELECT id FROM roles WHERE name = ?`, r).Scan(&roleID)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("store: no such role %q", r)
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO user_roles (user_id, role_id) VALUES (?, ?)`, userID, roleID); err != nil {
			return err
		}
	}
	return nil
}

// SetRoles replaces a user's role set, refusing to remove the last admin.
func (s *Store) SetRoles(ctx context.Context, userID int64, roles []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := setRolesTx(ctx, tx, userID, roles); err != nil {
		return err
	}
	if err := assertAdminRemainsTx(ctx, tx); err != nil {
		return err
	}
	if err := s.bumpUserTx(ctx, tx, userID); err != nil {
		return err
	}
	return s.commitTouched(tx)
}

func assertAdminRemainsTx(ctx context.Context, tx *sql.Tx) error {
	var n int
	err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM user_roles ur
		JOIN roles r ON r.id = ur.role_id
		JOIN users u ON u.id = ur.user_id
		WHERE r.name = 'admin' AND u.disabled = 0`).Scan(&n)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrLastAdmin
	}
	return nil
}

const userSelect = `
	SELECT u.id, u.username, u.display_name, u.pw_hash, u.totp_secret, u.totp_enabled,
	       u.disabled, u.failed_logins, u.locked_until, u.created_at, u.updated_at,
	       u.must_change_pw, u.nt_hash, u.outside_failed_logins, u.outside_locked_until, u.totp_last_step,
	       u.totp_home_ask
	FROM users u`

func scanUser(sc interface{ Scan(...any) error }) (*userRow, error) {
	var u userRow
	var totpEnabled, disabled, locked, created, updated, mustChange, outsideLocked, homeAsk int64
	err := sc.Scan(&u.ID, &u.Username, &u.DisplayName, &u.pwHash, &u.totpSecret,
		&totpEnabled, &disabled, &u.failedLogin, &locked, &created, &updated, &mustChange, &u.ntHash,
		&u.outsideFailed, &outsideLocked, &u.totpLastStep, &homeAsk)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	u.TOTPEnabled = totpEnabled == 1
	u.TOTPHomeAsk = homeAsk == 1
	u.Disabled = disabled == 1
	u.MustChangePassword = mustChange == 1
	u.SharePassword = u.ntHash != ""
	if locked > 0 {
		t := time.Unix(locked, 0)
		u.LockedUntil = &t
	}
	if outsideLocked > 0 {
		u.outsideLocked = time.Unix(outsideLocked, 0)
	}
	u.CreatedAt = time.Unix(created, 0)
	u.UpdatedAt = time.Unix(updated, 0)
	return &u, nil
}

func (s *Store) userByName(ctx context.Context, username string) (*userRow, error) {
	row := s.db.QueryRowContext(ctx, userSelect+` WHERE u.username = ?`, username)
	return scanUser(row)
}

// GetUserByUsername is one user by name (1.214.0: whose phones a notification goes to).
func (s *Store) GetUserByUsername(ctx context.Context, username string) (*User, error) {
	r, err := s.userByName(ctx, username)
	if err != nil {
		return nil, err
	}
	u := r.User
	return &u, nil
}

// GetUser returns one user with roles resolved.
func (s *Store) GetUser(ctx context.Context, id int64) (*User, error) {
	row := s.db.QueryRowContext(ctx, userSelect+` WHERE u.id = ?`, id)
	u, err := scanUser(row)
	if err != nil {
		return nil, err
	}
	if u.Roles, err = s.rolesOf(ctx, u.ID); err != nil {
		return nil, err
	}
	return &u.User, nil
}

// ListUsers returns every account, oldest first.
func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, userSelect+` ORDER BY u.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u.User)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Roles, err = s.rolesOf(ctx, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) rolesOf(ctx context.Context, userID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT r.name FROM roles r JOIN user_roles ur ON ur.role_id = r.id
		 WHERE ur.user_id = ? ORDER BY r.name`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// GrantsOf resolves every permission pattern a user holds via their roles.
func (s *Store) GrantsOf(ctx context.Context, userID int64) (*rbac.Set, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT rg.pattern FROM role_grants rg
		 JOIN user_roles ur ON ur.role_id = rg.role_id
		 WHERE ur.user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var g []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		g = append(g, p)
	}
	return rbac.New(g), rows.Err()
}

// SetPassword rehashes and stores a new password, clearing any lockout.
func (s *Store) SetPassword(ctx context.Context, userID int64, password string) error {
	hash, err := secret.NewHash(password)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`UPDATE users SET pw_hash = ?, nt_hash = ?, failed_logins = 0, locked_until = 0, outside_failed_logins = 0, outside_locked_until = 0,
		                  must_change_pw = 0, updated_at = ?, `+verSet+`
		 WHERE id = ?`, append(append([]any{hash, secret.NTHash(password), time.Now().Unix()}, s.verArgs()...), userID)...)
	s.touch(err)
	return err
}

/* PublishedPassword is the panel password the live image sets and prints
 * on its console, and this repository publishes. An account still using
 * it must choose another (1.92.2). */
const PublishedPassword = "panel"

/* FlagPasswords marks every account whose password is one of candidates
 * as having to change it, and returns their usernames (1.92.2).
 *
 * Checked by verifying each candidate against each account's hash, so it
 * costs one key derivation per account per candidate -- a fraction of a
 * second each, for the handful of accounts a panel has. A flag already
 * set is left set: this never clears one.
 */
func (s *Store) FlagPasswords(ctx context.Context, candidates []string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, userSelect+` ORDER BY u.id`)
	if err != nil {
		return nil, err
	}
	type hit struct {
		id   int64
		name string
	}
	var hits []hit
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		if u.MustChangePassword {
			continue
		}
		for _, c := range candidates {
			if c != "" && secret.CheckPass(c, u.pwHash) == nil {
				hits = append(hits, hit{u.ID, u.Username})
				break
			}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var names []string
	for _, h := range hits {
		if _, err := s.db.ExecContext(ctx,
			`UPDATE users SET must_change_pw = 1, updated_at = ?, `+verSet+` WHERE id = ?`,
			append(append([]any{time.Now().Unix()}, s.verArgs()...), h.id)...); err != nil {
			return names, err
		}
		names = append(names, h.name)
	}
	if len(names) > 0 {
		s.touch(nil)
	}
	return names, nil
}

/* SetDisplayName changes the name shown beside an account.
 *
 * The username is not changeable and this is: a person's name changes, or was
 * mistyped, and neither is a reason to delete the account and lose what the
 * audit trail has recorded against it. The username stays because it is what
 * every audit entry names.
 */
// SetTOTPHomeAsk sets whether the account's code is asked at home too (1.187.0, decision 376).
func (s *Store) SetTOTPHomeAsk(ctx context.Context, userID int64, ask bool) error {
	v := 0
	if ask {
		v = 1
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE users SET totp_home_ask = ?, updated_at = ?, `+verSet+` WHERE id = ?`,
		append(append([]any{v, time.Now().Unix()}, s.verArgs()...), userID)...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) SetDisplayName(ctx context.Context, userID int64, name string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE users SET display_name = ?, updated_at = ?, `+verSet+` WHERE id = ?`,
		append(append([]any{strings.TrimSpace(name), time.Now().Unix()}, s.verArgs()...), userID)...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	s.touch(nil)
	return nil
}

// SetDisabled enables or disables an account.
func (s *Store) SetDisabled(ctx context.Context, userID int64, disabled bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	v := 0
	if disabled {
		v = 1
	}
	if _, err := tx.ExecContext(ctx, `UPDATE users SET disabled = ?, updated_at = ?, `+verSet+` WHERE id = ?`,
		append(append([]any{v, time.Now().Unix()}, s.verArgs()...), userID)...); err != nil {
		return err
	}
	if disabled {
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE user_id = ?`, userID); err != nil {
			return err
		}
		/* And its phones (1.130.0): enabling the account again does not
		 * bring back a phone somebody may have had while it was off. */
		if err := deletePhonesTx(ctx, tx, `user_id = ?`, userID); err != nil {
			return err
		}
		if err := assertAdminRemainsTx(ctx, tx); err != nil {
			return err
		}
	}
	return s.commitTouched(tx)
}

// DeleteUser removes an account, refusing to remove the last enabled admin.
func (s *Store) DeleteUser(ctx context.Context, userID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// A tombstone, so the deletion travels (decision 84).
	if err := s.buryTx(ctx, tx, userID); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if err := assertAdminRemainsTx(ctx, tx); err != nil {
		return err
	}
	return s.commitTouched(tx)
}

// EnrolTOTP stores a secret and marks the second factor active.
func (s *Store) EnrolTOTP(ctx context.Context, userID int64, totpSecret string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE users SET totp_secret = ?, totp_enabled = 1, totp_last_step = 0, updated_at = ?, `+verSet+` WHERE id = ?`,
		append(append([]any{totpSecret, time.Now().Unix()}, s.verArgs()...), userID)...)
	s.touch(err)
	return err
}

/* RemoveTOTP takes an account's second factor away (1.152.0, decision
 * 246: a lost phone, by an administrator, or by its owner with a code).
 * What it proved goes with it: its sessions and phones no longer count as
 * proved by a second factor, so from outside they are asked again. */
func (s *Store) RemoveTOTP(ctx context.Context, userID int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE users SET totp_secret = '', totp_enabled = 0, totp_last_step = 0, updated_at = ?, `+verSet+` WHERE id = ?`,
		append(append([]any{time.Now().Unix()}, s.verArgs()...), userID)...)
	s.touch(err)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE sessions SET second_factor = 0 WHERE user_id = ?`, userID); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE phones SET second_factor = 0 WHERE user_id = ?`, userID)
	return err
}

// CheckUserTOTP says code is right now for an account's second factor; false if it has none.
func (s *Store) CheckUserTOTP(ctx context.Context, userID int64, code string) bool {
	u, err := scanUser(s.db.QueryRowContext(ctx, userSelect+` WHERE u.id = ?`, userID))
	if err != nil || !u.TOTPEnabled || u.totpSecret == "" {
		return false
	}
	step, ok := secret.CheckTOTPStep(u.totpSecret, code, time.Now())
	if !ok || !s.useTOTPStep(ctx, userID, step) {
		return false
	}
	s.sayTOTP(TOTPEvent{Username: u.Username, Step: step, At: time.Now()})
	return true
}

/* useTOTPStep takes a code's step as used (1.153.0, decision 249): true
 * if it is later than the last one taken, so a code -- seen over a
 * shoulder, or given to a page that was not this one -- works once. In
 * the one statement, so two at once cannot both have it. */
func (s *Store) useTOTPStep(ctx context.Context, userID, step int64) bool {
	res, err := s.db.ExecContext(ctx,
		`UPDATE users SET totp_last_step = ? WHERE id = ? AND totp_last_step < ?`, step, userID, step)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n == 1
}

// NoteTOTPStep takes the step of the code that confirmed a key as used: it set it up, and is not good again.
func (s *Store) NoteTOTPStep(ctx context.Context, userID, step int64) {
	s.useTOTPStep(ctx, userID, step)
}

// Role is a named bundle of grants.
type Role struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Builtin     bool     `json:"builtin"`
	Grants      []string `json:"grants"`
}

func (s *Store) ListRoles(ctx context.Context) ([]Role, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, description, builtin FROM roles ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type idRole struct {
		id int64
		r  Role
	}
	var tmp []idRole
	for rows.Next() {
		var ir idRole
		var b int
		if err := rows.Scan(&ir.id, &ir.r.Name, &ir.r.Description, &b); err != nil {
			return nil, err
		}
		ir.r.Builtin = b == 1
		tmp = append(tmp, ir)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := []Role{}
	for _, ir := range tmp {
		grants, err := s.grantsOfRole(ctx, ir.id)
		if err != nil {
			return nil, err
		}
		ir.r.Grants = grants
		out = append(out, ir.r)
	}
	return out, nil
}

func (s *Store) grantsOfRole(ctx context.Context, roleID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT pattern FROM role_grants WHERE role_id = ? ORDER BY pattern`, roleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// AddRoleGrants adds permission patterns to a role.
//
// Installing a module creates permissions that no role holds yet, so there has
// to be a way to hand them out. Patterns are validated here rather than
// trusted: a malformed grant is not a typo you want to discover as a silent
// authorisation failure months later.
func (s *Store) AddRoleGrants(ctx context.Context, role string, patterns []string) error {
	for _, p := range patterns {
		if !rbac.Valid(p) {
			return fmt.Errorf("store: %q is not a valid permission pattern", p)
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var roleID int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM roles WHERE name = ?`, role).Scan(&roleID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("store: no such role %q", role)
	}
	if err != nil {
		return err
	}
	for _, p := range patterns {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO role_grants (role_id, pattern) VALUES (?, ?)`, roleID, p); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE roles SET `+verSet+` WHERE id = ?`,
		append(s.verArgs(), roleID)...); err != nil {
		return err
	}
	return s.commitTouched(tx)
}

// RemoveRoleGrants withdraws permission patterns from a role.
func (s *Store) RemoveRoleGrants(ctx context.Context, role string, patterns []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var roleID int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM roles WHERE name = ?`, role).Scan(&roleID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("store: no such role %q", role)
	}
	if err != nil {
		return err
	}
	for _, p := range patterns {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM role_grants WHERE role_id = ? AND pattern = ?`, roleID, p); err != nil {
			return err
		}
	}
	// Withdrawing "**" from admin would lock everyone out of the panel.
	var n int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM role_grants rg
		JOIN roles r ON r.id = rg.role_id
		JOIN user_roles ur ON ur.role_id = r.id
		JOIN users u ON u.id = ur.user_id
		WHERE rg.pattern = '**' AND u.disabled = 0`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrLastAdmin
	}
	if _, err := tx.ExecContext(ctx, `UPDATE roles SET `+verSet+` WHERE id = ?`,
		append(s.verArgs(), roleID)...); err != nil {
		return err
	}
	return s.commitTouched(tx)
}

/* BackupUser is an account AS A BACKUP NEEDS IT -- including the password
 * hash and the TOTP seed.
 *
 * A separate type from User on purpose. `User` deliberately has no field
 * for either, so every ordinary path that lists accounts cannot leak them
 * however carelessly it is marshalled. Adding them there "just for the
 * backup" would remove that protection from the whole panel to serve one
 * caller.
 *
 * So this type exists, is named so nobody reaches for it by accident, and
 * has exactly one caller. Anything marshalling it is publishing second
 * factors.
 */
type BackupUser struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name,omitempty"`
	PwHash      string `json:"pw_hash"`
	TOTPSecret  string `json:"totp_secret,omitempty"`
	TOTPEnabled bool   `json:"totp_enabled"`
	// TOTPHomeAsk: absent from an older backup, which asks the code everywhere (1.187.0).
	TOTPHomeAsk bool     `json:"totp_home_ask,omitempty"`
	Disabled    bool     `json:"disabled"`
	Roles       []string `json:"roles"`
	// NTHash: the share password (1.116.0); absent from an older backup.
	NTHash string `json:"nt_hash,omitempty"`
}

/* ExportUsersForBackup returns every account with its secrets, for sealing
 * into an encrypted archive and for nothing else.
 *
 * The id is NOT carried. A restore matches on username, because the
 * numbering is this database's private business and a restored account
 * claiming id 3 on a machine where 3 is somebody else is a collision
 * waiting to be discovered by whoever gets the wrong permissions.
 *
 * Neither are failed-login counts or lock expiry: they describe a moment,
 * not a configuration, and restoring somebody into a locked state they
 * left behind weeks ago would be its own small mystery.
 */
func (s *Store) ExportUsersForBackup(ctx context.Context) ([]BackupUser, error) {
	rows, err := s.db.QueryContext(ctx, userSelect+` ORDER BY u.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type withID struct {
		id int64
		BackupUser
	}
	var found []withID
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		found = append(found, withID{id: u.ID, BackupUser: BackupUser{
			Username:    u.Username,
			DisplayName: u.DisplayName,
			PwHash:      u.pwHash,
			TOTPSecret:  u.totpSecret,
			TOTPEnabled: u.TOTPEnabled,
			TOTPHomeAsk: u.TOTPHomeAsk,
			Disabled:    u.Disabled,
			NTHash:      u.ntHash,
		}})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]BackupUser, 0, len(found))
	for _, f := range found {
		roles, err := s.rolesOf(ctx, f.id)
		if err != nil {
			return nil, err
		}
		f.BackupUser.Roles = roles
		out = append(out, f.BackupUser)
	}
	return out, nil
}

/* ReplaceUsersFromBackup replaces every account with the ones in a backup.
 *
 * Wholesale, because a restore restores a SET: accounts in the backup
 * overwrite the ones here, and accounts here that are not in the backup
 * stop existing. The restore preview names both groups before anybody gets
 * this far, which is where that decision is made visible.
 *
 * In one transaction, because a half-replaced account table is an appliance
 * nobody can sign in to. Either the set is the backup's or it is what it
 * was.
 *
 * REFUSES AN EMPTY SET. Restoring no accounts leaves a machine with no way
 * in, and a restore is exactly the situation where somebody is not
 * watching closely -- they are relieved it worked. The preview calls this
 * out as a reason to stop; this makes it impossible rather than merely
 * discouraged.
 *
 * Sessions are NOT touched. They belong to the machine rather than to the
 * configuration: a restore should not hand somebody else's live session to
 * whoever holds the backup, and the person doing the restoring should not
 * be logged out mid-operation by their own account being rewritten.
 */
func (s *Store) ReplaceUsersFromBackup(ctx context.Context, users []BackupUser) error {
	if len(users) == 0 {
		return errors.New("the backup contains no accounts; restoring it " +
			"would leave no way to sign in")
	}
	for _, u := range users {
		if u.Username == "" || u.PwHash == "" {
			return fmt.Errorf("an account in the backup has no username or "+
				"no password, so it could never be signed in to: %q", u.Username)
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	/* MATCHED ON USERNAME AND UPDATED IN PLACE, not deleted and re-inserted.
	 *
	 * The first version did `DELETE FROM users` then inserted the backup's
	 * accounts. Correct on paper and self-defeating in practice: `sessions`
	 * references `user_id`, so every account got a new id and every live
	 * session pointed at one that no longer existed.
	 *
	 * That logs out everybody, INCLUDING THE PERSON DOING THE RESTORE --
	 * who then cannot confirm it within the window, so the restore reverts
	 * at the deadline. Every successful restore would have undone itself,
	 * and the symptom on a real machine would have read as "restore is
	 * flaky". `make smoke` caught it: the restore passed and every
	 * assertion after it failed.
	 *
	 * Preserving the id of an account that exists in both is what keeps
	 * the session alive. It also makes the implementation match the
	 * language the preview already uses -- accounts are REPLACED or
	 * REMOVED, per username -- rather than everything being destroyed and
	 * rebuilt behind that description.
	 */
	rows, err := tx.QueryContext(ctx, `SELECT id, username FROM users`)
	if err != nil {
		return err
	}
	here := map[string]int64{}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			rows.Close()
			return err
		}
		here[name] = id
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	/* UNIX SECONDS, not a time.Time. `created_at` and `updated_at` are
	 * declared INTEGER and every other write in this file stores
	 * `time.Now().Unix()`. go-sqlite3 binds a time.Time as a formatted
	 * string, SQLite's INTEGER affinity cannot coerce that to a number, so
	 * the value lands in the column as TEXT -- accepted silently, because
	 * SQLite stores what it is given.
	 *
	 * Nothing notices until the row is READ: `scanUser` scans column 10
	 * into an int64 and fails, and `LookupSession` calls `GetUser` on
	 * every authenticated request. So a restore that reported success
	 * turned every subsequent request into a 500 -- not a 401 -- and the
	 * panel stayed that way until somebody rewrote the row.
	 *
	 * The same shape as the id bug this function was already fixed for:
	 * the write is correct on its own terms and breaks a reader
	 * somewhere else. See the tests below this file's changes.
	 */
	now := time.Now().Unix()
	keep := map[string]bool{}
	for _, u := range users {
		keep[u.Username] = true
		id, exists := here[u.Username]
		/* A restore is a change made here (1.113.0): restamped, so the
		 * panels sharing accounts take it -- the latest change wins. */
		if exists {
			if _, err := tx.ExecContext(ctx,
				`UPDATE users SET display_name = ?, pw_hash = ?, nt_hash = ?, totp_secret = ?,
				                  totp_enabled = ?, totp_home_ask = ?, disabled = ?, updated_at = ?, `+verSet+`
				 WHERE id = ?`,
				append(append([]any{u.DisplayName, u.PwHash, ntOf(u.NTHash), u.TOTPSecret,
					boolToInt(u.TOTPEnabled), boolToInt(u.TOTPHomeAsk), boolToInt(u.Disabled), now}, s.verArgs()...), id)...); err != nil {
				return fmt.Errorf("restoring %q: %w", u.Username, err)
			}
			/* Restored disabled: its phones go, as when it is disabled
			 * by hand (1.130.0) -- or enabling it later would bring them
			 * back. */
			if u.Disabled {
				if err := deletePhonesTx(ctx, tx, `user_id = ?`, id); err != nil {
					return err
				}
			}
		} else {
			/* The id is not carried from the backup even for a new
			 * account: the numbering is this database's private business,
			 * and an id that means somebody else here is a collision
			 * found by whoever ends up with the wrong permissions. */
			ver, base, err := s.newVersionTx(ctx, tx, u.Username)
			if err != nil {
				return err
			}
			res, err := tx.ExecContext(ctx,
				`INSERT INTO users (username, display_name, pw_hash, nt_hash, totp_secret,
				                    totp_enabled, totp_home_ask, disabled, created_at, updated_at,
				                    ver_at, ver_by, base_at, base_by)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				u.Username, u.DisplayName, u.PwHash, ntOf(u.NTHash), u.TOTPSecret,
				boolToInt(u.TOTPEnabled), boolToInt(u.TOTPHomeAsk), boolToInt(u.Disabled), now, now,
				ver.At, ver.By, base.At, base.By)
			if err != nil {
				return fmt.Errorf("restoring %q: %w", u.Username, err)
			}
			if id, err = res.LastInsertId(); err != nil {
				return err
			}
		}
		if err := setRolesTx(ctx, tx, id, u.Roles); err != nil {
			return fmt.Errorf("restoring the roles of %q: %w", u.Username, err)
		}
	}

	/* Accounts here and not in the backup stop existing -- a restore
	 * restores a SET, and the preview named these before anybody got this
	 * far. Their sessions go with them: somebody whose account has been
	 * removed must not keep browsing on a token issued to it. */
	for name, id := range here {
		if keep[name] {
			continue
		}
		if err := s.buryTx(ctx, tx, id); err != nil {
			return err
		}
		for _, q := range []string{
			`DELETE FROM sessions WHERE user_id = ?`,
			`DELETE FROM phones WHERE user_id = ?`,
			`DELETE FROM user_roles WHERE user_id = ?`,
			`DELETE FROM users WHERE id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, id); err != nil {
				return fmt.Errorf("removing %q: %w", name, err)
			}
		}
	}

	return s.commitTouched(tx)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ntOf is an NT hash as it may be stored: one that looks like one, or none.
func ntOf(h string) string {
	if secret.ValidNTHash(h) {
		return h
	}
	return ""
}

/* NoteSharePassword fills in, or brings up to date, the share password of
 * an account that has just signed in with password (1.116.0): accounts
 * whose password was set before the panel kept it get it at their next
 * sign-in. A new version when it changes, so paired panels take it too;
 * nothing at all when it is already right. */
func (s *Store) NoteSharePassword(ctx context.Context, userID int64, password string) error {
	nt := secret.NTHash(password)
	res, err := s.db.ExecContext(ctx,
		`UPDATE users SET nt_hash = ?, `+verSet+` WHERE id = ? AND nt_hash != ?`,
		append(append([]any{nt}, s.verArgs()...), userID, nt)...)
	if err == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			s.touch(nil)
		}
	}
	return err
}

// ShareLogin is an account as Samba knows it: its name and NT hash.
type ShareLogin struct {
	Username string `json:"username"`
	NTHash   string `json:"nt_hash"`
}

/* ShareLogins are the accounts that may sign in to shares: enabled, with
 * a share password. For the broker, which writes Samba's password file.
 * Not one locked out after wrong passwords -- Samba keeps no count of its
 * own -- nor one still on a password somebody else set, which the panel
 * makes its owner change first (review, 1.116.0). */
func (s *Store) ShareLogins(ctx context.Context) ([]ShareLogin, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT username, nt_hash FROM users WHERE disabled = 0 AND nt_hash != '' AND must_change_pw = 0
		   AND locked_until <= ? ORDER BY username`, time.Now().Unix())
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
