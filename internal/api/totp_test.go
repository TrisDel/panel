package api

import (
	"context"
	"strings"
	"testing"
	"time"
)

/* A second factor set up from the page (decisions 245-247): a key shown
 * once, as a QR code and in fours; kept only when a code from it comes
 * back; the session it was done in proved by it; asked at the next
 * sign-in; removed with a code by its owner, and by an administrator for a
 * lost phone -- and what it proved goes with it. */
func TestASecondFactorIsSetUpFromThePage(t *testing.T) {
	p := mkTestPanel(t)
	ctx := context.Background()
	admin := userID(t, p.st, "admin1")

	code, out := p.c.do("POST", "/api/session/totp", "")
	if code != 200 {
		t.Fatalf("begin: %d %v", code, out)
	}
	key := strings.ReplaceAll(out["key"].(string), " ", "")
	if len(key) != 32 || !strings.Contains(out["uri"].(string), "admin1") || len(out["qr"].([]any)) < 21 {
		t.Errorf("what was shown: %v", out)
	}
	if u, _ := p.st.GetUser(ctx, admin); u.TOTPEnabled {
		t.Error("kept before a code came back")
	}
	if code, out = p.c.do("POST", "/api/session/totp/confirm", `{"code":"000000"}`); code != 400 || errCode(out) != "totp_invalid" {
		t.Errorf("a wrong code: %d %v", code, out)
	}
	if code, out = p.c.do("POST", "/api/session/totp/confirm", `{"code":"`+totpNow(key)+`"}`); code != 200 {
		t.Fatalf("confirming: %d %v", code, out)
	}
	if u, _ := p.st.GetUser(ctx, admin); !u.TOTPEnabled {
		t.Fatal("not kept")
	}
	sess, _, _ := p.st.LookupSession(ctx, p.c.cookie.Value)
	if sess == nil || !sess.SecondFactor {
		t.Error("the session it was set up in is not proved by it")
	}
	if code, _ = p.c.do("POST", "/api/session/totp", ""); code != 409 {
		t.Errorf("a second one begun: %d", code)
	}
	// At home the next sign-in does not ask for it (decision 247); see totp_home_test.go.
	c2 := &panelClient{t: t, h: p.srv.Handler()}
	if code, out = c2.do("POST", "/api/session", `{"username":"admin1","password":"admin pass 1"}`); code != 200 {
		t.Errorf("signing in at home after: %d %v", code, out)
	}

	// Its owner removes it, with a code; without one, not.
	if code, out = p.c.do("POST", "/api/session/totp/remove", `{"code":"000000"}`); code != 400 {
		t.Errorf("removed with a wrong code: %d %v", code, out)
	}
	if code, out = p.c.do("POST", "/api/session/totp/remove", `{"code":"`+totpAt(key, 1)+`"}`); code != 200 {
		t.Fatalf("removing: %d %v", code, out)
	}
	if u, _ := p.st.GetUser(ctx, admin); u.TOTPEnabled {
		t.Error("still on")
	}
	if sess, _, _ := p.st.LookupSession(ctx, p.c.cookie.Value); sess.SecondFactor {
		t.Error("its session still counts as proved by a factor removed")
	}

	// The watcher sets one up; it may not remove the admin's; the admin removes the watcher's.
	w := &panelClient{t: t, h: p.srv.Handler()}
	w.signIn("watcher", "watcher pass 1")
	_, out = w.do("POST", "/api/session/totp", "")
	wkey := strings.ReplaceAll(out["key"].(string), " ", "")
	if code, out = w.do("POST", "/api/session/totp/confirm", `{"code":"`+totpNow(wkey)+`"}`); code != 200 {
		t.Fatalf("the watcher's: %d %v", code, out)
	}
	if code, _ = w.do("POST", "/api/users/"+itoa(admin)+"/totp/remove", ""); code != 403 {
		t.Errorf("a watcher removed somebody's: %d", code)
	}
	watcher := userID(t, p.st, "watcher")
	if code, out = p.c.do("POST", "/api/users/"+itoa(watcher)+"/totp/remove", ""); code != 200 {
		t.Fatalf("the admin removing it: %d %v", code, out)
	}
	if u, _ := p.st.GetUser(ctx, watcher); u.TOTPEnabled {
		t.Error("the watcher's is still on")
	}
	if code, _ = p.c.do("POST", "/api/users/"+itoa(watcher)+"/totp/remove", ""); code != 409 {
		t.Errorf("removed twice: %d", code)
	}
}

// A key shown and not confirmed in time is gone.
func TestASecondFactorKeyRunsOut(t *testing.T) {
	p := mkTestPanel(t)
	_, out := p.c.do("POST", "/api/session/totp", "")
	key := strings.ReplaceAll(out["key"].(string), " ", "")
	id := userID(t, p.st, "admin1")
	pend, _ := p.srv.totpSetups.get(id)
	pend.until = time.Now().Add(-time.Second)
	p.srv.totpSetups.put(id, pend)
	if code, out := p.c.do("POST", "/api/session/totp/confirm", `{"code":"`+totpNow(key)+`"}`); code != 409 {
		t.Errorf("confirmed after it ran out: %d %v", code, out)
	}
}
