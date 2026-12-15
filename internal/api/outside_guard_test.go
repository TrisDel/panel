package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// outsideHome is a panel joined to the relay with From outside on, and a browser from outside.
func outsideHome(t *testing.T) (*relayWorld, *testPanel, *http.Client) {
	t.Helper()
	w := newRelayWorld(t)
	home := mkTestPanel(t)
	w.onRelay(t, home, "home.example.com")
	if code, out := home.c.do("POST", "/api/relay/join", `{"code":"`+w.code(t)+`"}`); code != 200 {
		t.Fatalf("joining: %d %v", code, out)
	}
	if code, out := home.c.do("POST", "/api/relay/outside", `{"on":true}`); code != 200 {
		t.Fatalf("switching on: %d %v", code, out)
	}
	return w, home, w.outside("home.example.com")
}

/* Five failures from outside lock the account from outside only: at home
 * it signs in as usual, a success at home does not unlock the outside,
 * and a new password does (decision 248). */
func TestFromOutsideALockLeavesHomeAlone(t *testing.T) {
	_, home, b := outsideHome(t)
	base := "https://home.example.com"
	for i := 0; i < 5; i++ {
		if code, out := call(t, b, "POST", base+"/api/session", `{"username":"admin1","password":"wrong"}`, nil); errCode(out) != "bad_credentials" {
			t.Fatalf("failure %d: %d %v", i+1, code, out)
		}
	}
	code, out := call(t, b, "POST", base+"/api/session", `{"username":"admin1","password":"admin pass 1"}`, nil)
	if code != 401 || errCode(out) != "locked" {
		t.Fatalf("from outside after five: %d %v", code, out)
	}
	// At home: as usual.
	c := &panelClient{t: t, h: home.srv.Handler()}
	if code, out = c.do("POST", "/api/session", `{"username":"admin1","password":"admin pass 1"}`); code != 200 {
		t.Fatalf("at home: %d %v", code, out)
	}
	// Still locked from outside.
	if _, out = call(t, b, "POST", base+"/api/session", `{"username":"admin1","password":"admin pass 1"}`, nil); errCode(out) != "locked" {
		t.Errorf("a sign-in at home unlocked the outside: %v", out)
	}
	// Home's own lock is home's: five failures at home lock home, not the outside's count.
	u, _ := home.st.GetUser(context.Background(), userID(t, home.st, "admin1"))
	if u.LockedUntil != nil && u.LockedUntil.After(time.Now()) {
		t.Error("failures from outside locked the account at home")
	}
	// A new password clears both.
	home.st.SetPassword(context.Background(), userID(t, home.st, "admin1"), "a new password 2")
	if _, out = call(t, b, "POST", base+"/api/session", `{"username":"admin1","password":"a new password 2"}`, nil); errCode(out) != "second_factor_needed" {
		t.Errorf("after a new password, from outside: %v", out)
	}
}

/* A code is good once (decision 249): the same code again is refused and
 * said so, the next one is let in; so is the code that set it up. */
func TestACodeIsGoodOnce(t *testing.T) {
	p := mkTestPanel(t)
	_, out := p.c.do("POST", "/api/session/totp", "")
	key := stripSpaces(out["key"].(string))
	if code, out := p.c.do("POST", "/api/session/totp/confirm", `{"code":"`+totpNow(key)+`"}`); code != 200 {
		t.Fatalf("confirming: %d %v", code, out)
	}
	// Asked at home too (decision 376): the codes are what is being tested here.
	if err := p.st.SetTOTPHomeAsk(context.Background(), userID(t, p.st, "admin1"), true); err != nil {
		t.Fatal(err)
	}
	c := &panelClient{t: t, h: p.srv.Handler()}
	// The code that set it up does not sign in.
	if code, out := c.do("POST", "/api/session", `{"username":"admin1","password":"admin pass 1","totp":"`+totpNow(key)+`"}`); errCode(out) != "totp_used" {
		t.Errorf("the setting-up code signed in: %d %v", code, out)
	}
	if code, out := c.do("POST", "/api/session", `{"username":"admin1","password":"admin pass 1","totp":"`+totpAt(key, 1)+`"}`); code != 200 {
		t.Fatalf("the next code: %d %v", code, out)
	}
	if code, out := c.do("POST", "/api/session", `{"username":"admin1","password":"admin pass 1","totp":"`+totpAt(key, 1)+`"}`); code != 401 || errCode(out) != "totp_used" {
		t.Errorf("the same code again: %d %v", code, out)
	}
	// Not the one before it either: only later steps.
	if code, out := c.do("POST", "/api/session", `{"username":"admin1","password":"admin pass 1","totp":"`+totpAt(key, -1)+`"}`); code == 200 {
		t.Errorf("an earlier code after a later one: %d %v", code, out)
	}
}

func stripSpaces(s string) string {
	out := []byte{}
	for i := 0; i < len(s); i++ {
		if s[i] != ' ' {
			out = append(out, s[i])
		}
	}
	return string(out)
}

/* Ten failed sign-ins from one address in an hour, from outside, and the
 * relay drops that address before it reaches home; the card says so; an
 * administrator lets it through (decision 250). Failures at home do not
 * count. */
