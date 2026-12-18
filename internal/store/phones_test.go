package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

/* Phones (1.130.0; decisions 169-174), store side: the token kept only as
 * a fingerprint, a session made for a phone ending with it, and a phone
 * ending with its account -- here, or on a panel sharing accounts. */

func phoneCount(t *testing.T, st *Store) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM phones`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAPhoneIsPairedAndItsTokenNotKept(t *testing.T) {
	ctx := context.Background()
	st := panelStore(t, "aaaa")
	id, _ := st.CreateUser(ctx, "robin", "", "a-long-enough-passphrase", []string{"admin"})

	p, token, err := st.CreatePhone(ctx, id, "  Robin's\n iPhone ", "192.168.1.20")
	if err != nil {
		t.Fatal(err)
	}
	if len(token) < 40 || p.Name != "Robin's iPhone" || p.Username != "robin" {
		t.Fatalf("paired: %+v %q", p, token)
	}
	// Nowhere in the database: a copy of it is not a drawer of phones.
	var stored string
	st.DB().QueryRow(`SELECT token_fp FROM phones WHERE id = ?`, p.ID).Scan(&stored)
	if stored == "" || strings.Contains(stored, token) {
		t.Errorf("the token is kept as it is: %q", stored)
	}
	got, u, err := st.PhoneByToken(ctx, token)
	if err != nil || got.ID != p.ID || u.ID != id {
		t.Fatalf("by its token: %+v %+v %v", got, u, err)
	}
	for _, wrong := range []string{"", token[:len(token)-1], token + "x"} {
		if _, _, err := st.PhoneByToken(ctx, wrong); !errors.Is(err, ErrNotFound) {
			t.Errorf("token %q: %v", wrong, err)
		}
	}
}

func TestRevokingAPhoneEndsItsSessionsAndNoOthers(t *testing.T) {
	ctx := context.Background()
	st := panelStore(t, "aaaa")
	id, _ := st.CreateUser(ctx, "robin", "", "a-long-enough-passphrase", []string{"admin"})
	p, token, _ := st.CreatePhone(ctx, id, "iPhone", "")
	other, _, _ := st.CreatePhone(ctx, id, "iPad", "")
	fromPhone, _ := st.CreatePhoneSession(ctx, id, p.ID, time.Hour, "", "")
	fromOther, _ := st.CreatePhoneSession(ctx, id, other.ID, time.Hour, "", "")
	browser, _ := st.CreateSession(ctx, id, time.Hour, "", "")

	if s, _, err := st.LookupSession(ctx, fromPhone.Token); err != nil || s.PhoneID != p.ID {
		t.Fatalf("the phone's session: %+v %v", s, err)
	}
	if s, _, _ := st.LookupSession(ctx, browser.Token); s.PhoneID != 0 {
		t.Errorf("a browser's session is a phone's: %+v", s)
	}
	if err := st.DeletePhone(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.LookupSession(ctx, fromPhone.Token); !errors.Is(err, ErrNotFound) {
		t.Errorf("a revoked phone's session still works: %v", err)
	}
	if _, _, err := st.PhoneByToken(ctx, token); !errors.Is(err, ErrNotFound) {
		t.Errorf("a revoked phone's token still works: %v", err)
	}
	for name, tok := range map[string]string{"the browser's": browser.Token, "the other phone's": fromOther.Token} {
		if _, _, err := st.LookupSession(ctx, tok); err != nil {
			t.Errorf("%s session ended with it: %v", name, err)
		}
	}
	if err := st.DeletePhone(ctx, p.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoked twice: %v", err)
	}
}

/* Even with the database opened without foreign keys -- as the sqlite3
 * shell opens it -- the sessions go: they are deleted, not left to the
 * cascade. */
func TestRevokingDoesNotRestOnTheCascade(t *testing.T) {
	ctx := context.Background()
	st := panelStore(t, "aaaa")
	id, _ := st.CreateUser(ctx, "robin", "", "a-long-enough-passphrase", []string{"admin"})
	p, _, _ := st.CreatePhone(ctx, id, "iPhone", "")
	sess, _ := st.CreatePhoneSession(ctx, id, p.ID, time.Hour, "", "")
	conn, err := st.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	tx, _ := conn.BeginTx(ctx, nil)
	if err := deletePhonesTx(ctx, tx, `id = ?`, p.ID); err != nil {
		t.Fatal(err)
	}
	tx.Commit()
	conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`)
	if _, _, err := st.LookupSession(ctx, sess.Token); !errors.Is(err, ErrNotFound) {
		t.Errorf("a revoked phone's session outlived it without the cascade: %v", err)
	}
}

