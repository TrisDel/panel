package api

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"panel/internal/cards"
	"panel/internal/store"
)

func pairUp(t *testing.T, a, b *testPanel) {
	t.Helper()
	_, out := b.c.do("POST", "/api/fleet/code", "")
	if code, got := a.c.do("POST", "/api/fleet/pair", `{"address":"`+b.addr+`","code":"`+out["code"].(string)+`"}`); code != 200 {
		t.Fatalf("pairing: %d %v", code, got)
	}
}

/* A paired panel on Home (decisions 48-52): its own card, with the status
 * line summed from its cards; its cards to add, but not its audit ones;
 * live while Home is open; and, when it stops answering, said so, its
 * cards kept and marked. */
func TestAPairedPanelIsOnHome(t *testing.T) {
	a, b := twoPanels(t)
	pairUp(t, a, b)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.srv.PublishHome(ctx)
	go b.srv.PublishHome(ctx)
	short := b.fp()[:16]
	summary := peerKey(short, "panel")

	// The snapshot: the other panel's card, before anything is heard.
	_, home := a.c.do("GET", "/api/home", "")
	keys := map[string]map[string]any{}
	for _, e := range home["catalog"].([]any) {
		m := e.(map[string]any)
		keys[m["key"].(string)] = m
	}
	if keys[summary] == nil || keys[summary]["default"] != true || keys[summary]["link"] != "panels" {
		t.Fatalf("the paired panel's card is not offered: %v", keys)
	}
	chans := home["channels"].([]any)
	if !strings.Contains(strings.Join(func() []string {
		var o []string
		for _, c := range chans {
			o = append(o, c.(string))
		}
		return o
	}(), ","), "home.cards.core.fleet.read") {
		t.Fatalf("channels: %v", chans)
	}

	// A Home is open: the other panel is followed.
	a.srv.ensureChannel(a.srv.home(), peerPerm)
	sub, err := a.srv.cfg.Hub.Subscribe([]string{"home.cards.core.fleet.read"})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	next := func(wait time.Duration) map[string]any {
		select {
		case e := <-sub.Events():
			var d map[string]any
			json.Unmarshal(e.Data, &d)
			return d["cards"].(map[string]any)
		case <-time.After(wait):
			return nil
		}
	}
	seen := map[string]map[string]any{}
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		got := next(time.Second)
		for k, v := range got {
			seen[k] = v.(map[string]any)
		}
		s, _ := seen[summary]
		if s != nil && s["level"] == "bad" && seen[peerKey(short, "core/clients")] != nil {
			break
		}
	}
	s := seen[summary]
	if s == nil || s["level"] != "bad" || !strings.HasPrefix(s["msg"].(string), "") ||
		!strings.Contains(s["msg"].(string), "cannot read the network") {
		t.Fatalf("its status line is not summed from its cards: %v", s)
	}
	// Its own cards are offered to add, named for it; not its audit ones.
	_, home = a.c.do("GET", "/api/home", "")
	keys = map[string]map[string]any{}
	for _, e := range home["catalog"].([]any) {
		m := e.(map[string]any)
		keys[m["key"].(string)] = m
	}
	cl := keys[peerKey(short, "core/clients")]
	if cl == nil || cl["default"] == true || !strings.HasSuffix(cl["title"].(string), " · Clients") || cl["link"] != nil && cl["link"] != "" {
		t.Errorf("its Clients card: %v", cl)
	}
	for _, k := range []string{"core/changes", "core/activity"} {
		if keys[peerKey(short, k)] != nil {
			t.Errorf("%s of another panel is offered", k)
		}
	}
	if home["cards"].(map[string]any)[peerKey(short, "core/clients")] == nil {
		t.Error("the snapshot lacks its cards")
	}

	// It stops answering.
	b.ts.CloseClientConnections()
	b.ts.Close()
	deadline = time.Now().Add(8 * time.Second)
	var gone map[string]any
	for time.Now().Before(deadline) && gone == nil {
		for k, v := range next(time.Second) {
			m := v.(map[string]any)
			if k == summary && m["note"] == "not answering" {
				gone = m
			}
			seen[k] = m
		}
	}
	if gone == nil || gone["level"] != "warn" {
		t.Fatalf("not answering is not said, or said as a problem: %v", gone)
	}
	if c := seen[peerKey(short, "core/clients")]; c == nil || c["note"] != "not reporting" {
		t.Errorf("its cards are not marked: %v", c)
	}

	// Nobody watching: nobody followed.
	followers := func() int {
		p := a.srv.peerHome()
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.followers)
	}
	if followers() == 0 {
		t.Error("not followed while watched")
	}
	sub.Close()
	time.Sleep(600 * time.Millisecond)
	if n := followers(); n != 0 {
		t.Errorf("followed by %d with nobody watching", n)
	}
}

