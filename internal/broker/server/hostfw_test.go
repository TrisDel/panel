package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/broker/proto"
	"panel/internal/nftconf"
)

/* The base firewall in the broker (1.96.0): a machine with Router off. */

type hostFixture struct {
	cfg  FirewallConfig
	gate *ModuleGate
	reg  *Registry
}

func newHostFixture(t *testing.T, routerOn bool) *hostFixture {
	t.Helper()
	quietAtEnd(t) // 1.138.1: its windows stopped and its background work waited for at its end
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("nft not on PATH")
	}
	g := newGateFixture(t, routerModules())
	g.gate.SeedOnce([]string{"router", "dns", "dhcp", "fw"}, routerOn, "test")
	cfg := fwConfig(t)
	cfg.Gate = g.gate
	cfg.ModuleServices = []nftconf.HostService{
		{Module: "vpn", Name: "Things", Proto: "tcp", Port: "8096", Scope: "anywhere"},
		{Module: "dns", Name: "DNS", Proto: "udp", Port: "53", Scope: "local"},
	}
	reg := NewRegistry()
	if err := RegisterFirewallVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	RegisterModuleVerbs(reg, g.gate)
	return &hostFixture{cfg: cfg, gate: g.gate, reg: reg}
}

func (h *hostFixture) call(t *testing.T, verb string, args any) map[string]any {
	t.Helper()
	v, ok := h.reg.Lookup(verb)
	if !ok {
		t.Fatalf("no verb %s", verb)
	}
	raw, _ := json.Marshal(args)
	got, err := v.Run(context.Background(), proto.Request{Verb: verb, Args: raw, Actor: proto.Actor{User: "robin"}})
	if err != nil {
		t.Fatalf("%s: %v", verb, err)
	}
	b, _ := json.Marshal(got)
	var m map[string]any
	json.Unmarshal(b, &m)
	return m
}

func (h *hostFixture) conf(t *testing.T) string {
	b, _ := os.ReadFile(h.cfg.ConfPath)
	return string(b)
}

func TestAMachineThatIsNotARouterGetsTheBaseFirewall(t *testing.T) {
	h := newHostFixture(t, false)
	conf := h.conf(t)
	for _, want := range []string{"# panel-mode: host", "tcp dport 8443 ", "tcp dport 2222 ", "tcp dport 8096 "} {
		if !strings.Contains(conf, want) {
			t.Errorf("missing %q:\n%s", want, conf)
		}
	}
	for _, not := range []string{"masquerade", "iifname", "dport 53 "} {
		if strings.Contains(conf, not) {
			t.Errorf("a base firewall with %q (DNS is Router's, and off):\n%s", not, conf)
		}
	}
	m := h.call(t, "fw.ruleset.model", nil)
	if m["mode"] != "host" || !strings.Contains(fmt.Sprint(m["automatic"]), "auto_panel") ||
		len(m["model"].(map[string]any)["rules"].([]any)) != 0 {
		t.Errorf("the page's model: %v", m)
	}
	if s := h.call(t, "fw.sharing.get", nil); s["router"] != false {
		t.Errorf("sharing on a device that is not a router: %v", s)
	}
	open := h.call(t, "core.firewall.open", nil)
	if open["router"] != false || !strings.Contains(fmt.Sprint(open["sides"]), "panel") {
		t.Errorf("open: %v", open)
	}
	if _, err := os.Stat(h.cfg.StateDir + "/model.json"); err == nil {
		t.Error("the router's model was written on a machine that is not a router")
	}
}

