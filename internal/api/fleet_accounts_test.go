package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"panel/internal/store"
)

/* Sharing accounts between two real panels (1.113.0; decisions 81-88):
 * their own databases, identities and TLS ports, as fleet_test.go's. */

func pairPanels(t *testing.T, a, b *testPanel) {
	t.Helper()
	_, out := b.c.do("POST", "/api/fleet/code", "")
	code, got := a.c.do("POST", "/api/fleet/pair", `{"address":"`+b.addr+`","fingerprint":"`+b.fp()+`","code":"`+out["code"].(string)+`"}`)
	if code != 200 {
		t.Fatalf("pairing: %d %v", code, got)
	}
}

func showPairCode(t *testing.T, p *testPanel) string {
	t.Helper()
	_, out := p.c.do("POST", "/api/fleet/code", "")
	return out["code"].(string)
}

// shareCode is a code shown on p to share accounts with other alone.
func shareCode(t *testing.T, p, other *testPanel) string {
	t.Helper()
	code, out := p.c.do("POST", "/api/fleet/code", `{"share_with":"`+other.fp()+`"}`)
	if code != 200 {
		t.Fatalf("a code to share: %d %v", code, out)
	}
	return out["code"].(string)
}

func hasUser(t *testing.T, st *store.Store, name string) *store.User {
	t.Helper()
	us, _ := st.ListUsers(context.Background())
	for i := range us {
		if us[i].Username == name {
			return &us[i]
		}
	}
	return nil
}

func TestTwoPanelsShareAccounts(t *testing.T) {
	a, b := twoPanels(t)
	ctx := context.Background()
	pairPanels(t, a, b)
	a.srv.readPeers(ctx, a.srv.fleetReady(), true)
	_, list := a.c.do("GET", "/api/fleet", "")
	if row := list["paired"].([]any)[0].(map[string]any); row["share"] != "see" || row["can_share"] != true {
		t.Fatalf("a new pairing: %v", row)
	}

	// Each has an account the other has not; admin1 and watcher are on both.
	a.st.CreateUser(ctx, "maria", "", "maria pass 1", []string{"operator"})
	b.st.CreateUser(ctx, "joe", "", "joe pass 1", []string{"auditor"})
	b.st.SetPassword(ctx, hasUser(t, b.st, "admin1").ID, "the pi admin pass")
	a.st.SetDisplayName(ctx, hasUser(t, a.st, "watcher").ID, "A's watcher")

	// Somebody who may not pair may not share either.
	w := &panelClient{t: t, h: a.srv.Handler()}
	w.signIn("watcher", "watcher pass 1")
	if code, _ := w.do("POST", "/api/fleet/peers/"+b.fp()+"/share/preview", `{"code":"K7QM-2XWD-9F"}`); code != 403 {
		t.Errorf("an operator may ask to share accounts: %d", code)
	}

	// A wrong code: refused, and nothing shared.
	shareCode(t, b, a)
	if code, out := a.c.do("POST", "/api/fleet/peers/"+b.fp()+"/share/preview", `{"code":"K7QM-2XWD-9F"}`); code != 403 ||
		!strings.Contains(out["error"].(map[string]any)["message"].(string), "not a code") {
		t.Errorf("a wrong code: %d %v", code, out)
	}

	shown := shareCode(t, b, a)
	code, out := a.c.do("POST", "/api/fleet/peers/"+b.fp()+"/share/preview", `{"code":"`+shown+`"}`)
	if code != 200 {
		t.Fatalf("preview: %d %v", code, out)
	}
	var plan sharePlan
	b1, _ := json.Marshal(out)
	json.Unmarshal(b1, &plan)
	names := []string{}
	for _, c := range plan.Clashes {
		names = append(names, c.Kind+"/"+c.Name)
	}
	if strings.Join(names, ",") != "account/admin1,account/watcher" ||
		strings.Join(plan.ToThere, ",") != "maria" || strings.Join(plan.ToHere, ",") != "joe" {
		t.Errorf("the plan: %+v", plan)
	}
	if strings.Contains(string(b1), "$argon") || strings.Contains(string(b1), "pw_hash") {
		t.Errorf("the preview shows a secret: %s", b1)
	}
	// The preview does not spend the code; a choice left out is asked for.
	code, out = a.c.do("POST", "/api/fleet/peers/"+b.fp()+"/share", `{"code":"`+shown+`","keep":{"account/admin1":"there"}}`)
	if code != 409 || !strings.Contains(out["problem"].(string), "watcher") {
		t.Errorf("a clash not chosen: %d %v", code, out)
	}
	if _, _, ok, _ := b.st.CurrentCode(ctx, time.Now()); !ok {
		t.Fatal("the code was spent before sharing")
	}

	// The Pi's admin1, this panel's watcher.
	code, out = a.c.do("POST", "/api/fleet/peers/"+b.fp()+"/share",
		`{"code":"`+shown+`","keep":{"account/admin1":"there","account/watcher":"here"}}`)
	if code != 200 || out["ok"] != true {
		t.Fatalf("sharing: %d %v", code, out)
	}
	if pa, _ := a.st.Peer(ctx, b.fp()); pa.Share != "accounts" {
		t.Error("A does not share with B")
	}
	if pb, _ := b.st.Peer(ctx, a.fp()); pb.Share != "accounts" {
		t.Error("B does not share with A")
	}
	if _, _, ok, _ := b.st.CurrentCode(ctx, time.Now()); ok {
		t.Error("the code was not spent")
	}
	// One exchange ran: both have both, as chosen.
	for _, p := range []*testPanel{a, b} {
		if hasUser(t, p.st, "maria") == nil || hasUser(t, p.st, "joe") == nil {
			t.Error("an account one panel had was not copied")
		}
		if u := hasUser(t, p.st, "watcher"); u.DisplayName != "A's watcher" {
			t.Errorf("watcher is %q: this panel's was chosen", u.DisplayName)
		}
		if _, err := p.st.Authenticate(ctx, "admin1", "the pi admin pass", ""); err != nil {
			t.Errorf("the Pi's admin1 does not sign in: %v", err)
		}
	}

	// A change on either side reaches the other by itself.
	a.st.CreateUser(ctx, "later", "", "later pass 1", []string{"auditor"})
	eventually(t, "an account made on A reaching B", func() bool { return hasUser(t, b.st, "later") != nil })
	b.st.DeleteUser(ctx, hasUser(t, b.st, "joe").ID)
	eventually(t, "a deletion on B reaching A", func() bool { return hasUser(t, a.st, "joe") == nil })
	/* Said on the Activity trail, with where it was made: written once the
	 * merge has committed, so a moment after the account is gone (seen
	 * failing once under load at 1.116.0). */
	eventually(t, "the deletion that arrived in A's audit trail", func() bool {
		es, _ := a.st.ListAudit(ctx, store.AuditQuery{Limit: 200})
		for _, e := range es {
			if e.Action == "core.user.delete" && e.Target == "joe" && strings.Contains(e.Detail, "shared: deleted on") {
				return true
			}
		}
		return false
	})
	a.srv.readPeers(ctx, a.srv.fleetReady(), true)
	_, list = a.c.do("GET", "/api/fleet", "")
	row := list["paired"].([]any)[0].(map[string]any)
	if row["share"] != "accounts" || row["accounts"] == nil {
		t.Errorf("the Panels page does not say accounts are shared: %v", row)
	}

	// Stopped from B: A is told; the accounts stay; changes stop travelling.
	code, out = b.c.do("DELETE", "/api/fleet/peers/"+a.fp()+"/share", "")
	if code != 200 || out["told"] != true {
		t.Fatalf("stopping: %d %v", code, out)
	}
	if pa, _ := a.st.Peer(ctx, b.fp()); pa.Share != "see" {
		t.Error("A still shares with B")
	}
	if hasUser(t, a.st, "later") == nil || hasUser(t, b.st, "maria") == nil {
		t.Error("stopping took accounts away")
	}
	a.st.CreateUser(ctx, "private", "", "private pass 1", []string{"auditor"})
	a.srv.syncAccounts(ctx, a.srv.fleetReady(), "")
	time.Sleep(1500 * time.Millisecond)
	if hasUser(t, b.st, "private") != nil {
		t.Error("an account travelled after sharing stopped")
	}
}

