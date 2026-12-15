package api

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* Phones (1.130.0; decisions 169-174), API side: signing in pairs a phone,
 * its token is swapped for an ordinary session, and revoking it ends both. */

func phonePanel(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	st.CreateUser(ctx, "admin1", "", "admin pass 1", []string{"admin"})
	st.CreateUser(ctx, "anna", "Anna", "household pass 1", []string{"household"})
	st.CreateUser(ctx, "bram", "Bram", "household pass 2", []string{"household"})
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	return New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, log.New(io.Discard, "", 0)),
		UpgradeDir: t.TempDir(), BlocklistDir: t.TempDir(), Logger: log.New(io.Discard, "", 0),
		CookieName: "s", SessionTTL: 3600e9}), st
}

// pairPhone signs in with a device and returns the phone's id and token.
func pairPhone(t *testing.T, c *panelClient, user, pw, name string) (int64, string) {
	t.Helper()
	code, got := c.do("POST", "/api/session",
		`{"username":"`+user+`","password":"`+pw+`","device":{"name":"`+name+`"}}`)
	if code != 200 {
		t.Fatalf("pairing as %s: %d %v", user, code, got)
	}
	c.csrf, _ = got["csrf"].(string)
	ph, _ := got["phone"].(map[string]any)
	token, _ := ph["token"].(string)
	if ph == nil || token == "" || ph["name"] != name {
		t.Fatalf("no phone in the answer: %v", got)
	}
	if _, ok := got["addresses"].([]any); !ok {
		t.Errorf("no addresses to try: %v", got)
	}
	return int64(ph["id"].(float64)), token
}

// fromToken asks for a session with a phone's token, as the app does.
func fromToken(t *testing.T, api *Server, token string) (*panelClient, int, map[string]any) {
	t.Helper()
	c := &panelClient{t: t, h: api.Handler()}
	code, got := c.do("POST", "/api/session/device", `{"token":"`+token+`"}`)
	if code == 200 {
		c.csrf, _ = got["csrf"].(string)
	}
	return c, code, got
}

