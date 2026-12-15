package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"panel/internal/nftconf"
)

// fakePlex answers /identity, claimed or not, and takes a claim code once.
type fakePlex struct {
	*httptest.Server
	mu      sync.Mutex
	claimed bool
	codes   []string
}

func newFakePlex(t *testing.T) *fakePlex {
	f := &fakePlex{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/identity":
			c := "0"
			if f.claimed {
				c = "1"
			}
			fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>`+"\n"+
				`<MediaContainer size="0" claimed="%s" machineIdentifier="abc123" version="1.43.4.10903-e5521bd8c"> </MediaContainer>`, c)
		case r.Method == http.MethodPost && r.URL.Path == "/myplex/claim":
			code := r.URL.Query().Get("token")
			f.codes = append(f.codes, code)
			if code != "claim-GoodCodeAbc123" || f.claimed {
				http.Error(w, "<Response code=\"400\"/>", http.StatusBadRequest)
				return
			}
			f.claimed = true
			fmt.Fprint(w, "<MyPlex/>")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

/* Plex (1.128.0): installed with its ports shut; a code that is not a
 * claim code refused before Plex is asked; one Plex refuses said, ports
 * still shut; the right one claims it, recorded, ports open; a server
 * claimed some other way recorded too. */
func TestPlexIsClaimedBeforeItsPortsOpen(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "plex")
	fp := newFakePlex(t)
	appsFixtureTweak = func(c *AppsConfig, o *appOps) {
		urls := map[string]string{}
		for k, v := range c.URLs {
			urls[k] = v
		}
		urls["plex"] = fp.URL
		c.URLs = urls
	}
	t.Cleanup(func() { appsFixtureTweak = nil })
	f := newAppsFixture(t, nil)
	f.on(t)
	j := f.job(t, "apps.install", map[string]any{"id": "plex"})
	if j.State != "done" {
		t.Fatalf("install: %s %s", j.Problem, stepTexts(j))
	}
	a := f.app(t, "plex")
	if a["set_up"] != false || a["web_path"] != "/web" || len(f.ports()) != 0 {
		t.Fatalf("before the claim: set_up %v, ports %v", a["set_up"], f.ports())
	}
	v, _ := f.reg.Lookup("apps.plex.claim")
	for _, bad := range []string{`{"code":"hello"}`, `{"code":"claim-x y"}`, `{}`} {
		if v.Validate([]byte(bad)) == nil {
			t.Errorf("%s taken", bad)
		}
	}
	if got := f.call(t, "apps.plex.claim", map[string]any{"code": "claim-OldCodeAbc123"}); got["ok"] != false ||
		!strings.Contains(fmt.Sprint(got["problem"]), "plex.tv/claim") {
		t.Errorf("a refused code: %v", got)
	}
	if len(f.ports()) != 0 || f.app(t, "plex")["set_up"] != false {
		t.Error("ports opened on a refused code")
	}
	if got := f.call(t, "apps.plex.claim", map[string]any{"code": "claim-GoodCodeAbc123"}); got["ok"] != true {
		t.Fatalf("claim: %v", got)
	}
	if strings.Join(fp.codes, ",") != "claim-OldCodeAbc123,claim-GoodCodeAbc123" {
		t.Errorf("Plex was sent %v", fp.codes)
	}
	if a := f.app(t, "plex"); a["set_up"] != true {
		t.Errorf("after the claim: %v", a["set_up"])
	}
	if p := strings.Join(f.ports(), " "); p != "tcp/32400/local" {
		t.Errorf("ports after the claim: %s", p)
	}
	b, _ := os.ReadFile(filepath.Join(f.dir, "apps", "plex.json"))
	if !strings.Contains(string(b), `"claimed": true`) || strings.Contains(string(b), "GoodCode") {
		t.Errorf("the record: %s", b)
	}
	// Claimed again: Plex is not asked, it is so already.
	f.call(t, "apps.plex.claim", map[string]any{"code": "claim-AnotherCode123"})
	if len(fp.codes) != 2 {
		t.Errorf("a claimed server was sent another code: %v", fp.codes)
	}
	// Claimed some other way: recorded when the page looks.
	os.Remove(filepath.Join(f.dir, "apps", "plex.json"))
	if a := f.app(t, "plex"); a["set_up"] != true {
		t.Errorf("claimed by itself, not recorded: %v", a)
	}
	if st, _ := f.app(t, "plex")["addon_state"].(map[string]any); st["unclaimed"] != nil {
		t.Errorf("a claimed Plex said unclaimed: %v", st)
	}

	/* Recorded, and Plex says it is not claimed any more (1.137.0,
	 * decision 195): said, so the page offers the link again; its port
	 * stays open; a new code claims it again. */
	fp.mu.Lock()
	fp.claimed = false
	fp.mu.Unlock()
	a = f.app(t, "plex")
	if st, _ := a["addon_state"].(map[string]any); st["unclaimed"] != true || a["set_up"] != true {
		t.Errorf("unclaimed in Plex, recorded claimed: %v", a)
	}
	if p := strings.Join(f.ports(), " "); p != "tcp/32400/local" {
		t.Errorf("ports while Plex says unclaimed: %s", p)
	}
	if got := f.call(t, "apps.plex.claim", map[string]any{"code": "claim-GoodCodeAbc123"}); got["ok"] != true {
		t.Fatalf("claimed again: %v", got)
	}
	if st, _ := f.app(t, "plex")["addon_state"].(map[string]any); st["unclaimed"] != nil {
		t.Errorf("still unclaimed after the new code: %v", st)
	}
}

/* Plex kept off the network's multicast (1.128.3, decision 165): its
 * account in the firewall's quiet list from before it first starts, for as
 * long as it is installed; Jellyfin, whose recipe does not ask it, not;
 * and gone when Plex is removed. */
func TestPlexIsKeptOffTheNetworksMulticast(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "plex,jellyfin")
	fp := newFakePlex(t)
	appsFixtureTweak = func(c *AppsConfig, o *appOps) {
		urls := map[string]string{}
		for k, v := range c.URLs {
			urls[k] = v
		}
		urls["plex"] = fp.URL
		c.URLs = urls
		c.LookupUID = func(name string) (string, error) {
			return map[string]string{"panel-plex": "997", "panel-jellyfin": "996"}[name], nil
		}
	}
	t.Cleanup(func() { appsFixtureTweak = nil })
	f := newAppsFixture(t, nil)
	f.on(t)
	quietBeforeStart := false
	f.gate.OnChange(func(context.Context, string, string) {
		started, _ := os.ReadFile(f.sc)
		if len(f.gate.QuietAll()) == 1 && !strings.Contains(string(started), "enable --now panel-plex.service") {
			quietBeforeStart = true
		}
	})
	for _, id := range []string{"plex", "jellyfin"} {
		if j := f.job(t, "apps.install", map[string]any{"id": id}); j.State != "done" {
			t.Fatalf("%s: %s %s", id, j.Problem, stepTexts(j))
		}
	}
	q := f.gate.QuietAll()
	if len(q) != 1 || q[0].UID != "997" || q[0].Name != "Plex" || q[0].Module != "apps" {
		t.Fatalf("quiet: %+v", q)
	}
	if !quietBeforeStart {
		t.Error("the firewall heard of it only after Plex had started")
	}
	// Before it is claimed, its ports shut, it is kept quiet all the same.
	if len(f.ports()) != 0 {
		t.Errorf("ports: %v", f.ports())
	}
	rs, _ := FirewallConfig{Gate: f.gate}.hostRulesetQuiet(nftconf.Ruleset{})
	var ids []string
	for _, r := range rs.Rules {
		if r.UID != "" {
			ids = append(ids, r.ID)
		}
	}
	if strings.Join(ids, " ") != "auto_quiet_997_m4 auto_quiet_997_m6 auto_quiet_997_b4" {
		t.Errorf("the base firewall's: %v", ids)
	}
	// And a router's, first in its output chain, ahead of the person's own.
	own := &nftconf.Ruleset{TableName: "filter", Rules: []nftconf.Rule{{ID: "mine", Action: "accept", Chain: "output"}}}
	if r := (FirewallConfig{Gate: f.gate}).withLocal(own).Rules; len(r) < 4 || r[0].ID != "auto_quiet_997_m4" || r[3].ID != "mine" {
		t.Errorf("a router's: %+v", r)
	}
	if j := f.job(t, "apps.remove", map[string]any{"id": "plex", "purge": true, "confirm": "plex"}); j.State != "done" {
		t.Fatalf("remove: %s", j.Problem)
	}
	if q := f.gate.QuietAll(); len(q) != 0 {
		t.Errorf("after removal: %+v", q)
	}
}