// A panel that does not share accounts with another refuses its set, even
// from a panel it is paired with.
func TestAPairingThatOnlySeesRefusesAccounts(t *testing.T) {
	a, b := twoPanels(t)
	ctx := context.Background()
	pairPanels(t, a, b)
	a.st.CreateUser(ctx, "sneaky", "", "sneaky pass 1", []string{"admin"})
	a.st.SetPeerShare(ctx, b.fp(), "accounts") // A's side only, as if it said so itself
	p, _ := a.st.Peer(ctx, b.fp())
	a.srv.exchangeAccounts(ctx, a.srv.fleetReady(), p)
	if hasUser(t, b.st, "sneaky") != nil {
		t.Fatal("a panel took accounts from one it does not share with")
	}
	if st := a.srv.accountsRow(p); st == nil || !strings.Contains(st.Problem, "does not share accounts") {
		t.Errorf("the refusal is not said: %+v", st)
	}
}

/* Before sharing is agreed, the other panel is shown what it needs to
 * compare -- never a password hash or a two-factor secret it could use. */
func TestThePreviewCarriesNoSecrets(t *testing.T) {
	a, b := twoPanels(t)
	ctx := context.Background()
	pairPanels(t, a, b)
	b.st.EnrolTOTP(ctx, hasUser(t, b.st, "admin1").ID, "JBSWY3DPEHPK3PXP")
	shown := shareCode(t, b, a)
	fa := a.srv.fleetReady()
	conn, _, err := a.srv.dialFleet(ctx, fa, b.addr, b.fp())
	if err != nil {
		t.Fatal(err)
	}
	var got store.AccountSet
	if err := fleetDo(ctx, conn, "POST", "/fleet/v1/share/preview", shareRequest{Code: shown}, &got); err != nil {
		t.Fatal(err)
	}
	real, _ := b.st.Accounts(ctx)
	secrets := map[string]bool{}
	for _, x := range real.Accounts {
		secrets[x.PwHash], secrets[x.TOTPSecret] = true, x.TOTPSecret != ""
		if x.NTHash == "" {
			t.Errorf("%s has no share password to keep out of the preview", x.Username)
		}
		secrets[x.NTHash] = true
	}
	for _, x := range got.Accounts {
		if secrets[x.PwHash] || (x.TOTPSecret != "" && secrets[x.TOTPSecret]) || !strings.HasPrefix(x.PwHash, "sha256:") ||
			secrets[x.NTHash] {
			t.Errorf("the preview of %s carries a secret: %q %q %q", x.Username, x.PwHash, x.TOTPSecret, x.NTHash)
		}
	}
}