func TestAPhoneEndsWithItsAccount(t *testing.T) {
	ctx := context.Background()
	st := panelStore(t, "aaaa")
	st.CreateUser(ctx, "admin", "", "a-long-enough-passphrase", []string{"admin"})
	anna, _ := st.CreateUser(ctx, "anna", "", "another-long-passphrase", []string{"household"})
	_, token, _ := st.CreatePhone(ctx, anna, "Anna's phone", "")

	// Disabled: gone, and enabling again does not bring it back.
	if err := st.SetDisabled(ctx, anna, true); err != nil {
		t.Fatal(err)
	}
	st.SetDisabled(ctx, anna, false)
	if _, _, err := st.PhoneByToken(ctx, token); !errors.Is(err, ErrNotFound) || phoneCount(t, st) != 0 {
		t.Errorf("a phone outlived its account being disabled: %v", err)
	}

	// Deleted.
	st.CreatePhone(ctx, anna, "Anna's phone", "")
	if err := st.DeleteUser(ctx, anna); err != nil {
		t.Fatal(err)
	}
	if phoneCount(t, st) != 0 {
		t.Error("a phone outlived its account being deleted")
	}

	// Her own password changed: kept (decision 172).
	anna, _ = st.CreateUser(ctx, "anna", "", "another-long-passphrase", []string{"household"})
	_, token, _ = st.CreatePhone(ctx, anna, "Anna's phone", "")
	st.SetPassword(ctx, anna, "a-third-long-passphrase")
	if _, _, err := st.PhoneByToken(ctx, token); err != nil {
		t.Errorf("a password change revoked the phone: %v", err)
	}
}

/* Disabled or deleted on the other panel, the change arrives here and the
 * phone paired here goes with it. */
func TestAPhoneEndsWithItsAccountOnTheOtherPanel(t *testing.T) {
	ctx := context.Background()
	a, b := panelStore(t, "aaaa"), panelStore(t, "bbbb")
	a.CreateUser(ctx, "admin", "", "a-long-enough-passphrase", []string{"admin"})
	a.CreateUser(ctx, "anna", "", "another-long-passphrase", []string{"household"})
	exchange(t, a, b)
	annaB := userNamed(t, b, "anna").ID
	_, token, _ := b.CreatePhone(ctx, annaB, "Anna's phone", "")

	tick()
	a.SetDisabled(ctx, userNamed(t, a, "anna").ID, true)
	exchange(t, a, b)
	if _, _, err := b.PhoneByToken(ctx, token); !errors.Is(err, ErrNotFound) || phoneCount(t, b) != 0 {
		t.Errorf("disabled on the other panel, the phone here lived on: %v (%d)", err, phoneCount(t, b))
	}

	tick()
	a.SetDisabled(ctx, userNamed(t, a, "anna").ID, false)
	exchange(t, a, b)
	b.CreatePhone(ctx, userNamed(t, b, "anna").ID, "Anna's phone", "")
	tick()
	a.DeleteUser(ctx, userNamed(t, a, "anna").ID)
	exchange(t, a, b)
	if phoneCount(t, b) != 0 {
		t.Errorf("deleted on the other panel, the phone here lived on (%d)", phoneCount(t, b))
	}
}

