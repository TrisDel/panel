package store

import (
	"context"
	"testing"
)

// An account still using the published password is flagged; one that is
// not, is not; a new password clears it; and the sweep never clears one.
func TestTheSweepFlagsOnlyThePublishedPassword(t *testing.T) {
	st, mine := testStore(t) // "robin", a password of his own
	ctx := context.Background()
	admin, err := st.CreateUser(ctx, "admin", "", PublishedPassword, []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}

	names, err := st.FlagPasswords(ctx, []string{PublishedPassword})
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || names[0] != "admin" {
		t.Fatalf("flagged %v, want only admin", names)
	}
	if u, _ := st.GetUser(ctx, admin); !u.MustChangePassword {
		t.Error("admin is not flagged")
	}
	if u, _ := st.GetUser(ctx, mine); u.MustChangePassword {
		t.Error("an account with its own password was flagged")
	}

	if err := st.SetPassword(ctx, admin, "something new and long"); err != nil {
		t.Fatal(err)
	}
	if u, _ := st.GetUser(ctx, admin); u.MustChangePassword {
		t.Error("a new password did not clear the flag")
	}
	if names, _ := st.FlagPasswords(ctx, []string{PublishedPassword}); len(names) != 0 {
		t.Errorf("flagged %v after the password changed", names)
	}
}