// A paired panel is told only what "see" allows (decision 49).
func TestAnotherPanelSeesNoAuditCardsNorTheChart(t *testing.T) {
	a, _ := twoPanels(t)
	for _, e := range a.srv.peerOffered() {
		if strings.HasPrefix(e.Perm, "core.audit") || e.Type == "chart" || e.Key == "core/busiest" {
			t.Errorf("offered to another panel: %s", e.Key)
		}
	}
	// Which devices are doing what stays on their own panel (1.102.1).
	offered := map[string]bool{}
	for _, e := range a.srv.peerOffered() {
		offered[e.Key] = true
	}
	if !offered["core/clients"] {
		t.Error("the Clients count is not offered")
	}
	if m, err := os.ReadFile("../../etc/module-net.json"); err != nil || !strings.Contains(string(m), `"private": true`) {
		t.Error("the net module's Connections card is not private")
	}
	// And a catalog line claiming them is not believed.
	fp := strings.Repeat("f0", 32)
	pr := store.Peer{Fingerprint: fp, Name: "x"}
	p0 := a.srv.peerHome()
	p0.mu.Lock()
	p0.followers[fp] = func() {}
	p0.mu.Unlock()
	cat := []homeEntry{
		{Key: "core/activity", Module: "core", Decl: cards.Decl{ID: "activity", Type: "list", Perm: "core.audit.read"}},
		{Key: "net/traffic", Module: "net", Decl: cards.Decl{ID: "traffic", Type: "chart", Perm: "net.access"}},
		{Key: "../../x", Module: "core", Decl: cards.Decl{ID: "x", Type: "list", Perm: "net.access"}},
		{Key: "dns/dns", Module: "dns", Decl: cards.Decl{ID: "dns", Type: "number", Perm: "dns.access"}},
	}
	a.srv.peerHeard(context.Background(), pr, peerLine{Catalog: &cat})
	p := a.srv.peerHome()
	p.mu.Lock()
	defer p.mu.Unlock()
	got := p.views[fp].catalog
	if len(got) != 1 || got[0].Key != "dns/dns" {
		t.Errorf("believed: %+v", got)
	}
}

/* What another panel sends is bounded: a card it no longer offers is
 * forgotten, and one too large is not kept. */
func TestAnotherPanelsCardsAreBounded(t *testing.T) {
	a, _ := twoPanels(t)
	fp := strings.Repeat("ab", 32)
	pr := store.Peer{Fingerprint: fp, Name: "x"}
	p := a.srv.peerHome()
	p.mu.Lock()
	p.followers[fp] = func() {}
	p.mu.Unlock()
	ctx := context.Background()
	num := func(n int) json.RawMessage {
		b, _ := json.Marshal(cards.Card{Type: "number", Level: "good", Number: &cards.Number{Value: cards.F(float64(n))}})
		return b
	}
	cat := []homeEntry{
		{Key: "dns/dns", Decl: cards.Decl{ID: "dns", Type: "number"}},
		{Key: "vpn/vpn", Decl: cards.Decl{ID: "vpn", Type: "number"}},
	}
	big, _ := json.Marshal(cards.Card{Type: "number", Level: "good", Number: &cards.Number{Value: cards.F(1),
		Caption: strings.Repeat("x", maxPeerCard)}})
	a.srv.peerHeard(ctx, pr, peerLine{Catalog: &cat, Cards: map[string]json.RawMessage{"dns/dns": num(1), "vpn/vpn": big}})
	p.mu.Lock()
	_, bigKept := p.views[fp].cards["vpn/vpn"]
	p.mu.Unlock()
	if bigKept {
		t.Error("a card too large was kept")
	}
	cat2 := []homeEntry{{Key: "vpn/vpn", Decl: cards.Decl{ID: "vpn", Type: "number"}}}
	a.srv.peerHeard(ctx, pr, peerLine{Catalog: &cat2, Cards: map[string]json.RawMessage{"vpn/vpn": num(2)}})
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.views[fp].cards["dns/dns"]; ok || len(p.views[fp].cards) != 1 {
		t.Errorf("a card no longer offered is kept: %v", p.views[fp].cards)
	}
}

/* A pairing revoked ends the other panel's stream of cards here at once;
 * and a Home no longer open leaves the other panel "checking", its cards
 * marked, rather than shown as current when Home opens again. */
func TestRevokingEndsTheStreamAndClosingHomeMarksItStale(t *testing.T) {
	a, b := twoPanels(t)
	pairUp(t, a, b)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.srv.PublishHome(ctx)
	go b.srv.PublishHome(ctx)
	a.srv.ensureChannel(a.srv.home(), peerPerm)
	sub, err := a.srv.cfg.Hub.Subscribe([]string{"home.cards.core.fleet.read"})
	if err != nil {
		t.Fatal(err)
	}
	serving := func() bool {
		p := b.srv.peerHome()
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.serving[a.fp()] != nil
	}
	deadline := time.Now().Add(8 * time.Second)
	for !serving() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if !serving() {
		t.Fatal("B is not streaming to A")
	}
	// Home closes on A.
	sub.Close()
	time.Sleep(600 * time.Millisecond)
	_, home := a.c.do("GET", "/api/home", "")
	sc := home["cards"].(map[string]any)[peerKey(b.fp()[:16], "panel")].(map[string]any)
	if sc["note"] != "checking" {
		t.Errorf("a panel no longer followed is shown as current: %v", sc)
	}
	// Opened again, then B revokes the pairing: its stream to A ends.
	sub2, _ := a.srv.cfg.Hub.Subscribe([]string{"home.cards.core.fleet.read"})
	defer sub2.Close()
	deadline = time.Now().Add(8 * time.Second)
	for !serving() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if code, _ := b.c.do("DELETE", "/api/fleet/peers/"+a.fp(), ""); code != 200 {
		t.Fatalf("revoke: %d", code)
	}
	time.Sleep(300 * time.Millisecond)
	if serving() {
		t.Error("a revoked panel is still being sent cards")
	}
}