func TestOwnRulesOnTheBaseFirewall(t *testing.T) {
	h := newHostFixture(t, false)
	// Off on a machine that is not a router (decision 1); the page's own
	// rules are the Firewall module's.
	if res := h.call(t, "core.modules.set", map[string]any{"id": "fw", "enabled": true}); res["ok"] != true {
		t.Fatalf("fw on: %v", res)
	}
	own := map[string]any{"rules": []map[string]any{
		{"id": "web", "action": "accept", "chain": "input", "proto": "tcp", "port": "8080"}}}
	got := h.call(t, "fw.ruleset.commit", map[string]any{"model": own})
	token, _ := got["token"].(string)
	if token == "" || !strings.Contains(h.conf(t), "tcp dport 8080 ") {
		t.Fatalf("commit: %v\n%s", got, h.conf(t))
	}
	h.call(t, "fw.ruleset.confirm", map[string]any{"token": token})
	if b, err := os.ReadFile(h.cfg.StateDir + "/" + hostModelFile); err != nil || !strings.Contains(string(b), "8080") {
		t.Errorf("host.json: %s %v", b, err)
	}
	if _, err := os.Stat(h.cfg.StateDir + "/model.json"); err == nil {
		t.Error("model.json was written: the router's rules would be lost")
	}
	// Forwarding is a router's.
	bad := map[string]any{"rules": []map[string]any{{"id": "f", "action": "accept", "chain": "forward"}}}
	if got := h.call(t, "fw.ruleset.commit", map[string]any{"model": bad}); got["ok"] != false {
		t.Errorf("a forward rule on a device that is not a router: %v", got)
	}
	// The Firewall module off: the own rules go, the automatic stay.
	if res := h.call(t, "core.modules.set", map[string]any{"id": "fw", "enabled": false}); res["ok"] != true {
		t.Fatalf("fw off: %v", res)
	}
	conf := h.conf(t)
	if strings.Contains(conf, "dport 8080") || !strings.Contains(conf, "tcp dport 8443 ") {
		t.Errorf("with the Firewall module off:\n%s", conf)
	}
	// And back.
	h.call(t, "core.modules.set", map[string]any{"id": "fw", "enabled": true})
	if !strings.Contains(h.conf(t), "tcp dport 8080 ") {
		t.Errorf("the own rules did not come back with the module:\n%s", h.conf(t))
	}
}

// A module switched on opens what it declares; off, closes it.
func TestTheBaseFirewallFollowsTheModules(t *testing.T) {
	h := newHostFixture(t, false)
	if res := h.call(t, "core.modules.set", map[string]any{"id": "vpn", "enabled": false}); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	if strings.Contains(h.conf(t), "dport 8096") {
		t.Errorf("a disabled module's port is open:\n%s", h.conf(t))
	}
}

// A router is left as it was: the whole ruleset, from model.json.
func TestARouterKeepsItsRuleset(t *testing.T) {
	h := newHostFixture(t, true)
	if installedMode(h.cfg.ConfPath) == "host" {
		t.Errorf("a router got the base firewall:\n%s", h.conf(t))
	}
	if m := h.call(t, "fw.ruleset.model", nil); m["mode"] == "host" {
		t.Errorf("%v", m)
	}
}

/* A Router change undone while the broker was down leaves the file as it
 * was and the state file saying what was tried: the file wins. */
func TestTheInstalledFirewallSaysWhetherRouterIsOn(t *testing.T) {
	h := newHostFixture(t, true) // a router's file, marked
	body, _ := os.ReadFile(h.cfg.ConfPath)
	if !strings.Contains(string(body), "# panel-mode: router") {
		t.Skip("the router file carries no mode yet")
	}
	h.gate.Restore("router", false, "test: the state file says off")
	if err := RegisterFirewallVerbs(NewRegistry(), h.cfg); err != nil {
		t.Fatal(err)
	}
	if !h.gate.Enabled("router") || !h.gate.Enabled("dns") {
		t.Error("Router was left off under a router's firewall")
	}
	// A file from before there was a mode says nothing, and the state stands.
	os.WriteFile(h.cfg.ConfPath, []byte(strings.Replace(string(body), "# panel-mode: router\n", "", 1)), 0o644)
	h.gate.Restore("router", false, "test")
	settleRouterMode(mustManager(t, h.cfg), h.cfg, nil)
	if h.gate.Enabled("router") {
		t.Error("an unmarked file overrode the state")
	}
}

