package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"panel/internal/secret"
)

// Share-only accounts (1.119.0): made, listed, given a new password, removed; never a panel account's name.
func TestShareOnlyAccounts(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	if _, err := s.CreateUser(ctx, "anna", "Anna", "correct horse battery", []string{"admin"}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddShareAccount(ctx, "tv", "Living-room TV", "tv password 1"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, pw, want string }{
		{"anna", "x", "a panel account is called anna"},
		{"tv", "x", "already an account"},
		{"Bad Name", "x", "is not"},
		{"scanner", "", "a password is needed"},
		{strings.Repeat("a", 29), "x", "is not"},
	} {
		if err := s.AddShareAccount(ctx, c.name, "", c.pw); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	list, _ := s.ListShareAccounts(ctx)
	if len(list) != 1 || list[0].Name != "tv" || list[0].Note != "Living-room TV" {
		t.Fatalf("listed: %+v", list)
	}
	logins, _ := s.ShareAccountLogins(ctx)
	if len(logins) != 1 || logins[0].NTHash != secret.NTHash("tv password 1") {
		t.Fatalf("logins: %+v", logins)
	}
	if err := s.SetShareAccountPassword(ctx, "tv", "tv password 2"); err != nil {
		t.Fatal(err)
	}
	logins, _ = s.ShareAccountLogins(ctx)
	if logins[0].NTHash != secret.NTHash("tv password 2") {
		t.Error("the new password was not kept")
	}
	if err := s.SetShareAccountPassword(ctx, "tv", ""); err == nil {
		t.Error("an empty password was taken")
	}
	s.SetShareAccountNote(ctx, "tv", "Bedroom TV")
	if l, _ := s.ListShareAccounts(ctx); l[0].Note != "Bedroom TV" {
		t.Error("the note was not changed")
	}
	if !s.ShareAccountExists(ctx, "tv") || s.ShareAccountExists(ctx, "anna") {
		t.Error("exists")
	}
	if err := s.DeleteShareAccount(ctx, "tv"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteShareAccount(ctx, "tv"); !errors.Is(err, ErrShareAccountMissing) {
		t.Errorf("removing one not there: %v", err)
	}
	// None of them is a panel account: not in the shared accounts, not signed in to.
	s.AddShareAccount(ctx, "scanner", "", "scan pw")
	set, _ := s.Accounts(ctx)
	for _, a := range set.Accounts {
		if a.Username == "scanner" || a.Username == "tv" {
			t.Errorf("a share-only account travels with the shared accounts: %s", a.Username)
		}
	}
}

/* A share-only account given by its NT hash (1.182.0): for a panel that
 * asked the NAS for a share, whose password never leaves it. Made, then
 * given another hash; kept in capitals, as NTHash makes them; refused for
 * what is not a hash, and a panel account's name. */
func TestAShareAccountIsMadeFromAHash(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	s.CreateUser(ctx, "anna", "Anna", "correct horse battery", []string{"admin"})
	h := strings.ToLower(secret.NTHash("the panel's own"))
	if err := s.PutShareAccountHash(ctx, "panel-media", "For media", h); err != nil {
		t.Fatal(err)
	}
	h2 := secret.NTHash("another")
	if err := s.PutShareAccountHash(ctx, "panel-media", "For media", h2); err != nil {
		t.Fatal(err)
	}
	logins, _ := s.ShareAccountLogins(ctx)
	if len(logins) != 1 || logins[0].Username != "panel-media" || logins[0].NTHash != h2 {
		t.Errorf("%+v", logins)
	}
	if err := s.PutShareAccountHash(ctx, "panel-x", "", h); err != nil {
		t.Fatal(err)
	}
	logins, _ = s.ShareAccountLogins(ctx)
	if logins[1].NTHash != strings.ToUpper(h) {
		t.Errorf("kept as %q", logins[1].NTHash)
	}
	for what, c := range map[string][2]string{"not a hash": {"panel-y", "zz"}, "a short hash": {"panel-y", h[:31]},
		"a panel account": {"anna", h}, "a bad name": {"Panel Y", h}} {
		if err := s.PutShareAccountHash(ctx, c[0], "", c[1]); err == nil {
			t.Errorf("%s taken", what)
		}
	}
}
