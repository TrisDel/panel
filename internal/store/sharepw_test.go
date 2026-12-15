package store

import (
	"context"
	"testing"
	"time"

	"panel/internal/secret"
)

func ntOfUser(t *testing.T, s *Store, name string) string {
	t.Helper()
	u, err := s.userByName(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	return u.ntHash
}

// The share password: set with the password, filled in at sign-in, kept from the disabled (1.116.0).
func TestTheSharePasswordGoesWithThePassword(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	id, err := s.CreateUser(ctx, "anna", "Anna", "correct horse battery", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	if got := ntOfUser(t, s, "anna"); got != secret.NTHash("correct horse battery") {
		t.Errorf("made with %q", got)
	}
	s.SetPassword(ctx, id, "another long password")
	if got := ntOfUser(t, s, "anna"); got != secret.NTHash("another long password") {
		t.Errorf("after a new password: %q", got)
	}
	// An account from before: none, until it signs in.
	s.db.Exec(`UPDATE users SET nt_hash = '' WHERE id = ?`, id)
	before, _ := s.Accounts(ctx)
	if u, _ := s.GetUser(ctx, id); u.SharePassword {
		t.Error("said to have a share password it has not")
	}
	if _, err := s.Authenticate(ctx, "anna", "wrong password here", ""); err == nil {
		t.Fatal("signed in with a wrong password")
	}
	if got := ntOfUser(t, s, "anna"); got != "" {
		t.Errorf("a wrong password set it: %q", got)
	}
	if _, err := s.Authenticate(ctx, "anna", "another long password", ""); err != nil {
		t.Fatal(err)
	}
	if got := ntOfUser(t, s, "anna"); got != secret.NTHash("another long password") {
		t.Errorf("after signing in: %q", got)
	}
	// As a change, so paired panels take it.
	after, _ := s.Accounts(ctx)
	if !after.Accounts[0].Ver.After(before.Accounts[0].Ver) || after.Accounts[0].NTHash == "" {
		t.Errorf("not a new version: %+v then %+v", before.Accounts[0].Ver, after.Accounts[0].Ver)
	}
	// Signing in again changes nothing.
	s.Authenticate(ctx, "anna", "another long password", "")
	if again, _ := s.Accounts(ctx); again.Accounts[0].Ver != after.Accounts[0].Ver {
		t.Error("a sign-in with nothing new made a new version")
	}

	names := func() string {
		ls, _ := s.ShareLogins(ctx)
		out := ""
		for _, l := range ls {
			out += l.Username + " "
		}
		return out
	}
	if got := names(); got != "anna robin " {
		t.Errorf("logins: %s", got)
	}
	s.CreateUser(ctx, "ben", "Ben", "correct horse battery", []string{"admin"})
	bid, _ := s.userByName(ctx, "ben")
	s.SetDisabled(ctx, bid.ID, true)
	if got := names(); got != "anna robin " {
		t.Errorf("a disabled account signs in to shares: %s", got)
	}
	// Locked out after wrong passwords, or on a password somebody else set: not in (review).
	s.db.Exec(`UPDATE users SET locked_until = ? WHERE username = 'anna'`, time.Now().Add(time.Hour).Unix())
	if got := names(); got != "robin " {
		t.Errorf("a locked account signs in to shares: %s", got)
	}
	s.db.Exec(`UPDATE users SET locked_until = 0, must_change_pw = 1 WHERE username = 'anna'`)
	if got := names(); got != "robin " {
		t.Errorf("an account that must change its password signs in to shares: %s", got)
	}
}

// It travels with shared accounts, and a password from a panel that does not know it clears it.
func TestTheSharePasswordTravelsWithTheAccount(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	s.CreateUser(ctx, "anna", "Anna", "correct horse battery", []string{"admin"})
	set, _ := s.Accounts(ctx)
	a := set.Accounts[0]
	// From another panel: a new password, with its share password.
	a.PwHash, _ = secret.NewHash("from the other panel")
	a.NTHash = secret.NTHash("from the other panel")
	a.Base, a.Ver = a.Ver, Stamp{At: a.Ver.At + 1000, By: "zz-other"}
	if _, err := s.MergeAccounts(ctx, AccountSet{Accounts: []SharedAccount{a}, Roles: set.Roles}); err != nil {
		t.Fatal(err)
	}
	if got := ntOfUser(t, s, "anna"); got != secret.NTHash("from the other panel") {
		t.Errorf("taken: %q", got)
	}
	// From an older panel: a new password, none of the share password.
	a.PwHash, _ = secret.NewHash("older panel password")
	a.NTHash = ""
	a.Base, a.Ver = a.Ver, Stamp{At: a.Ver.At + 1000, By: "zz-other"}
	s.MergeAccounts(ctx, AccountSet{Accounts: []SharedAccount{a}, Roles: set.Roles})
	if got := ntOfUser(t, s, "anna"); got != "" {
		t.Errorf("the old password's share password stayed: %q", got)
	}

	// A backup carries it; an older backup has none.
	ua, _ := s.userByName(ctx, "anna")
	s.SetPassword(ctx, ua.ID, "a password to back up")
	b, _ := s.ExportUsersForBackup(ctx)
	i := 0
	for b[i].Username != "anna" {
		i++
	}
	if b[i].NTHash != secret.NTHash("a password to back up") {
		t.Errorf("the backup has %q", b[i].NTHash)
	}
	b[i].NTHash = secret.NTHash("x")
	s.ReplaceUsersFromBackup(ctx, b)
	if got := ntOfUser(t, s, "anna"); got != secret.NTHash("x") {
		t.Errorf("restored: %q", got)
	}
	b[i].NTHash = ""
	s.ReplaceUsersFromBackup(ctx, b)
	if got := ntOfUser(t, s, "anna"); got != "" {
		t.Errorf("restored from an older backup: %q", got)
	}
}
