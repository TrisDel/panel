package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func testStore(t *testing.T) (*Store, int64) {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	id, err := st.CreateUser(context.Background(), "robin", "", "a-long-enough-passphrase", []string{"admin"})
	if err != nil {
		t.Fatal(err)
	}
	return st, id
}

func TestPrefsRoundTrip(t *testing.T) {
	st, uid := testStore(t)
	ctx := context.Background()

	// Nothing stored yet is not an error: it means the defaults apply.
	got, err := st.GetPrefs(ctx, uid, "pf")
	if err != nil || got != nil {
		t.Fatalf("expected nothing, got %s %v", got, err)
	}

	want := json.RawMessage(`{"charts":["states","blocks"]}`)
	if err := st.SetPrefs(ctx, uid, "pf", want); err != nil {
		t.Fatal(err)
	}
	got, err = st.GetPrefs(ctx, uid, "pf")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("got %s, want %s", got, want)
	}

	// Saving again replaces rather than accumulating.
	if err := st.SetPrefs(ctx, uid, "pf", json.RawMessage(`{"charts":["searches"]}`)); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetPrefs(ctx, uid, "pf")
	if strings.Contains(string(got), "blocks") {
		t.Errorf("the previous value survived: %s", got)
	}
}

func TestPrefsAreScoped(t *testing.T) {
	st, uid := testStore(t)
	ctx := context.Background()

	st.SetPrefs(ctx, uid, "pf", json.RawMessage(`{"a":1}`))
	st.SetPrefs(ctx, uid, "sys", json.RawMessage(`{"b":2}`))

	pf, _ := st.GetPrefs(ctx, uid, "pf")
	sys, _ := st.GetPrefs(ctx, uid, "sys")
	if string(pf) != `{"a":1}` || string(sys) != `{"b":2}` {
		t.Errorf("scopes ran together: %s / %s", pf, sys)
	}
}

func TestPrefsAreNotShared(t *testing.T) {
	st, uid := testStore(t)
	ctx := context.Background()
	other, err := st.CreateUser(ctx, "someone_else", "", "another-long-passphrase", []string{"auditor"})
	if err != nil {
		t.Fatal(err)
	}

	st.SetPrefs(ctx, uid, "pf", json.RawMessage(`{"mine":true}`))
	got, _ := st.GetPrefs(ctx, other, "pf")
	if got != nil {
		t.Errorf("one account's settings reached another: %s", got)
	}
}

// A blob that cannot be parsed back is a corruption nobody notices until the
// interface breaks on it.
func TestPrefsMustBeJSON(t *testing.T) {
	st, uid := testStore(t)
	if err := st.SetPrefs(context.Background(), uid, "pf", json.RawMessage(`not json`)); err == nil {
		t.Fatal("unparseable settings should be refused")
	}
}

func TestPrefsAreCapped(t *testing.T) {
	st, uid := testStore(t)
	big := json.RawMessage(`{"x":"` + strings.Repeat("a", MaxPrefBytes) + `"}`)
	if err := st.SetPrefs(context.Background(), uid, "pf", big); err == nil {
		t.Fatal("preferences are for choices, not data; an oversized blob should be refused")
	}
}

func TestPrefScopeValidation(t *testing.T) {
	for _, c := range []struct {
		scope string
		want  bool
	}{
		{"core", true}, {"pf", true}, {"smtpd", true}, {"panel_sys", true},
		{"", false}, {"Pf", false}, {"../etc", false}, {"a-b", false},
		{strings.Repeat("x", 20), false},
	} {
		if got := ValidPrefScope(c.scope); got != c.want {
			t.Errorf("ValidPrefScope(%q) = %v", c.scope, got)
		}
	}
}

func TestDeletingPrefsRestoresDefaults(t *testing.T) {
	st, uid := testStore(t)
	ctx := context.Background()
	st.SetPrefs(ctx, uid, "pf", json.RawMessage(`{"a":1}`))
	if err := st.DeletePrefs(ctx, uid, "pf"); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetPrefs(ctx, uid, "pf"); got != nil {
		t.Errorf("settings survived deletion: %s", got)
	}
}

// Deleting an account must not leave its settings behind.
func TestPrefsGoWithTheAccount(t *testing.T) {
	st, uid := testStore(t)
	ctx := context.Background()
	other, _ := st.CreateUser(ctx, "temp_user", "", "a-long-enough-passphrase", []string{"auditor"})
	st.SetPrefs(ctx, other, "pf", json.RawMessage(`{"a":1}`))

	if err := st.DeleteUser(ctx, other); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM user_prefs WHERE user_id = ?`, other).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d preference rows outlived the account", n)
	}
	_ = uid
}