func TestPhonesPerAccountAreBounded(t *testing.T) {
	ctx := context.Background()
	st := panelStore(t, "aaaa")
	id, _ := st.CreateUser(ctx, "robin", "", "a-long-enough-passphrase", []string{"admin"})
	other, _ := st.CreateUser(ctx, "anna", "", "another-long-passphrase", []string{"household"})
	for i := 0; i < MaxPhonesPerAccount; i++ {
		if _, _, err := st.CreatePhone(ctx, id, "p", ""); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, _, err := st.CreatePhone(ctx, id, "p", ""); !errors.Is(err, ErrTooManyPhones) {
		t.Errorf("one more than the bound: %v", err)
	}
	if _, _, err := st.CreatePhone(ctx, other, "p", ""); err != nil {
		t.Errorf("another account is bounded by this one's: %v", err)
	}
	mine, _ := st.Phones(ctx, other)
	all, _ := st.Phones(ctx, 0)
	if len(mine) != 1 || len(all) != MaxPhonesPerAccount+1 {
		t.Errorf("listed: %d of hers, %d in all", len(mine), len(all))
	}
}

func TestCleanPhoneName(t *testing.T) {
	for in, want := range map[string]string{
		"":                      "Phone",
		"  \n\t ":               "Phone",
		"Robin's  iPhone":       "Robin's iPhone",
		strings.Repeat("é", 70): strings.Repeat("é", MaxPhoneName),
	} {
		if got := CleanPhoneName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

/* Restored from a backup as disabled, an account loses its phones as it
 * does disabled by hand; and should a disabled account ever have one
 * left, its token gives nothing. */
func TestARestoredDisabledAccountLosesItsPhones(t *testing.T) {
	ctx := context.Background()
	st := panelStore(t, "aaaa")
	st.CreateUser(ctx, "admin", "", "a-long-enough-passphrase", []string{"admin"})
	anna, _ := st.CreateUser(ctx, "anna", "", "another-long-passphrase", []string{"household"})
	_, token, _ := st.CreatePhone(ctx, anna, "Anna's phone", "")
	users, err := st.ExportUsersForBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range users {
		if users[i].Username == "anna" {
			users[i].Disabled = true
		}
	}
	if err := st.ReplaceUsersFromBackup(ctx, users); err != nil {
		t.Fatal(err)
	}
	if phoneCount(t, st) != 0 {
		t.Error("restored disabled, the account kept its phone")
	}

	// The guard behind it: a disabled account's phone, however it came
	// to be left, is not given a session.
	st.SetDisabled(ctx, anna, false)
	_, token, _ = st.CreatePhone(ctx, anna, "Anna's phone", "")
	st.DB().Exec(`UPDATE users SET disabled = 1 WHERE id = ?`, anna)
	if _, _, err := st.PhoneByToken(ctx, token); !errors.Is(err, ErrNotFound) {
		t.Errorf("a disabled account's phone was found: %v", err)
	}
}

/* An account disabled between its sign-in and its phone being paired gets
 * no phone (review, 1.130.3): disabling had already removed its phones,
 * and one added after would come back with the account. */
func TestADisabledAccountIsNotPaired(t *testing.T) {
	ctx := context.Background()
	st := panelStore(t, "aaaa")
	st.CreateUser(ctx, "admin", "", "a-long-enough-passphrase", []string{"admin"})
	anna, _ := st.CreateUser(ctx, "anna", "", "another-long-passphrase", []string{"household"})
	st.SetDisabled(ctx, anna, true)
	if _, _, err := st.CreatePhone(ctx, anna, "Anna's phone", ""); !errors.Is(err, ErrAccountOff) {
		t.Errorf("paired a disabled account's phone: %v", err)
	}
	st.SetDisabled(ctx, anna, false)
	if phoneCount(t, st) != 0 {
		t.Error("enabling the account brought a phone")
	}
}

/* A phone's address for notifications (1.214.0): kept, listed for its
 * account, given up by another phone that held the same, forgotten when
 * Expo says it is gone, and gone with the phone. */
func TestAPhonesPushAddress(t *testing.T) {
	ctx := context.Background()
	s := panelStore(t, "bbbb")
	uid, _ := s.CreateUser(ctx, "anna", "Anna", "household pass 1", []string{"household"})
	a, _, _ := s.CreatePhone(ctx, uid, "old", "")
	b, _, _ := s.CreatePhone(ctx, uid, "new", "")
	s.SetPhonePush(ctx, a.ID, "ExponentPushToken[same]")
	s.SetPhonePush(ctx, b.ID, "ExponentPushToken[same]")
	ps, _ := s.PushPhones(ctx, uid)
	if len(ps) != 1 || ps[0].ID != b.ID {
		t.Fatalf("one phone, one buzz: %+v", ps)
	}
	if err := s.SetPhonePush(ctx, 999, "x"); err != ErrNotFound {
		t.Errorf("no such phone: %v", err)
	}
	s.ForgetPushToken(ctx, "ExponentPushToken[same]")
	if ps, _ := s.PushPhones(ctx, uid); len(ps) != 0 {
		t.Errorf("forgotten, still listed: %+v", ps)
	}
	s.SetPhonePush(ctx, b.ID, "ExponentPushToken[again]")
	s.DeletePhone(ctx, b.ID)
	if ps, _ := s.PushPhones(ctx, uid); len(ps) != 0 {
		t.Errorf("revoked, still listed: %+v", ps)
	}
}
