package api

import (
	"context"
	"strings"
	"testing"
)

/* Share-only accounts through the web tier (1.119.0): made and removed by
 * an account that may manage the NAS, refused to one that may not; and a
 * panel account cannot then be given the same name. */
func TestShareOnlyAccountsThroughTheWebTier(t *testing.T) {
	srv, _, c, _, _ := homeFixture(t)
	// The viewer may see the NAS, and not manage it.
	if err := srv.cfg.Store.AddRoleGrants(context.Background(), "operator", []string{"nas.access"}); err != nil {
		t.Fatal(err)
	}
	c.signIn("admin1", "admin pass 1")
	if code, got := c.do("POST", "/api/share-accounts", `{"name":"tv","note":"Living-room TV","password":"tv pw 1"}`); code != 200 || got["ok"] != true {
		t.Fatalf("%d %v", code, got)
	}
	if code, got := c.do("POST", "/api/share-accounts", `{"name":"tv","password":"x"}`); code != 200 || got["ok"] != false ||
		!strings.Contains(got["problem"].(string), "already") {
		t.Errorf("made twice: %d %v", code, got)
	}
	code, got := c.do("GET", "/api/share-accounts", "")
	if code != 200 || len(got["accounts"].([]any)) != 1 {
		t.Fatalf("listed: %d %v", code, got)
	}
	code, got = c.do("POST", "/api/users", `{"username":"tv","password":"a long enough pass 1","roles":["auditor"]}`)
	if code != 409 || !strings.Contains(strings.ToLower(errText(got)), "share-only") {
		t.Errorf("a panel account with a share-only account's name: %d %v", code, got)
	}
	if code, got := c.do("POST", "/api/share-accounts/tv", `{"action":"password","password":"tv pw 2"}`); code != 200 || got["ok"] != true {
		t.Errorf("new password: %d %v", code, got)
	}
	if code, _ := c.do("POST", "/api/share-accounts/tv", `{"action":"remove"}`); code != 200 {
		t.Errorf("removing: %d", code)
	}
	if code, _ := c.do("POST", "/api/share-accounts/tv", `{"action":"remove"}`); code != 404 {
		t.Errorf("removing one not there: %d", code)
	}
	// Somebody who may not manage the NAS may do none of it.
	v := &panelClient{t: t, h: c.h}
	v.signIn("viewer", "viewer pass 1")
	if code, _ := v.do("GET", "/api/share-accounts", ""); code != 200 {
		t.Errorf("listed for an account that may see the NAS: %d", code)
	}
	if code, _ := v.do("POST", "/api/share-accounts", `{"name":"guest","password":"g"}`); code != 403 {
		t.Errorf("made by an account without nas.manage: %d", code)
	}
	if code, _ := v.do("POST", "/api/share-accounts/guest", `{"action":"remove"}`); code != 403 {
		t.Errorf("removed by an account without nas.manage: %d", code)
	}
}

func errText(m map[string]any) string {
	if e, ok := m["error"].(map[string]any); ok {
		s, _ := e["message"].(string)
		return s
	}
	return ""
}
