package api

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"panel/internal/modreg"
	"panel/internal/store"
)

/* The Fleet page (1.179.0; design/appliances.md, decisions 347-349): each
 * panel as it last said it was, how long it has been up among it; and this
 * one beside them, asked for. */
func TestTheFleetPageHasEachPanelsUptimeAndThisOnesFacts(t *testing.T) {
	a := mkTestPanel(t)
	ctx := context.Background()
	const near, far = "aa11", "bb22"
	if err := a.st.PutPeer(ctx, store.Peer{Fingerprint: near, Cert: []byte("c"), Name: "Garage", Address: "127.0.0.1:1"}); err != nil {
		t.Fatal(err)
	}
	said := func(up int64) string {
		return `{"v":1,"version":"1.179.0","uptime_sec":` + itoa(up) + `,"status":{"level":"good","title":"Everything is working"}}`
	}
	if err := a.st.PeerSeen(ctx, near, "", "", said(7200), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := a.st.SetThrough(ctx, near, []store.Through{{Fingerprint: far, Cert: []byte("c"), Name: "Attic", Address: "127.0.0.1:2", Hops: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := a.st.FarSeen(ctx, far, "", said(60), time.Now()); err != nil {
		t.Fatal(err)
	}
	_, list := a.c.do("GET", "/api/fleet", "")
	paired := list["paired"].([]any)[0].(map[string]any)
	if paired["uptime_sec"] != float64(7200) {
		t.Errorf("paired: %v", paired)
	}
	seen := list["seen"].([]any)
	if len(seen) != 1 || seen[0].(map[string]any)["uptime_sec"] != float64(60) {
		t.Errorf("seen: %v", seen)
	}
	// This panel's own facts only when asked: its status line asks every card.
	self := list["self"].(map[string]any)
	if _, ok := self["status"]; ok {
		t.Errorf("unasked: %v", self)
	}
	// What it does: its modules on, not those off.
	root := t.TempDir()
	for _, id := range []string{"net", "nas"} {
		b, err := os.ReadFile("../../etc/module-" + id + ".json")
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Join(root, id), 0o755)
		os.WriteFile(filepath.Join(root, id, "module.json"), b, 0o644)
	}
	if probs := a.srv.cfg.Modules.Load(root); len(probs) > 0 {
		t.Fatal(probs)
	}
	a.srv.cfg.Modules.SetStates([]modreg.State{{ID: "net", Enabled: true}, {ID: "nas", Enabled: false}})
	_, list = a.c.do("GET", "/api/fleet?facts=1", "")
	self = list["self"].(map[string]any)
	st, _ := self["status"].(map[string]any)
	if st == nil || st["title"] == nil || self["modules"] == nil {
		t.Errorf("asked: %v", self)
	}
	if ms, _ := self["modules"].([]any); len(ms) != 1 || ms[0].(map[string]any)["id"] != "net" {
		t.Errorf("its modules: %v", self["modules"])
	}
	if _, ok := self["uptime_sec"]; !ok {
		t.Errorf("no uptime: %v", self)
	}
}

/* A version waiting on another panel (1.232.0): what it said, on its row,
 * so Home's card for it can say it is ready to install. */
func TestAPanelsWaitingVersionIsOnItsRow(t *testing.T) {
	a := mkTestPanel(t)
	ctx := context.Background()
	if err := a.st.PutPeer(ctx, store.Peer{Fingerprint: "cc33", Cert: []byte("c"), Name: "nuc", Address: "127.0.0.1:1"}); err != nil {
		t.Fatal(err)
	}
	said := `{"v":1,"version":"1.231.1","staged":"1.231.2","status":{"level":"good","title":"Everything is working"}}`
	if err := a.st.PeerSeen(ctx, "cc33", "", "", said, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, list := a.c.do("GET", "/api/fleet?home=1", "")
	row := list["paired"].([]any)[0].(map[string]any)
	if row["staged"] != "1.231.2" || row["version"] != "1.231.1" {
		t.Errorf("row: %v", row)
	}
	// Nothing staged here, with no upgrade to ask: none said.
	if v := a.srv.stagedVersion(ctx); v != "" {
		t.Errorf("staged here: %q", v)
	}
}
