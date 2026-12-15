package api

import (
	"context"
	"testing"
	"time"
)

/* A session in use goes on (1.177.0, decisions 339-341): it ends an hour
 * (here SessionTTL) after it was last used, not after it was made; never
 * more than SessionMaxAge after it was made; and the browser's cookie is
 * moved with it. */
func TestASessionInUseGoesOn(t *testing.T) {
	api, st := phonePanel(t)
	c := &panelClient{t: t, h: api.Handler()}
	c.signIn("admin1", "admin pass 1")
	ctx := context.Background()
	expiry := func() (time.Time, time.Time) {
		var exp, made int64
		st.DB().QueryRow(`SELECT expires_at, created_at FROM sessions`).Scan(&exp, &made)
		return time.Unix(exp, 0), time.Unix(made, 0)
	}

	// Ten minutes from its end, and used: an hour from now again, the cookie too.
	st.DB().Exec(`UPDATE sessions SET expires_at = ?`, time.Now().Add(10*time.Minute).Unix())
	c.cookie.Expires = time.Time{} // so a cookie set again is seen
	if code, _ := c.do("GET", "/api/session", ""); code != 200 {
		t.Fatalf("%d", code)
	}
	exp, _ := expiry()
	if d := time.Until(exp); d < 59*time.Minute || d > time.Hour+time.Second {
		t.Fatalf("used, it ends in %v", d)
	}
	if c.cookie == nil || time.Until(c.cookie.Expires) < 59*time.Minute {
		t.Fatalf("the cookie was not moved with it: %v", c.cookie)
	}

	// Used again within the minute: not written again.
	st.DB().Exec(`UPDATE sessions SET expires_at = ?`, exp.Add(-30*time.Second).Unix())
	c.do("GET", "/api/session", "")
	if again, _ := expiry(); !again.Equal(exp.Add(-30 * time.Second)) {
		t.Errorf("moved for half a minute: %v", again)
	}

	// Near SessionMaxAge since it was made: no later than that.
	made := time.Now().Add(-SessionMaxAge + 20*time.Minute)
	st.DB().Exec(`UPDATE sessions SET created_at = ?, expires_at = ?`, made.Unix(), time.Now().Add(5*time.Minute).Unix())
	c.do("GET", "/api/session", "")
	if e, _ := expiry(); e.After(made.Add(SessionMaxAge).Add(time.Second)) {
		t.Errorf("beyond its most: ends %v, made %v", e, made)
	}

	// Not used for longer than it lasts: gone, as before.
	st.DB().Exec(`UPDATE sessions SET expires_at = ?`, time.Now().Add(-time.Second).Unix())
	if code, _ := c.do("GET", "/api/session", ""); code != 401 {
		t.Errorf("an ended session still works: %d", code)
	}

	// Never shortened by a later request asking for less.
	c.signIn("admin1", "admin pass 1")
	far := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	var fp string
	st.DB().QueryRow(`SELECT token_fp FROM sessions`).Scan(&fp)
	st.DB().Exec(`UPDATE sessions SET expires_at = ?`, far.Unix())
	st.ExtendSession(ctx, fp, time.Now().Add(time.Hour))
	if e, _ := expiry(); !e.Equal(far) {
		t.Errorf("shortened: %v", e)
	}
}
