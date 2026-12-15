package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"panel/internal/store"
)

/* Managing another panel through this one (1.114.0; decisions 89-92):
 * two real panels, their own TLS ports, the paired link between them. */

func sharePanels(t *testing.T, a, b *testPanel) {
	t.Helper()
	pairPanels(t, a, b)
	shown := shareCode(t, b, a)
	code, out := a.c.do("POST", "/api/fleet/peers/"+b.fp()+"/share",
		`{"code":"`+shown+`","keep":{"account/admin1":"here","account/watcher":"here"}}`)
	if code != 200 {
		t.Fatalf("sharing: %d %v", code, out)
	}
}

func TestAnotherPanelIsManagedThroughThisOne(t *testing.T) {
	a, b := twoPanels(t)
	ctx := context.Background()
	sharePanels(t, a, b)
	via := "/peer/" + b.fp()

	// Who am I, there: the same account, with that panel's grants.
	code, out := a.c.do("GET", via+"/api/session", "")
	if code != 200 || out["user"].(map[string]any)["username"] != "admin1" {
		t.Fatalf("who am I on B: %d %v", code, out)
	}
	// A change there lands there, and its trail says through which panel.
	code, out = a.c.do("POST", via+"/api/users", `{"username":"madeviaa","password":"a long enough pass 1","roles":["auditor"]}`)
	if code != 200 && code != 201 {
		t.Fatalf("an account made on B through A: %d %v", code, out)
	}
	if hasUser(t, b.st, "madeviaa") == nil {
		t.Fatal("the account was not made on B")
	}
	es, _ := b.st.ListAudit(ctx, store.AuditQuery{Limit: 50})
	found := false
	for _, e := range es {
		if e.Target == "madeviaa" && e.Actor == "admin1" && strings.HasPrefix(e.RemoteAddr, "via ") {
			found = true
		}
	}
	if !found {
		t.Error("B's audit trail does not say the change came via A")
	}
	// This panel's CSRF token is still asked for.
	saved := a.c.csrf
	a.c.csrf = "wrong"
	if code, _ := a.c.do("POST", via+"/api/users", `{"username":"nocsrf","password":"a long enough pass 1","roles":["auditor"]}`); code != 403 {
		t.Errorf("a change without this panel's token: %d", code)
	}
	a.c.csrf = saved
	// Not signing in or out there, and not on to a third panel.
	for _, bad := range []struct{ method, path string }{
		{"DELETE", via + "/api/session"}, {"POST", via + "/api/session"},
		{"GET", via + "/peer/" + a.fp() + "/api/session"}, {"GET", via + "/index.html"},
	} {
		if code, _ := a.c.do(bad.method, bad.path, `{}`); code != 404 {
			t.Errorf("%s %s through A: %d", bad.method, bad.path, code)
		}
	}
	// What the account may do there: an operator may not make accounts on B.
	w := &panelClient{t: t, h: a.srv.Handler()}
	w.signIn("watcher", "watcher pass 1")
	if code, _ := w.do("GET", via+"/api/session", ""); code != 200 {
		t.Errorf("the operator cannot reach B: %d", code)
	}
	if code, _ := w.do("POST", via+"/api/users", `{"username":"opmade","password":"a long enough pass 1","roles":["auditor"]}`); code != 403 {
		t.Errorf("an operator made an account on B through A: %d", code)
	}
	// An account disabled on B is not let in there, whatever A says.
	b.st.SetDisabled(ctx, hasUser(t, b.st, "watcher").ID, true)
	if code, _ := w.do("GET", via+"/api/session", ""); code != 403 {
		t.Errorf("an account disabled on B reached it through A: %d", code)
	}

	// Sharing stopped: no way through any more, from either side.
	b.c.do("DELETE", "/api/fleet/peers/"+a.fp()+"/share", "")
	if code, _ := a.c.do("GET", via+"/api/session", ""); code != 404 {
		t.Errorf("B managed through A after sharing stopped: %d", code)
	}
}

// A panel that only sees another cannot manage it, nor be managed by it.
func TestAPanelThatOnlySeesCannotManage(t *testing.T) {
	a, b := twoPanels(t)
	ctx := context.Background()
	pairPanels(t, a, b)
	if code, _ := a.c.do("GET", "/peer/"+b.fp()+"/api/session", ""); code != 404 {
		t.Errorf("managed through a pairing that only sees: %d", code)
	}
	// Even if A's side claims to share, B's does not: B refuses.
	a.st.SetPeerShare(ctx, b.fp(), "accounts")
	if code, _ := a.c.do("GET", "/peer/"+b.fp()+"/api/session", ""); code != 403 {
		t.Errorf("B took A's word without sharing accounts with it: %d", code)
	}
}