func mustManager(t *testing.T, cfg FirewallConfig) *CommitManager {
	// As the firewall's own is made, so it checks and loads with real nft.
	m, err := NewCommitManager(CommitConfig{Name: "fw", ConfPath: cfg.ConfPath, StateDir: cfg.StateDir,
		CheckCmd: []string{"nft", "-c", "-f"}, ApplyCmd: []string{"nft", "-f", cfg.ConfPath},
		Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

/* Review H1 (1.96.0): the mode in the file's header is the panel's, never
 * the model's. A commit carrying "mode":"host" on a router rendered a
 * router ruleset headed "host", and the next start switched Router off. */
func TestAModelCannotSayWhichFirewallItIs(t *testing.T) {
	h := newHostFixture(t, true)
	model := h.call(t, "fw.ruleset.model", nil)["model"].(map[string]any)
	model["mode"] = "host"
	got := h.call(t, "fw.ruleset.commit", map[string]any{"model": model})
	if tok, _ := got["token"].(string); tok != "" {
		h.call(t, "fw.ruleset.confirm", map[string]any{"token": tok})
	}
	if installedMode(h.cfg.ConfPath) != "router" {
		t.Fatalf("a router's file says %q:\n%s", installedMode(h.cfg.ConfPath), h.conf(t))
	}
	if b, _ := os.ReadFile(h.cfg.StateDir + "/model.json"); strings.Contains(string(b), `"mode"`) {
		t.Errorf("the stored model carries a mode: %s", b)
	}
}

// Review M1 (1.96.0): a router's file from before 1.96.0 has no mode line,
// so a Router switch undone while the broker was down could not be told
// from it. It gains one at the first start.
func TestARoutersOldFileIsMarkedAtStart(t *testing.T) {
	h := newHostFixture(t, true)
	body, _ := os.ReadFile(h.cfg.ConfPath)
	os.WriteFile(h.cfg.ConfPath, []byte(strings.Replace(string(body), "# panel-mode: router\n", "", 1)), 0o644)
	if installedMode(h.cfg.ConfPath) != "" {
		t.Fatal("the fixture did not remove the mode line")
	}
	if err := RegisterFirewallVerbs(NewRegistry(), h.cfg); err != nil {
		t.Fatal(err)
	}
	if installedMode(h.cfg.ConfPath) != "router" {
		t.Errorf("the old file was not marked:\n%s", h.conf(t))
	}
}

/* Review H2 (1.96.0): what the reconcile decided is asked again once the
 * file is the reconcile's alone -- a Router switch undone in between (busy
 * from then on) must win. */
func TestTheReconcileAsksAgainOnceTheFileIsItsOwn(t *testing.T) {
	h := newHostFixture(t, false)
	h.cfg.Logger = log.New(io.Discard, "", 0)
	os.WriteFile(h.cfg.ConfPath, []byte("# panel-mode: router\n# as if a Router switch was just undone\n"), 0o644)
	calls := 0
	busy := func() bool { calls++; return calls > 1 } // settling begins after the first look
	reconcileHost(mustManager(t, h.cfg), h.cfg, "test", busy)
	if installedMode(h.cfg.ConfPath) != "router" {
		t.Errorf("the base firewall went in over a switch being undone:\n%s", h.conf(t))
	}
	// And without anything settling it does go in.
	reconcileHost(mustManager(t, h.cfg), h.cfg, "test", func() bool { return false })
	if installedMode(h.cfg.ConfPath) != "host" {
		t.Errorf("the reconcile did nothing:\n%s", h.conf(t))
	}
}

/* A router opens a module's local port on its LAN and the tunnel while the
 * module is on, after the person's own rules, and without a confirm window
 * (1.108.0, decision 64). Router's own parts' ports stay the person's. */
func TestARouterOpensAModulesLocalPortWhileItIsOn(t *testing.T) {
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("nft not on PATH")
	}
	g := newGateFixture(t, append(routerModules(), ModuleInfo{ID: "media", Name: "Media"}))
	g.gate.SeedOnce([]string{"router", "dns", "dhcp", "fw"}, true, "test")
	me := proto.Actor{User: "robin"}
	g.gate.set(context.Background(), me, "media", false)
	g.gate.set(context.Background(), me, "vpn", false)
	cfg := fwConfig(t)
	cfg.Gate, cfg.LanIface, cfg.TunnelIface = g.gate, "eth1", "wg0"
	cfg.ModuleServices = []nftconf.HostService{
		{Module: "media", Name: "Jellyfin", Proto: "tcp", Port: "8096", Scope: "local"},
		{Module: "dns", Name: "DNS", Proto: "udp", Port: "53", Scope: "local"},
	}
	reg := NewRegistry()
	if err := RegisterFirewallVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	RegisterModuleVerbs(reg, g.gate)
	h := &hostFixture{cfg: cfg, gate: g.gate, reg: reg}
	if strings.Contains(h.conf(t), "8096") {
		t.Fatalf("open with Media off:\n%s", h.conf(t))
	}
	if res := h.call(t, "core.modules.set", map[string]any{"id": "media", "enabled": true}); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	conf := h.conf(t)
	if !strings.Contains(conf, `iifname "eth1" tcp dport 8096`) {
		t.Errorf("not opened on the LAN:\n%s", conf)
	}
	if strings.Contains(conf, `iifname "wg0" tcp dport 8096`) {
		t.Errorf("opened on the tunnel with the VPN off:\n%s", conf)
	}
	if strings.Contains(conf, "auto_udp_53") {
		t.Errorf("DNS's port was added; it is the person's:\n%s", conf)
	}
	/* The VPN on, dialling out to a provider: its tunnel is theirs, and
	 * nothing is opened on it (review, 1.108.0). */
	server := false
	g.gate.SetHooks("vpn", ModuleHooks{Ports: func() []nftconf.HostService {
		if !server {
			return nil
		}
		return []nftconf.HostService{{Module: "vpn", Name: "WireGuard", Proto: "udp", Port: "51820", Scope: "anywhere"}}
	}})
	if res := h.call(t, "core.modules.set", map[string]any{"id": "vpn", "enabled": true}); res["ok"] != true {
		t.Fatalf("vpn: %v", res)
	}
	if strings.Contains(h.conf(t), `iifname "wg0" tcp dport 8096`) {
		t.Errorf("opened on a tunnel that only dials out:\n%s", h.conf(t))
	}
	// The panel's own server: its peers are the house's.
	server = true
	h.gate.Changed(context.Background(), "", "")
	if !strings.Contains(h.conf(t), `iifname "wg0" tcp dport 8096`) {
		t.Errorf("not opened on the panel's own tunnel:\n%s", h.conf(t))
	}
	m := h.call(t, "fw.ruleset.model", nil)
	auto, _ := m["automatic"].([]any)
	if m["mode"] != "router" || len(auto) != 2 {
		t.Errorf("the page is not shown them: %v", m["automatic"])
	}
	// The person's stored rules gained nothing.
	b, _ := os.ReadFile(filepath.Join(cfg.StateDir, "model.json"))
	if strings.Contains(string(b), "8096") {
		t.Error("the stored model has the rule")
	}
	h.call(t, "core.modules.set", map[string]any{"id": "media", "enabled": false})
	if strings.Contains(h.conf(t), "8096") {
		t.Errorf("still open with Media off:\n%s", h.conf(t))
	}
}

// Not a router: a local port is opened to the machine's own networks only.
func TestTheBaseFirewallOpensAModulesLocalPortToTheMachinesNetworks(t *testing.T) {
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("nft not on PATH")
	}
	g := newGateFixture(t, append(routerModules(), ModuleInfo{ID: "media", Name: "Media"}))
	g.gate.SeedOnce([]string{"router", "dns", "dhcp", "fw"}, false, "test")
	cfg := fwConfig(t)
	cfg.Gate, cfg.Logger = g.gate, log.New(io.Discard, "", 0)
	nets := []string{"192.168.1.0/24"}
	cfg.Subnets = func() []string { return nets }
	cfg.ModuleServices = []nftconf.HostService{
		{Module: "media", Name: "Jellyfin", Proto: "tcp", Port: "8096", Scope: "local"},
	}
	reg := NewRegistry()
	if err := RegisterFirewallVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	RegisterModuleVerbs(reg, g.gate)
	h := &hostFixture{cfg: cfg, gate: g.gate, reg: reg}
	conf := h.conf(t)
	if !strings.Contains(conf, "ip saddr 192.168.1.0/24 tcp dport 8096") {
		t.Errorf("not opened to the machine's network:\n%s", conf)
	}
	if strings.Contains(conf, "tcp dport 8096 counter name \"panel_rule_auto_tcp_8096\"") {
		t.Errorf("opened to everyone:\n%s", conf)
	}
	// Another network comes: the next reconcile follows it.
	nets = []string{"192.168.1.0/24", "10.8.0.0/24"}
	reconcileHost(mustManager(t, cfg), cfg, "test", nil)
	if !strings.Contains(h.conf(t), "ip saddr 10.8.0.0/24 tcp dport 8096") {
		t.Errorf("the new network was not followed:\n%s", h.conf(t))
	}
}
