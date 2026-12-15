package server

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"path/filepath"
	"testing"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/nftconf"
)

/* Paused devices (1.133.0): kept, rendered first in the router's forward
 * chain, taken off when their time comes or they are resumed, each change
 * re-rendering the firewall; refused where nothing is routed. */
func TestADeviceIsPausedAndResumed(t *testing.T) {
	now := time.Date(2026, 10, 5, 20, 0, 0, 0, time.UTC)
	routes := true
	renders := 0
	var said []string
	p := NewPauses(PausesConfig{Path: filepath.Join(t.TempDir(), "paused.json"), Now: func() time.Time { return now },
		Available: func() bool { return routes }, Changed: func(_ context.Context, what, by string) { renders++; said = append(said, what+" / "+by) }, Logger: log.New(io.Discard, "", 0)})
	reg := NewRegistry()
	RegisterPauseVerbs(reg, p)
	call := func(verb string, args any) map[string]any {
		t.Helper()
		v, _ := reg.Lookup(verb)
		raw, _ := json.Marshal(args)
		if err := v.Validate(raw); err != nil {
			t.Fatalf("%s %s: %v", verb, raw, err)
		}
		out, err := v.Run(context.Background(), proto.Request{Args: raw, Actor: proto.Actor{User: "robin"}})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(out)
		var m map[string]any
		json.Unmarshal(b, &m)
		return m
	}
	ctx := context.Background()
	if got := call("core.pause.set", map[string]any{"mac": "AA:BB:CC:00:11:22", "until": now.Add(time.Hour).Format(time.RFC3339)}); got["ok"] != true {
		t.Fatalf("pause: %v", got)
	}
	call("core.pause.set", map[string]any{"mac": "aa:bb:cc:00:11:33"}) // until resumed
	if m := p.MACs(); len(m) != 2 || m[0] != "aa:bb:cc:00:11:22" || renders != 2 {
		t.Fatalf("paused: %v, renders %d", m, renders)
	}
	// Each says what it was, and whose doing (1.199.6): Activity names them.
	if len(said) != 2 || said[0] != "the internet paused for aa:bb:cc:00:11:22 / robin" {
		t.Errorf("said: %q", said)
	}
	st := call("core.pause.state", map[string]any{})
	if st["available"] != true || len(st["paused"].([]any)) != 2 || st["paused"].([]any)[0].(map[string]any)["by"] != "robin" {
		t.Errorf("state: %v", st)
	}
	// Until resumed has no end, not a zero time (which the page would read as one).
	if _, has := st["paused"].([]any)[1].(map[string]any)["until"]; has {
		t.Errorf("until resumed carries an end: %v", st["paused"])
	}
	// In the router's ruleset, first in the forward chain, ahead of the person's own.
	own := &nftconf.Ruleset{TableName: "filter", Rules: []nftconf.Rule{{ID: "mine", Action: "accept", Chain: "forward"}}}
	cfg := FirewallConfig{LanIface: "eth1", Paused: p.MACs}
	if r := cfg.withLocal(own).Rules; len(r) < 3 || r[0].MAC != "aa:bb:cc:00:11:22" || r[0].In != "eth1" || r[2].ID != "mine" {
		t.Errorf("the router's rules: %+v", r)
	}
	// Its hour passes: off the list, the firewall rendered again; the other stays.
	now = now.Add(61 * time.Minute)
	if n := p.Prune(ctx); n != 1 || renders != 3 {
		t.Errorf("pruned %d, renders %d", n, renders)
	}
	if n := p.Prune(ctx); n != 0 || renders != 3 {
		t.Errorf("pruned again: %d, renders %d", n, renders)
	}
	// Resumed.
	if got := call("core.pause.clear", map[string]any{"mac": "aa:bb:cc:00:11:33"}); got["was_paused"] != true || len(p.MACs()) != 0 || renders != 4 {
		t.Errorf("resume: %v, renders %d", got, renders)
	}
	if got := call("core.pause.clear", map[string]any{"mac": "aa:bb:cc:00:11:33"}); got["was_paused"] != false || renders != 4 {
		t.Errorf("resuming one not paused: %v, renders %d", got, renders)
	}
	// Everyone (1.161.0): a pause like a device's, by its name.
	if got := call("core.pause.set", map[string]any{"mac": "EVERYONE"}); got["ok"] != true || len(p.MACs()) != 1 || p.MACs()[0] != "everyone" {
		t.Errorf("everyone: %v %v", got, p.MACs())
	}
	if r := (FirewallConfig{LanIface: "eth1", Paused: p.MACs}).withLocal(own).Rules; r[0].ID != "auto_pause_everyone" {
		t.Errorf("everyone in the router's rules: %+v", r[0])
	}
	if got := call("core.pause.clear", map[string]any{"mac": "everyone"}); got["was_paused"] != true || len(p.MACs()) != 0 {
		t.Errorf("everyone let back on: %v", got)
	}
	if _, problem := p.Set(ctx, "everybody", time.Time{}, "x", 0); problem == "" {
		t.Error("a name that is not everyone")
	}
	// What a pause may be.
	for _, until := range []time.Time{now.Add(-time.Minute), now.Add(49 * time.Hour)} {
		if got := call("core.pause.set", map[string]any{"mac": "aa:bb:cc:00:11:22", "until": until.Format(time.RFC3339)}); got["ok"] != false {
			t.Errorf("until %v taken", until)
		}
	}
	routes = false
	if got := call("core.pause.set", map[string]any{"mac": "aa:bb:cc:00:11:22"}); got["ok"] != false {
		t.Error("paused on a machine that routes nothing")
	}
	set, _ := reg.Lookup("core.pause.set")
	for _, bad := range []string{`{}`, `{"mac":"aa:bb:cc:00:11"}`, `{"mac":"aa:bb:cc:00:11:22","until":"tomorrow"}`, `{"mac":"aa:bb:cc:00:11:22","x":1}`} {
		if set.Validate(json.RawMessage(bad)) == nil {
			t.Errorf("%s taken", bad)
		}
	}
	// Kept across a restart of the broker.
	routes = true
	call("core.pause.set", map[string]any{"mac": "aa:bb:cc:00:11:44"})
	again := NewPauses(PausesConfig{Path: p.cfg.Path, Now: func() time.Time { return now }})
	if m := again.MACs(); len(m) != 1 || m[0] != "aa:bb:cc:00:11:44" {
		t.Errorf("after a restart: %v", m)
	}
}