func TestRepeatedFailuresFromOutsideBlockTheAddress(t *testing.T) {
	w, home, b := outsideHome(t)
	base := "https://home.example.com"
	// The per-minute sign-in limit out of the way: this counts what the relay is told.
	home.srv.logins = newRateLimiter(1000, time.Minute)
	// At home, from the same address, many: nothing counted, nothing blocked.
	for i := 0; i < relayBlockAfter+2; i++ {
		req := httptest.NewRequest("POST", "/api/session", strings.NewReader(`{"username":"nobody","password":"x"}`))
		req.RemoteAddr = "127.0.0.1:5000"
		req.Header.Set("Content-Type", "application/json")
		home.srv.Handler().ServeHTTP(httptest.NewRecorder(), req)
	}
	if rs := home.srv.relayReady(); len(rs.blocks) != 0 || len(rs.fails) != 0 {
		t.Fatalf("failures at home counted: %v %v", rs.fails, rs.blocks)
	}
	for i := 0; i < 10; i++ {
		if code, _ := call(t, b, "POST", base+"/api/session", `{"username":"nobody","password":"x"}`, nil); code != 401 {
			t.Fatalf("failure %d: %d", i+1, code)
		}
	}
	waitUntil(t, "blocked at the relay", func() bool { return !w.srv.Blocked("home.example.com")["127.0.0.1"].IsZero() })
	until := w.srv.Blocked("home.example.com")["127.0.0.1"]
	if d := time.Until(until); d < 59*time.Minute || d > 61*time.Minute {
		t.Errorf("blocked for %s, not an hour", d)
	}
	if _, err := w.browse("home.example.com", "/api/session"); err == nil {
		t.Error("a blocked address reached the panel")
	}
	_, view := home.c.do("GET", "/api/relay", "")
	bl, _ := view["blocked"].([]any)
	if len(bl) != 1 || bl[0].(map[string]any)["address"] != "127.0.0.1" {
		t.Errorf("the card's blocked: %v", view["blocked"])
	}
	if code, out := home.c.do("POST", "/api/relay/unblock", `{"address":"127.0.0.1"}`); code != 200 {
		t.Fatalf("letting it through: %d %v", code, out)
	}
	waitUntil(t, "let through", func() bool { return w.srv.Blocked("home.example.com")["127.0.0.1"].IsZero() })
	if _, err := w.browse("home.example.com", "/api/session"); err != nil {
		t.Errorf("let through, still dropped: %v", err)
	}
	if code, _ := home.c.do("POST", "/api/relay/unblock", `{"address":"127.0.0.1"}`); code != 409 {
		t.Errorf("let through twice: %d", code)
	}
}

// Each time again, twice as long, up to a day.
func TestABlockDoublesUpToADay(t *testing.T) {
	_, home, _ := outsideHome(t)
	rs := home.srv.relayReady()
	want := []time.Duration{time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 16 * time.Hour, 24 * time.Hour, 24 * time.Hour}
	for n, d := range want {
		for i := 0; i < relayBlockAfter; i++ {
			home.srv.relayFailed("203.0.113.9")
		}
		rs.mu.Lock()
		got := time.Until(rs.blocks["203.0.113.9"].until)
		rs.mu.Unlock()
		if got < d-time.Minute || got > d+time.Minute {
			t.Errorf("block %d: %s, want %s", n+1, got, d)
		}
		/* While blocked, more of the same counts for nothing (1.199.6):
		 * what was in flight is not a block again. */
		for i := 0; i < 3*relayBlockAfter; i++ {
			home.srv.relayFailed("203.0.113.9")
		}
		rs.mu.Lock()
		if again := time.Until(rs.blocks["203.0.113.9"].until); again > got+time.Minute {
			t.Errorf("block %d grew while it held: %s", n+1, again)
		}
		// The block ran out; the next time is the next block.
		b := rs.blocks["203.0.113.9"]
		b.until = time.Now().Add(-time.Second)
		rs.blocks["203.0.113.9"] = b
		rs.mu.Unlock()
	}
	// Nine is not ten.
	for i := 0; i < relayBlockAfter-1; i++ {
		home.srv.relayFailed("198.51.100.4")
	}
	rs.mu.Lock()
	_, blocked := rs.blocks["198.51.100.4"]
	rs.mu.Unlock()
	if blocked {
		t.Error("blocked after nine")
	}
}

/* A sign-in from outside that succeeds starts the outside's count again:
 * four failures, a success, then one more failure does not lock it. */
func TestASuccessFromOutsideStartsItsCountAgain(t *testing.T) {
	_, home, b := outsideHome(t)
	const seed = "JBSWY3DPEHPK3PXP"
	home.st.EnrolTOTP(context.Background(), userID(t, home.st, "admin1"), seed)
	base := "https://home.example.com"
	for i := 0; i < 4; i++ {
		call(t, b, "POST", base+"/api/session", `{"username":"admin1","password":"wrong"}`, nil)
	}
	if code, out := call(t, b, "POST", base+"/api/session", `{"username":"admin1","password":"admin pass 1","totp":"`+totpNow(seed)+`"}`, nil); code != 200 {
		t.Fatalf("the success: %d %v", code, out)
	}
	call(t, b, "POST", base+"/api/session", `{"username":"admin1","password":"wrong"}`, nil)
	if code, out := call(t, b, "POST", base+"/api/session", `{"username":"admin1","password":"admin pass 1","totp":"`+totpAt(seed, 1)+`"}`, nil); code != 200 {
		t.Errorf("locked after one failure since a success: %d %v", code, out)
	}
}
