package server

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/broker/proto"
	"panel/internal/nftsplit"
)

/* Several tunnels (1.211.0): the first as it always was, and tunnels after
 * it that dial out, each imported, saved, named, listed and deleted on its
 * own. */

func wgTunnelsRegistry(t *testing.T) (*Registry, WireguardConfig) {
	t.Helper()
	quietAtEnd(t)
	dir := t.TempDir()
	/* wg-quick and wg stand-ins that keep up and down, so a tunnel taken
	 * down is seen to be down. */
	script := func(name, body string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755)
		return p
	}
	up := filepath.Join(dir, "up-")
	cfg := WireguardConfig{
		Dir:         filepath.Join(dir, "wireguard"),
		Interface:   "wgtest",
		StateDir:    filepath.Join(dir, "state"),
		WgQuickPath: script("wg-quick", `case "$1" in up) touch "`+up+`$2";; down) rm -f "`+up+`$2";; esac`),
		WgPath:      script("wg", `[ "$1" = show ] && [ -e "`+up+`$2" ]`),
		Extra:       []string{"wgt1", "wgt2"},
		Logger:      log.New(io.Discard, "", 0),
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry()
	if err := RegisterWireguardVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	return reg, cfg
}

func runWGErr(reg *Registry, name string, args any) (map[string]any, error) {
	v, _ := reg.Lookup(name)
	raw, _ := json.Marshal(args)
	if v.Validate != nil {
		if err := v.Validate(raw); err != nil {
			return nil, err
		}
	}
	got, err := v.Run(context.Background(), proto.Request{Verb: name, Args: raw, Actor: proto.Actor{User: "robin"}})
	m, _ := got.(map[string]any)
	return m, err
}

func tunnelRows(t *testing.T, reg *Registry) []map[string]any {
	t.Helper()
	got := runWG(t, reg, "vpn.tunnels", map[string]any{})
	raw, _ := json.Marshal(got["tunnels"])
	var rows []map[string]any
	json.Unmarshal(raw, &rows)
	return rows
}

func TestANewTunnelIsTheFirstWhenThereIsNone(t *testing.T) {
	reg, cfg := wgTunnelsRegistry(t)
	got := runWG(t, reg, "vpn.conf.import", map[string]any{"body": providerFile, "tunnel": "new"})
	if got["ok"] != true || got["tunnel"] != cfg.Interface || got["first"] != true {
		t.Fatalf("with no tunnel, a new one is the first: %v", got)
	}
}

