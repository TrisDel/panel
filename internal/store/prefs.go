package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// MaxPrefBytes caps one stored blob. Preferences are a handful of choices, not
// a place to keep data.
const MaxPrefBytes = 16 << 10

var prefScopeRE = regexp.MustCompile(`^(core|[a-z][a-z0-9_]{0,15})$`)

// ValidPrefScope reports whether a scope name is acceptable.
func ValidPrefScope(s string) bool { return prefScopeRE.MatchString(s) }

// GetPrefs returns a user's settings for one scope. An absent record is not an
// error: it means the defaults apply.
func (s *Store) GetPrefs(ctx context.Context, userID int64, scope string) (json.RawMessage, error) {
	if !ValidPrefScope(scope) {
		return nil, fmt.Errorf("store: %q is not a valid preference scope", scope)
	}
	var body string
	err := s.db.QueryRowContext(ctx,
		`SELECT body FROM user_prefs WHERE user_id = ? AND scope = ?`, userID, scope).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return json.RawMessage(body), nil
}

// SetPrefs replaces a user's settings for one scope.
//
// The body is stored as given, but it has to be valid JSON: a blob that cannot
// be parsed back is a corruption nobody would notice until the interface broke.
func (s *Store) SetPrefs(ctx context.Context, userID int64, scope string, body json.RawMessage) error {
	if !ValidPrefScope(scope) {
		return fmt.Errorf("store: %q is not a valid preference scope", scope)
	}
	if len(body) > MaxPrefBytes {
		return fmt.Errorf("store: preferences are larger than %d bytes", MaxPrefBytes)
	}
	if !json.Valid(body) {
		return fmt.Errorf("store: preferences must be valid JSON")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	homeChanged, err := homeChangesTx(ctx, tx, userID, scope, body)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO user_prefs (user_id, scope, body, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (user_id, scope) DO UPDATE SET body = excluded.body, updated_at = excluded.updated_at`,
		userID, scope, string(body), time.Now().Unix()); err != nil {
		return err
	}
	return s.finishPrefsTx(ctx, tx, userID, homeChanged)
}

/* homeChangesTx says whether writing body to scope changes the Home layout,
 * which travels with the account (1.113.0, decision 83); nothing else in
 * the preferences does. */
func homeChangesTx(ctx context.Context, tx *sql.Tx, userID int64, scope string, body json.RawMessage) (bool, error) {
	if scope != "core" {
		return false, nil
	}
	var old string
	err := tx.QueryRowContext(ctx, `SELECT body FROM user_prefs WHERE user_id = ? AND scope = 'core'`, userID).Scan(&old)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	var next json.RawMessage
	if body != nil {
		next = homeOf(string(body))
	}
	return !jsonEqual(homeOf(old), next), nil
}

func (s *Store) finishPrefsTx(ctx context.Context, tx *sql.Tx, userID int64, homeChanged bool) error {
	if !homeChanged {
		return tx.Commit()
	}
	if err := s.bumpUserTx(ctx, tx, userID); err != nil {
		return err
	}
	return s.commitTouched(tx)
}

// DeletePrefs restores the defaults for one scope.
func (s *Store) DeletePrefs(ctx context.Context, userID int64, scope string) error {
	if !ValidPrefScope(scope) {
		return fmt.Errorf("store: %q is not a valid preference scope", scope)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	homeChanged, err := homeChangesTx(ctx, tx, userID, scope, nil)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM user_prefs WHERE user_id = ? AND scope = ?`, userID, scope); err != nil {
		return err
	}
	return s.finishPrefsTx(ctx, tx, userID, homeChanged)
}