// The pages' event stream comes through as it happens, not when it ends.
func TestTheEventStreamComesThroughAsItHappens(t *testing.T) {
	a, b := twoPanels(t)
	sharePanels(t, a, b)
	req, _ := http.NewRequest("GET", "https://"+a.addr+"/peer/"+b.fp()+"/api/events?ch=core.fleet", nil)
	req.AddCookie(a.c.cookie)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := a.ts.Client().Do(req.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("the stream through A: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	// Something happens on B: it arrives while the stream is open.
	go func() {
		time.Sleep(300 * time.Millisecond)
		b.srv.fleetChanged()
	}()
	buf := make([]byte, 4096)
	got := ""
	for !strings.Contains(got, "changed") {
		n, err := resp.Body.Read(buf)
		if err != nil {
			t.Fatalf("the stream ended or stalled before B's event arrived: %v (had %q)", err, got)
		}
		got += string(buf[:n])
	}
}

/* Review (1.114.0): paths the mux would clean into something else are
 * refused, on the way through; an open stream ends when sharing does; and
 * the broker is given the carrying panel's address, which its checks
 * against cutting off the person making a change can read -- while the
 * trail still says "via". */
func TestTheWayThroughIsNarrow(t *testing.T) {
	a, b := twoPanels(t)
	sharePanels(t, a, b)
	via := "/peer/" + b.fp()
	for _, bad := range []struct{ method, path string }{
		{"GET", via + "/api/%2e%2e/peer/" + a.fp() + "/api/session"},
		{"DELETE", via + "/api//session"},
		{"DELETE", via + "/api/./session"},
		{"GET", via + "/api/%2fsession"},
	} {
		// Refused, or sent to the cleaned path to be asked again (the mux's 301).
		if code, _ := a.c.do(bad.method, bad.path, `{}`); code != 404 && code != 301 {
			t.Errorf("%s %s: %d, not refused", bad.method, bad.path, code)
		}
	}
	r := httptest.NewRequest("GET", "/api/x", nil)
	r = r.WithContext(context.WithValue(r.Context(), vouchedKey{}, &vouched{via: "router", addr: "192.168.1.1"}))
	if got := b.srv.clientIP(r); got != "192.168.1.1" {
		t.Errorf("the broker is given %q as the address", got)
	}
}

func TestAnOpenStreamEndsWhenSharingDoes(t *testing.T) {
	a, b := twoPanels(t)
	sharePanels(t, a, b)
	req, _ := http.NewRequest("GET", "https://"+a.addr+"/peer/"+b.fp()+"/api/events?ch=core.fleet", nil)
	req.AddCookie(a.c.cookie)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	resp, err := a.ts.Client().Do(req.WithContext(ctx))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", err, resp)
	}
	defer resp.Body.Close()
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, resp.Body)
		done <- err
	}()
	time.Sleep(300 * time.Millisecond)
	b.c.do("DELETE", "/api/fleet/peers/"+a.fp()+"/share", "")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("the stream through A stayed open after sharing stopped")
	}
}

// The path check itself, without the mux's redirects in front of it.
func TestOnlyCleanPathsGoThrough(t *testing.T) {
	for _, c := range []struct {
		method, path, escaped string
		ok                    bool
	}{
		{"GET", "/api/users", "/api/users", true},
		{"GET", "/modules/net/index.js", "/modules/net/index.js", true},
		{"GET", "/api/session", "/api/session", true},
		{"DELETE", "/api/session", "/api/session", false},
		{"POST", "/api/session", "/api/session", false},
		// A phone's token is for the panel it was given by (review, 1.130.3).
		{"POST", "/api/session/device", "/api/session/device", false},
		{"DELETE", "/api//session", "/api//session", false},
		{"GET", "/api/../peer/x/api/session", "/api/%2e%2e/peer/x/api/session", false},
		{"GET", "/api/a/session", "/api/a%2fsession", false},
		{"GET", "/index.html", "/index.html", false},
		{"GET", "/peer/x/api/users", "/peer/x/api/users", false},
	} {
		if got := peerPathAllowed(c.method, c.path, c.escaped); got != c.ok {
			t.Errorf("%s %s (%s): %v", c.method, c.path, c.escaped, got)
		}
	}
}

/* A panel too old to be managed is refused here, by its facts, with a
 * sentence -- not carried, to answer with a 404 of its own that the page
 * could not read (1.114.1, seen on the operator's Pis). */
func TestAPanelTooOldToBeManagedIsSaidSo(t *testing.T) {
	a, b := twoPanels(t)
	ctx := context.Background()
	sharePanels(t, a, b)
	old := `{"v":1,"name":"raspberrypi","version":"1.113.0","features":["accounts"]}`
	a.st.PeerSeen(ctx, b.fp(), "", "", old, time.Now())
	code, out := a.c.do("GET", "/peer/"+b.fp()+"/api/session", "")
	msg, _ := out["error"].(map[string]any)["message"].(string)
	if code != 409 || !strings.Contains(msg, "1.113.0") || !strings.Contains(msg, "1.114.1") {
		t.Errorf("a panel too old: %d %v", code, out)
	}
	_, list := a.c.do("GET", "/api/fleet", "")
	if row := list["paired"].([]any)[0].(map[string]any); row["can_manage"] == true {
		t.Errorf("a panel too old is offered to manage: %v", row)
	}
}