func TestATunnelAfterTheFirstDialsOutAndIsItsOwn(t *testing.T) {
	reg, cfg := wgTunnelsRegistry(t)
	wgStored(t, cfg, "") // the first: devices dial in to it

	got := runWG(t, reg, "vpn.conf.import", map[string]any{"body": providerFile + "ListenPort = 51999\n", "tunnel": "new"})
	if got["ok"] != true || got["tunnel"] != "wgt1" || got["first"] != false {
		t.Fatalf("the next free tunnel is wgt1: %v", got)
	}
	notes, _ := json.Marshal(got["notes"])
	if !strings.Contains(string(notes), "DNS = 10.66.0.1 is not used") {
		t.Errorf("the DNS line it leaves out is not said: %s", notes)
	}
	body, _ := got["body"].(string)
	if strings.Contains(body, "DNS") || strings.Contains(body, "ListenPort") || !strings.Contains(body, "Table = off") {
		t.Errorf("a tunnel after the first dials out, the panel routing:\n%s", body)
	}

	saved := runWG(t, reg, "vpn.tunnel.save", map[string]any{"tunnel": "wgt1", "model": got["model"]})
	if saved["ok"] != true {
		t.Fatalf("saving it: %v", saved)
	}
	conf, err := os.ReadFile(filepath.Join(cfg.Dir, "wgt1.conf"))
	if err != nil || !strings.Contains(string(conf), "Table = off") || !strings.Contains(string(conf), "PrivateKey = aFq0") {
		t.Fatalf("its own file, with its key put back by the broker: %v\n%s", err, conf)
	}
	if _, err := os.Stat(filepath.Join(cfg.StateDir, "tunnels", "wgt1", "model.json")); err != nil {
		t.Fatalf("its model is its own: %v", err)
	}
	// The first is as it was.
	if b, _ := os.ReadFile(filepath.Join(cfg.StateDir, "model.json")); !strings.Contains(string(b), `"listen_port":51820`) {
		t.Errorf("the first tunnel changed: %s", b)
	}

	rows := tunnelRows(t, reg)
	if len(rows) != 2 || rows[0]["tunnel"] != "wgtest" || rows[1]["tunnel"] != "wgt1" || rows[1]["label"] != "de-fra.example-vpn.net" || rows[1]["dials_in"] != false {
		t.Fatalf("the list: %v", rows)
	}
	if runWG(t, reg, "vpn.tunnel.name", map[string]any{"tunnel": "wgt1", "name": "Frankfurt"})["ok"] != true {
		t.Fatal("naming it")
	}
	if rows = tunnelRows(t, reg); rows[1]["label"] != "Frankfurt" {
		t.Fatalf("its name: %v", rows[1])
	}
	// Saved again, as after an edit, it keeps its name.
	model := runWG(t, reg, "vpn.conf.model", map[string]any{"tunnel": "wgt1"})["model"]
	if saved := runWG(t, reg, "vpn.tunnel.save", map[string]any{"tunnel": "wgt1", "model": model}); saved["ok"] != true {
		t.Fatalf("saving it again: %v", saved)
	}
	if rows = tunnelRows(t, reg); rows[1]["label"] != "Frankfurt" {
		t.Fatalf("its name after saving again: %v", rows[1])
	}

	// Devices dial in to the first only.
	if _, err := runWGErr(reg, "vpn.conf.create", map[string]any{"tunnel": "wgt1"}); err == nil {
		t.Error("a tunnel after the first was made one devices dial in to")
	}
	// The first's changes go through commit, with its window.
	if _, err := runWGErr(reg, "vpn.tunnel.save", map[string]any{"tunnel": "wgtest", "model": model}); err == nil {
		t.Error("the first tunnel was saved without a window")
	}
	if _, err := runWGErr(reg, "vpn.conf.model", map[string]any{"tunnel": "wg9"}); err == nil {
		t.Error("a tunnel that isn't one was read")
	}

	// Deleted, with its own name typed, and only it.
	if _, err := runWGErr(reg, "vpn.tunnel.delete", map[string]any{"tunnel": "wgt1", "confirm": "wgtest"}); err == nil {
		t.Error("deleted with another tunnel's name")
	}
	del, err := runWGErr(reg, "vpn.tunnel.delete", map[string]any{"tunnel": "wgt1", "confirm": "wgt1"})
	if err != nil || del["ok"] != true {
		t.Fatalf("deleting it: %v %v", del, err)
	}
	if rows = tunnelRows(t, reg); len(rows) != 1 || rows[0]["tunnel"] != "wgtest" {
		t.Fatalf("after deleting it: %v", rows)
	}
	// Its place is free again.
	if got := runWG(t, reg, "vpn.conf.import", map[string]any{"body": providerFile, "tunnel": "new"}); got["tunnel"] != "wgt1" {
		t.Errorf("the free place: %v", got["tunnel"])
	}
}

/* Each device on one tunnel at a time, and this appliance too: choosing
 * one for a tunnel takes it off the other, which says so. */