func TestSigningInPairsAPhoneAndItsTokenGivesASession(t *testing.T) {
	api, _ := phonePanel(t)

	// A browser signing in is answered as before: no phone.
	browser := &panelClient{t: t, h: api.Handler()}
	if got := browser.signIn("admin1", "admin pass 1"); got["phone"] != nil || got["addresses"] != nil {
		t.Errorf("a browser was given a phone: %v", got)
	}

	app := &panelClient{t: t, h: api.Handler()}
	id, token := pairPhone(t, app, "anna", "household pass 1", "Anna's iPhone")

	// Later: the token, swapped for an ordinary session, which does what
	// her browser's would -- read, and change with the CSRF token.
	later, code, got := fromToken(t, api, token)
	if code != 200 || got["csrf"] == "" || later.cookie == nil {
		t.Fatalf("a session from the token: %d %v", code, got)
	}
	if ph, _ := got["phone"].(map[string]any); ph == nil || int64(ph["id"].(float64)) != id || ph["token"] != nil {
		t.Errorf("the phone, as answered (never its token again): %v", got["phone"])
	}
	if code, who := later.do("GET", "/api/session", ""); code != 200 || who["user"].(map[string]any)["username"] != "anna" {
		t.Errorf("who am I, from the phone: %d %v", code, who)
	}
	if code, _ := later.do("GET", "/api/household", ""); code != 200 {
		t.Errorf("her page, from the phone: %d", code)
	}
	if code, _ := later.do("GET", "/api/users", ""); code != 403 {
		t.Errorf("the phone has more than her grants: %d", code)
	}
	if code, _ := later.do("PUT", "/api/prefs/core", `{"home":{"edited":true,"cards":[]}}`); code != 200 {
		t.Errorf("a change from the phone, with its CSRF token: %d", code)
	}
	later.csrf = ""
	if code, _ := later.do("PUT", "/api/prefs/core", `{}`); code != 403 {
		t.Errorf("a change from the phone without the CSRF token: %d", code)
	}

	// Her list: this phone, marked as the one asking.
	_, list := later.do("GET", "/api/phones", "")
	rows, _ := list["phones"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["this"] != true || rows[0].(map[string]any)["token"] != nil {
		t.Errorf("her phones: %v", list)
	}
}

func TestATokenNobodyHoldsIsRefused(t *testing.T) {
	api, _ := phonePanel(t)
	for _, body := range []string{`{"token":"nope"}`, `{"token":""}`, `{}`} {
		c := &panelClient{t: t, h: api.Handler()}
		if code, got := c.do("POST", "/api/session/device", body); code != 401 || got["error"].(map[string]any)["code"] != "phone_not_paired" || c.cookie != nil {
			t.Errorf("%s: %d %v", body, code, got)
		}
	}
	// Unknown fields are refused, as signing in refuses them.
	c := &panelClient{t: t, h: api.Handler()}
	if code, _ := c.do("POST", "/api/session/device", `{"token":"x","password":"y"}`); code != 400 {
		t.Errorf("an unknown field: %d", code)
	}
}

/* The second factor is asked when pairing, as signing in asks it, and not
 * when the token is swapped: the token is what passing it gave. */
func TestTheSecondFactorIsAskedWhenPairing(t *testing.T) {
	api, st := phonePanel(t)
	ctx := context.Background()
	const seed = "JBSWY3DPEHPK3PXP"
	if err := st.EnrolTOTP(ctx, userID(t, st, "anna"), seed); err != nil {
		t.Fatal(err)
	}
	// Asked at home too, for this account (1.187.0): the phone is paired by its code.
	if err := st.SetTOTPHomeAsk(ctx, userID(t, st, "anna"), true); err != nil {
		t.Fatal(err)
	}
	c := &panelClient{t: t, h: api.Handler()}
	code, got := c.do("POST", "/api/session",
		`{"username":"anna","password":"household pass 1","device":{"name":"x"}}`)
	if code != 401 || got["phone"] != nil || got["error"].(map[string]any)["code"] != "totp_required" {
		t.Fatalf("paired without the second factor: %d %v", code, got)
	}
	if ps, _ := st.Phones(ctx, 0); len(ps) != 0 {
		t.Errorf("a phone was kept for a sign-in that failed: %v", ps)
	}
	code, got = c.do("POST", "/api/session",
		`{"username":"anna","password":"household pass 1","totp":"`+totpNow(seed)+`","device":{"name":"x"}}`)
	ph, _ := got["phone"].(map[string]any)
	if code != 200 || ph == nil {
		t.Fatalf("pairing with the second factor: %d %v", code, got)
	}
	if _, code, got := fromToken(t, api, ph["token"].(string)); code != 200 {
		t.Errorf("the token asked for the second factor again: %d %v", code, got)
	}
}

// totpNow is RFC 6238's code for now, written out so the test does not
// lean on the code it checks.
func totpNow(seed string) string { return totpAt(seed, 0) }

/* totpAt is the code steps steps from now: a code is good once (1.153.0),
 * so a test signing in twice gives the next one, as a person would. */
func totpAt(seed string, steps int) string {
	key, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(seed)
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(time.Now().Unix()/30+int64(steps)))
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	o := sum[len(sum)-1] & 0x0f
	n := binary.BigEndian.Uint32(sum[o:o+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", n%1000000)
}

func userID(t *testing.T, st *store.Store, name string) int64 {
	t.Helper()
	us, _ := st.ListUsers(context.Background())
	for _, u := range us {
		if u.Username == name {
			return u.ID
		}
	}
	t.Fatalf("no account %s", name)
	return 0
}

func TestRevokingAPhone(t *testing.T) {
	api, _ := phonePanel(t)
	app := &panelClient{t: t, h: api.Handler()}
	id, token := pairPhone(t, app, "anna", "household pass 1", "Anna's iPhone")
	later, _, _ := fromToken(t, api, token)
	browser := &panelClient{t: t, h: api.Handler()}
	browser.signIn("anna", "household pass 1")
	path := "/api/phones/" + strconv.FormatInt(id, 10)

	// Somebody else's phone: not without core.fleet.pair.
	bram := &panelClient{t: t, h: api.Handler()}
	bram.signIn("bram", "household pass 2")
	if code, _ := bram.do("DELETE", path, ""); code != 403 {
		t.Errorf("another household member revoked her phone: %d", code)
	}
	if _, list := bram.do("GET", "/api/phones", ""); len(list["phones"].([]any)) != 0 {
		t.Errorf("another household member sees her phones: %v", list)
	}
	// Everybody's, to an administrator.
	admin := &panelClient{t: t, h: api.Handler()}
	admin.signIn("admin1", "admin pass 1")
	_, list := admin.do("GET", "/api/phones", "")
	rows, _ := list["phones"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["username"] != "anna" || rows[0].(map[string]any)["this"] != false {
		t.Errorf("the administrator's list: %v", list)
	}

	// Her own, from the phone itself (the app's "forget this panel").
	if code, got := later.do("DELETE", path, ""); code != 200 {
		t.Fatalf("revoking her own phone: %d %v", code, got)
	}
	if code, _ := later.do("GET", "/api/session", ""); code != 401 {
		t.Errorf("the revoked phone's session lives on: %d", code)
	}
	if code, _ := app.do("GET", "/api/session", ""); code != 401 {
		t.Errorf("the session made when pairing lives on: %d", code)
	}
	if _, code, _ := fromToken(t, api, token); code != 401 {
		t.Errorf("the revoked phone's token still gives a session: %d", code)
	}
	if code, _ := browser.do("GET", "/api/session", ""); code != 200 {
		t.Errorf("her browser was signed out with the phone: %d", code)
	}

	// An administrator revokes another's.
	_, token2 := pairPhone(t, app, "anna", "household pass 1", "Anna's iPad")
	_, list = admin.do("GET", "/api/phones", "")
	id2 := int64(list["phones"].([]any)[0].(map[string]any)["id"].(float64))
	if code, _ := admin.do("DELETE", "/api/phones/"+strconv.FormatInt(id2, 10), ""); code != 200 {
		t.Errorf("an administrator revoking: %d", code)
	}
	if _, code, _ := fromToken(t, api, token2); code != 401 {
		t.Errorf("revoked by an administrator, the token works: %d", code)
	}
	if code, _ := admin.do("DELETE", "/api/phones/"+strconv.FormatInt(id2, 10), ""); code != 404 {
		t.Errorf("revoked twice: %d", code)
	}
}

func TestADisabledAccountsPhoneGetsNoSession(t *testing.T) {
	api, st := phonePanel(t)
	app := &panelClient{t: t, h: api.Handler()}
	_, token := pairPhone(t, app, "anna", "household pass 1", "Anna's iPhone")
	st.SetDisabled(context.Background(), userID(t, st, "anna"), true)
	if _, code, _ := fromToken(t, api, token); code != 401 {
		t.Errorf("a disabled account's phone got a session: %d", code)
	}
}

/* A phone signed in with the password the panel ships with is paired, and
 * may then do what that browser may: choose a new password, and nothing
 * else until it has. */
func TestAPhoneWithThePublishedPasswordMustChangeIt(t *testing.T) {
	api, st := phonePanel(t)
	ctx := context.Background()
	st.CreateUser(ctx, "admin0", "", store.PublishedPassword, []string{"admin"})
	st.FlagPasswords(ctx, []string{store.PublishedPassword})
	app := &panelClient{t: t, h: api.Handler()}
	_, token := pairPhone(t, app, "admin0", store.PublishedPassword, "iPhone")
	later, _, _ := fromToken(t, api, token)
	if code, got := later.do("GET", "/api/home", ""); code != 403 || got["error"].(map[string]any)["code"] != "password_change_required" {
		t.Errorf("Home before the password is changed: %d %v", code, got)
	}
	if code, _ := later.do("POST", "/api/session/password", `{"current":"panel","new":"a much better one 1"}`); code != 200 {
		t.Errorf("changing it from the phone: %d", code)
	}
	if code, _ := later.do("GET", "/api/home", ""); code != 200 {
		t.Errorf("Home after: %d", code)
	}
}

/* A token is guessed no faster than a password: the sign-in's limit,
 * shared with it, from one address. */
func TestTokensAreRateLimitedWithSignIns(t *testing.T) {
	api, _ := phonePanel(t)
	c := &panelClient{t: t, h: api.Handler()}
	for i := 0; i < 5; i++ {
		c.do("POST", "/api/session", `{"username":"anna","password":"wrong"}`)
	}
	for i := 0; i < 5; i++ {
		if code, _ := c.do("POST", "/api/session/device", `{"token":"guess"}`); code != 401 {
			t.Fatalf("attempt %d: %d", i+6, code)
		}
	}
	if code, _ := c.do("POST", "/api/session/device", `{"token":"guess"}`); code != 429 {
		t.Errorf("the eleventh attempt in a minute: %d", code)
	}
}