/* A code is for one thing (review, 1.113.0): one shown to pair a new
 * panel does not let a panel that only sees raise itself to sharing; one
 * shown to share with A does not let another paired panel share, nor
 * pair anything. */
func TestACodeIsForOneThing(t *testing.T) {
	a, b := twoPanels(t)
	ctx := context.Background()
	pairPanels(t, a, b)
	pairCode := showPairCode(t, b)
	if code, _ := a.c.do("POST", "/api/fleet/peers/"+b.fp()+"/share", `{"code":"`+pairCode+`","keep":{"account/admin1":"here","account/watcher":"here"}}`); code == 200 {
		t.Fatal("a pairing code shared accounts")
	}
	if pb, _ := b.st.Peer(ctx, a.fp()); pb.Share != "see" {
		t.Error("B shares accounts on a pairing code")
	}
	// A code to share with A: the Panels page says whom it is for.
	shareCode(t, b, a)
	_, list := b.c.do("GET", "/api/fleet", "")
	if c, _ := list["code"].(map[string]any); c == nil || c["for"] == nil {
		t.Errorf("the waiting code does not say whom it is for: %v", list["code"])
	}
	// ...and it pairs nothing.
	c3 := mkTestPanel(t)
	code := shareCode(t, b, a)
	if st, _ := c3.c.do("POST", "/api/fleet/pair", `{"address":"`+b.addr+`","fingerprint":"`+b.fp()+`","code":"`+code+`"}`); st == 200 {
		t.Error("a code to share accounts paired a new panel")
	}
}

/* An account kept from the other panel comes with a role this panel did
 * not have (review, 1.113.0: it arrived without it, and then took it away
 * on the other panel too). */
func TestAnAccountKeptFromThereKeepsItsRole(t *testing.T) {
	a, b := twoPanels(t)
	ctx := context.Background()
	pairPanels(t, a, b)
	b.st.DB().Exec(`INSERT INTO roles (name, description, builtin) VALUES ('family', 'Home', 0)`)
	b.st.DB().Exec(`INSERT INTO role_grants (role_id, pattern) SELECT id, 'apps.access' FROM roles WHERE name = 'family'`)
	b.st.CreateUser(ctx, "eve", "Eve on B", "eve pass b1", []string{"family"})
	a.st.CreateUser(ctx, "eve", "Eve on A", "eve pass a1", []string{"auditor"})
	shown := shareCode(t, b, a)
	code, out := a.c.do("POST", "/api/fleet/peers/"+b.fp()+"/share",
		`{"code":"`+shown+`","keep":{"account/admin1":"here","account/watcher":"here","account/eve":"there"}}`)
	if code != 200 {
		t.Fatalf("sharing: %d %v", code, out)
	}
	for name, p := range map[string]*testPanel{"A": a, "B": b} {
		if u := hasUser(t, p.st, "eve"); u == nil || len(u.Roles) != 1 || u.Roles[0] != "family" {
			t.Errorf("eve on %s: %+v", name, u)
		}
	}
}

// A change refused is written down once, not at every exchange.
func TestARefusalIsWrittenDownOnce(t *testing.T) {
	a, _ := twoPanels(t)
	ctx := context.Background()
	p := store.Peer{Fingerprint: "ffff", Name: "far"}
	res := store.MergeResult{Refused: []store.Change{{Kind: "account", Name: "eve", What: "it would leave no administrator here", At: 5}}}
	count := func() int {
		es, _ := a.st.ListAudit(ctx, store.AuditQuery{Limit: 200})
		n := 0
		for _, e := range es {
			if e.Target == "eve" && e.Result == store.ResultDenied {
				n++
			}
		}
		return n
	}
	for i := 0; i < 3; i++ {
		a.srv.afterMerge(ctx, p, res, a.srv.refusedBefore(p.Fingerprint))
		a.srv.setAccountsStatus(p.Fingerprint, func(st *peerAccounts) { st.Refused = res.Refused })
	}
	if n := count(); n != 1 {
		t.Errorf("a refusal offered three times was written down %d times", n)
	}
}