func TestADeviceIsOnOneTunnelAtATime(t *testing.T) {
	dir := t.TempDir()
	write := func(name, ep string) string {
		p := filepath.Join(dir, name+".conf")
		os.WriteFile(p, []byte("[Interface]\nTable = off\n\n[Peer]\nEndpoint = "+ep+":51820\nAllowedIPs = 0.0.0.0/0\n"), 0o600)
		return p
	}
	cfg := SplitConfig{
		StateDir: filepath.Join(dir, "split"), WGConfPath: write("wg0", "203.0.113.7"),
		NftPath: "true", IPPath: "true", TunnelIface: "wg0", Logger: log.New(io.Discard, "", 0),
		Extra: []SplitTunnel{{Iface: "wg1", WGConfPath: write("wg1", "198.51.100.9")}},
	}
	reg := NewRegistry()
	if err := RegisterSplitVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	if got := splitSet(t, reg, "192.168.50.20:1", `{"enabled":true,"router":true,"addresses":["192.168.50.30","192.168.50.31"]}`); got["ok"] != true {
		t.Fatalf("wg0: %v", got)
	}
	got := splitSet(t, reg, "192.168.50.20:1", `{"tunnel":"wg1","enabled":true,"router":true,"addresses":["192.168.50.31"]}`)
	if got["ok"] != true {
		t.Fatalf("wg1: %v", got)
	}
	moved, _ := json.Marshal(got["moved"])
	if !strings.Contains(string(moved), `"tunnel":"wg0"`) || !strings.Contains(string(moved), `192.168.50.31`) || !strings.Contains(string(moved), `"router":true`) {
		t.Errorf("what moved is not said: %s", moved)
	}
	first := loadSplit(cfg.StateDir)
	if len(first.Addresses) != 1 || first.Addresses[0] != "192.168.50.30" || first.Router {
		t.Errorf("wg0 kept what wg1 took: %+v", first)
	}
	second := loadSplit(filepath.Join(cfg.StateDir, "wg1"))
	if len(second.Addresses) != 1 || !second.Router {
		t.Errorf("wg1: %+v", second)
	}

	v, _ := reg.Lookup("vpn.split.get")
	out, _ := v.Run(context.Background(), proto.Request{Args: json.RawMessage(`{"tunnel":"wg1"}`)})
	m := out.(map[string]any)
	others, _ := json.Marshal(m["others"])
	if m["tunnel"] != "wg1" || !strings.Contains(string(others), `"wg0"`) || !strings.Contains(string(others), "192.168.50.30") {
		t.Errorf("wg1's page doesn't see wg0's devices: %v %s", m["tunnel"], others)
	}
	if got := splitSet(t, reg, "192.168.50.20:1", `{"tunnel":"wg5","enabled":true}`); got["ok"] != false {
		t.Errorf("a tunnel that isn't one: %v", got)
	}
}

/* Every tunnel's far end is kept off whichever tunnel this appliance goes
 * over, and each tunnel marks with its own mark into its own table. */
func TestEachTunnelHasItsOwnSlot(t *testing.T) {
	dir := t.TempDir()
	conf := func(name, ep string) string {
		p := filepath.Join(dir, name+".conf")
		os.WriteFile(p, []byte("[Peer]\nEndpoint = "+ep+":51820\nAllowedIPs = 0.0.0.0/0\n"), 0o600)
		return p
	}
	set := newSplitTunnels(SplitConfig{StateDir: dir, TunnelIface: "wg0", WGConfPath: conf("wg0", "203.0.113.7"),
		Extra: []SplitTunnel{{Iface: "wg1", WGConfPath: conf("wg1", "198.51.100.9")}}})
	if eps := strings.Join(set.endpoints(), " "); eps != "198.51.100.9 203.0.113.7" {
		t.Errorf("every far end: %q", eps)
	}
	wg1, _ := set.pick("wg1")
	if wg1.slot != 1 || wg1.StateDir != filepath.Join(dir, "wg1") {
		t.Errorf("wg1's slot and place: %d %s", wg1.slot, wg1.StateDir)
	}
	body, err := wg1.slot.Render([]string{"192.168.50.31"}, true, set.endpoints(), timeNow())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"table inet panel_split_1 {", "meta mark set 0x5d18", "ip daddr 203.0.113.7 accept", "ip daddr 198.51.100.9 accept"} {
		if !strings.Contains(body, want) {
			t.Errorf("wg1's marking lacks %q:\n%s", want, body)
		}
	}
	if nftsplit.Slot(1).Table() != 23896 {
		t.Error("wg1's routing table")
	}
	if m, r := slotPriorities(1); m != 9998 || r != 10001 {
		t.Errorf("wg1's rules: %d %d", m, r)
	}
}
