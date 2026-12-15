package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/nftconf"
)

/* Switching Router off and on (1.96.0): router_module.go. Real nft; fake
 * dnsmasq commands and ifup; the kernel's route lookup replaced. */

const lanStatic = "auto lo\niface lo inet loopback\n\nauto eth0\niface eth0 inet dhcp\n\n" +
	"auto eth1\niface eth1 inet static\n    address 192.168.50.1\n    netmask 255.255.255.0\n"

type routerFixture struct {
	*hostFixture
	dir     string
	ifaces  string
	arrives string // the interface the caller's session arrives through
}

func newRouterFixture(t *testing.T) *routerFixture {
	t.Helper()
	quietAtEnd(t) // 1.138.1: its windows stopped and its background work waited for at its end
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("nft not on PATH")
	}
	f := &routerFixture{dir: t.TempDir(), arrives: "eth0"}
	g := newGateFixture(t, routerModules())
	g.gate.SeedOnce([]string{"router", "dns", "dhcp", "fw"}, true, "test")
	cfg := fwConfig(t)
	cfg.LanIface, cfg.WanIface = "eth1", "eth0"
	cfg.Gate = g.gate
	mark := func(word string) [][]string {
		return [][]string{{"sh", "-c", "echo " + word + " >> " + filepath.Join(f.dir, "dnsmasq")}}
	}
	cfg.DnsmasqOn, cfg.DnsmasqOff = mark("on"), mark("off")
	cfg.RouteVia = func(ctx context.Context, a netip.Addr) (string, error) { return f.arrives, nil }
	f.ifaces = filepath.Join(f.dir, "interfaces")
	os.WriteFile(f.ifaces, []byte(lanStatic), 0o644)
	ctl := &InterfacesControl{}
	cfg.Interfaces = ctl
	reg := NewRegistry()
	if err := RegisterInterfaceVerbs(reg, InterfacesConfig{ConfPath: f.ifaces,
		StateDir: filepath.Join(f.dir, "ifstate"), IfupPath: "true", IfdownPath: "true", Control: ctl}); err != nil {
		t.Fatal(err)
	}
	if err := RegisterFirewallVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	RegisterModuleVerbs(reg, g.gate)
	f.hostFixture = &hostFixture{cfg: cfg, gate: g.gate, reg: reg}
	return f
}

func (f *routerFixture) dnsmasq() string {
	b, _ := os.ReadFile(filepath.Join(f.dir, "dnsmasq"))
	return strings.Join(strings.Fields(string(b)), ",")
}

func (f *routerFixture) set(t *testing.T, on bool, lan string) map[string]any {
	t.Helper()
	// Not while the last switch is still settling: a person waits for the page too.
	settle()
	v, _ := f.reg.Lookup("core.modules.set")
	raw, _ := json.Marshal(map[string]any{"id": "router", "enabled": on, "lan": lan})
	got, err := v.Run(context.Background(), proto.Request{Verb: v.Name, Args: raw,
		Actor: proto.Actor{User: "robin", RemoteAddr: "192.168.1.20:5000"}})
	if err != nil {
		t.Fatal(err)
	}
	return got.(map[string]any)
}

func (f *routerFixture) pendingToken(t *testing.T) string {
	t.Helper()
	p := f.call(t, "fw.ruleset.pending", nil)
	tok, _ := p["token"].(string)
	if tok == "" {
		if pp, ok := p["pending"].(map[string]any); ok {
			tok, _ = pp["token"].(string)
		}
	}
	return tok
}

/* settle lets a Router switch's settling (its own goroutine) finish:
 * waited for, not slept on (1.175.0). It was 150 milliseconds, and the
 * settling's last step -- the base firewall put back to follow what is
 * enabled -- could still be running after them under make check's load:
 * TestARouterSwitchNotConfirmedIsUndone then switched Router off while it
 * committed, and the window it confirmed was gone. */
func settle() { waitBackground(10 * time.Second) }

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Errorf("never: %s", what)
}

func TestSwitchingRouterOffKeepingTheLANAddress(t *testing.T) {
	f := newRouterFixture(t)
	modelBefore, _ := os.ReadFile(f.cfg.StateDir + "/model.json")
	if res := f.set(t, false, "keep"); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	if installedMode(f.cfg.ConfPath) != "host" || strings.Contains(f.conf(t), "masquerade") {
		t.Errorf("not the base firewall:\n%s", f.conf(t))
	}
	if got := onOff(f.gate, "router", "dns", "dhcp", "fw"); got != "router=false dns=false dhcp=false fw=true" {
		t.Errorf("%s", got)
	}
	if f.dnsmasq() != "off" {
		t.Errorf("dnsmasq: %s", f.dnsmasq())
	}
	tok := f.pendingToken(t)
	if tok == "" {
		t.Fatal("switching Router off is not waiting to be confirmed")
	}
	f.call(t, "fw.ruleset.confirm", map[string]any{"token": tok})
	time.Sleep(100 * time.Millisecond)
	if f.gate.Enabled("router") {
		t.Error("confirming switched Router back on")
	}
	// The router's rules are kept for when it comes back.
	if after, _ := os.ReadFile(f.cfg.StateDir + "/model.json"); string(after) != string(modelBefore) {
		t.Error("the router's rules were changed by switching it off")
	}
	if b, _ := os.ReadFile(f.ifaces); string(b) != lanStatic {
		t.Errorf("the LAN port was changed though its address was to be kept:\n%s", b)
	}
}

func TestARouterSwitchNotConfirmedIsUndone(t *testing.T) {
	f := newRouterFixture(t)
	f.set(t, false, "keep")
	f.call(t, "fw.ruleset.rollback", map[string]any{"token": f.pendingToken(t)})
	eventually(t, "Router is back on after the rollback", func() bool {
		return f.gate.Enabled("router") && f.gate.Enabled("dns") && f.dnsmasq() == "off,on"
	})
	if installedMode(f.cfg.ConfPath) != "router" {
		t.Errorf("the router's firewall was not put back:\n%s", f.conf(t))
	}
	// And the other way: switching it on, not confirmed.
	f.set(t, false, "keep")
	f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
	settle()
	if res := f.set(t, true, ""); res["ok"] != true {
		t.Fatalf("on: %v", res)
	}
	f.call(t, "fw.ruleset.rollback", map[string]any{"token": f.pendingToken(t)})
	eventually(t, "Router is off again after the rollback", func() bool { return !f.gate.Enabled("router") })
	if installedMode(f.cfg.ConfPath) != "host" {
		t.Errorf("the base firewall was not put back:\n%s", f.conf(t))
	}
}

func TestTheLANPortBecomesADHCPClientOnlyWhenItWouldNotCutYouOff(t *testing.T) {
	f := newRouterFixture(t)
	// Over the LAN port: refused, nothing changed.
	f.arrives = "eth1"
	res := f.set(t, false, "dhcp")
	if res["ok"] != false || !strings.Contains(fmt.Sprint(res["problem"]), "connected through the LAN port") {
		t.Fatalf("%v", res)
	}
	if !f.gate.Enabled("router") || installedMode(f.cfg.ConfPath) != "router" || f.dnsmasq() != "" {
		t.Error("something changed though it was refused")
	}
	// Saying nothing about the LAN port: refused.
	if res := f.set(t, false, ""); res["ok"] != false {
		t.Errorf("no choice for the LAN port: %v", res)
	}
	// Over the uplink: off, and once confirmed the LAN port follows,
	// through its own confirm window.
	f.arrives = "eth0"
	if res := f.set(t, false, "dhcp"); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	if b, _ := os.ReadFile(f.ifaces); string(b) != lanStatic {
		t.Error("the LAN port changed before switching Router off was confirmed")
	}
	f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
	settle()
	eventually(t, "the LAN port is a DHCP client", func() bool {
		b, _ := os.ReadFile(f.ifaces)
		return strings.Contains(string(b), "iface eth1 inet dhcp")
	})
	if p := f.call(t, "net.iface.pending", nil); fmt.Sprint(p) == "map[]" || p["token"] == nil && p["pending"] == nil {
		t.Errorf("the LAN port's change is not waiting to be confirmed: %v", p)
	}
	// Router cannot come back on while its LAN port has no fixed address.
	f.call(t, "net.iface.confirm", map[string]any{"token": ifaceToken(f.call(t, "net.iface.pending", nil))})
	if res := f.set(t, true, ""); res["ok"] != false || !strings.Contains(fmt.Sprint(res["problem"]), "fixed address") {
		t.Errorf("Router on with a DHCP LAN port: %v", res)
	}
}

func ifaceToken(p map[string]any) string {
	if tok, ok := p["token"].(string); ok {
		return tok
	}
	if pp, ok := p["pending"].(map[string]any); ok {
		tok, _ := pp["token"].(string)
		return tok
	}
	return ""
}

func TestSwitchingRouterBackOnRestoresItsRules(t *testing.T) {
	f := newRouterFixture(t)
	// A rule of the operator's on the router, which must survive the trip.
	model := f.call(t, "fw.ruleset.model", nil)["model"].(map[string]any)
	rules := model["rules"].([]any)
	model["rules"] = append(rules, map[string]any{"id": "mine", "action": "accept", "chain": "input",
		"in": "eth1", "proto": "tcp", "port": "9999", "label": "the operator's"})
	got := f.call(t, "fw.ruleset.commit", map[string]any{"model": model})
	f.call(t, "fw.ruleset.confirm", map[string]any{"token": got["token"]})

	f.set(t, false, "keep")
	f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
	settle()
	if strings.Contains(f.conf(t), "9999") {
		t.Error("a router rule is in the base firewall")
	}
	if res := f.set(t, true, ""); res["ok"] != true {
		t.Fatalf("on: %v", res)
	}
	f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
	settle()
	if !strings.Contains(f.conf(t), "dport 9999") || installedMode(f.cfg.ConfPath) != "router" {
		t.Errorf("the router's own rules did not come back:\n%s", f.conf(t))
	}
	if got := onOff(f.gate, "router", "dns", "dhcp"); got != "router=true dns=true dhcp=true" {
		t.Error(got)
	}
	if f.dnsmasq() != "off,on" {
		t.Errorf("dnsmasq: %s", f.dnsmasq())
	}
}

// With Router off the broker neither writes dnsmasq's configuration nor
// starts it at start-up (1.96.0): it was stopped on purpose.
func TestDnsmasqIsLeftAloneWithRouterOff(t *testing.T) {
	dir := t.TempDir()
	g := newGateFixture(t, routerModules())
	g.gate.SeedOnce([]string{"router", "dns", "dhcp", "fw"}, false, "test")
	confPath := filepath.Join(dir, "dnsmasq.conf")
	if err := RegisterDHCPVerbs(NewRegistry(), DHCPConfig{BlocklistDir: filepath.Join(t.TempDir(), "blocklists"),
		ConfPath: confPath, StateDir: filepath.Join(dir, "state"),
		LanIface: "eth1", LanAddr: "192.168.50.1", ServiceCmd: []string{"sh", "-c", "touch " + filepath.Join(dir, "restarted")},
		Gate: g.gate,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(confPath); err == nil {
		t.Error("dnsmasq's configuration was written with Router off")
	}
	if _, err := os.Stat(filepath.Join(dir, "restarted")); err == nil {
		t.Error("dnsmasq was restarted with Router off")
	}
}

/* Review H2 (1.96.0): Router off, pending; the window runs out while
 * another module is being switched. The router's file is restored, and the
 * other switch's reconcile must not put the base firewall back over it
 * before Router's state catches up. */
func TestAnExpiredRouterSwitchIsNotUndoneByAnotherSwitch(t *testing.T) {
	f := newRouterFixture(t)
	f.set(t, false, "keep")
	// A VPN switch holds the gate while the window runs out.
	entered, release := make(chan struct{}), make(chan struct{})
	f.gate.SetHooks("vpn", ModuleHooks{CheckDisable: func(ctx context.Context, a proto.Actor) string {
		close(entered)
		<-release
		return ""
	}})
	done := make(chan map[string]any)
	go func() { done <- setModule(t, f.gate, "vpn", false, proto.Actor{User: "x"}) }()
	<-entered
	f.call(t, "fw.ruleset.rollback", map[string]any{"token": f.pendingToken(t)})
	time.Sleep(100 * time.Millisecond)
	close(release)
	<-done
	eventually(t, "Router is on again with its own firewall", func() bool {
		return f.gate.Enabled("router") && installedMode(f.cfg.ConfPath) == "router"
	})
	time.Sleep(200 * time.Millisecond)
	if installedMode(f.cfg.ConfPath) != "router" {
		t.Errorf("the base firewall was put back over the restored router's:\n%s", f.conf(t))
	}
}

/* Review M2 (1.96.0): a Router switch still pending when the broker
 * restarts, whose window runs out as it starts, is undone -- and Router's
 * state with it, before the firewall is set up by that state. */
func TestARouterSwitchThatExpiresAcrossARestartIsUndone(t *testing.T) {
	f := newRouterFixture(t)
	f.set(t, false, "keep")
	// The broker "restarts" with the window already over.
	pend := filepath.Join(f.cfg.StateDir, "pending.json")
	b, _ := os.ReadFile(pend)
	var p map[string]any
	json.Unmarshal(b, &p)
	p["deadline"] = time.Now().Add(-time.Second).Format(time.RFC3339Nano)
	b, _ = json.Marshal(p)
	os.WriteFile(pend, b, 0o600)
	if err := RegisterFirewallVerbs(NewRegistry(), f.cfg); err != nil {
		t.Fatal(err)
	}
	if !f.gate.Enabled("router") || installedMode(f.cfg.ConfPath) != "router" {
		t.Errorf("after the restart: router=%v, file %q", f.gate.Enabled("router"), installedMode(f.cfg.ConfPath))
	}
}

/* Review M3 (1.96.0): confirming a switch records it, whatever the state
 * file said -- a broker that died between installing the base firewall and
 * recording Router off comes back with Router "on" under it. */
func TestConfirmingARouterSwitchRecordsIt(t *testing.T) {
	f := newRouterFixture(t)
	f.set(t, false, "keep")
	f.gate.Restore("router", true, "test: as if the broker died before recording it")
	f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
	settle()
	eventually(t, "Router is recorded off once the switch is confirmed", func() bool { return !f.gate.Enabled("router") })
}

// Review M9 (1.96.0): Router back on at start (a switch undone while the
// broker was down) brings dnsmasq back too.
func TestSettlingAtStartAlsoStartsDnsmasq(t *testing.T) {
	f := newRouterFixture(t)
	body, _ := os.ReadFile(f.cfg.ConfPath) // the router's, marked
	f.set(t, false, "keep")
	f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
	settle()
	// As if a switch back on was undone while the broker was down.
	os.WriteFile(f.cfg.ConfPath, body, 0o644)
	os.WriteFile(filepath.Join(f.dir, "dnsmasq"), nil, 0o644)
	if err := RegisterFirewallVerbs(NewRegistry(), f.cfg); err != nil {
		t.Fatal(err)
	}
	if !f.gate.Enabled("router") || f.dnsmasq() != "on" {
		t.Errorf("router=%v dnsmasq=%q", f.gate.Enabled("router"), f.dnsmasq())
	}
}

// Review L1 (1.96.0): not knowing which way the session arrives is not a
// reason to allow taking the LAN port's address away.
func TestTheLANPortIsNotChangedWhenTheRouteIsUnknown(t *testing.T) {
	f := newRouterFixture(t)
	f.cfg.RouteVia = func(ctx context.Context, a netip.Addr) (string, error) { return "", fmt.Errorf("no route") }
	f.hostFixture.reg = NewRegistry()
	if err := RegisterFirewallVerbs(f.reg, f.cfg); err != nil {
		t.Fatal(err)
	}
	RegisterModuleVerbs(f.reg, f.gate)
	res := f.set(t, false, "dhcp")
	if res["ok"] != false || !strings.Contains(fmt.Sprint(res["problem"]), "could not tell") {
		t.Errorf("%v", res)
	}
	// Keeping the address needs no route.
	if res := f.set(t, false, "keep"); res["ok"] != true {
		t.Errorf("keep: %v", res)
	}
}

// Review M4 (1.96.0): dnsmasq is not removed while Router is on, or while
// switching it off could still be undone.
func TestRoutersPackageGoesOnlyOnceItIsOffForGood(t *testing.T) {
	f := newRouterFixture(t)
	f.gate.mu.RLock()
	can := f.gate.hooks["router"].CanRemove
	f.gate.mu.RUnlock()
	if p := can(); !strings.Contains(p, "switch Router off first") {
		t.Errorf("with Router on: %q", p)
	}
	f.set(t, false, "keep")
	if p := can(); p == "" {
		t.Error("removable while switching it off could still be undone")
	}
	f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
	settle()
	if p := can(); p != "" {
		t.Errorf("off and kept: %q", p)
	}
}

// Review M7 (1.96.0): switching Router off says so when the machine
// resolves only through its own dnsmasq.
func TestSwitchingRouterOffSaysWhenTheMachineLosesItsDNS(t *testing.T) {
	f := newRouterFixture(t)
	f.gate.mu.RLock()
	effect := f.gate.hooks["router"].Effect
	f.gate.mu.RUnlock()
	rc := filepath.Join(f.dir, "resolv.conf")
	f.hostFixture.cfg.ResolvConf = rc
	r := &routerModule{cfg: f.cfg}
	os.WriteFile(rc, []byte("nameserver 127.0.0.1\n"), 0o644)
	if !strings.Contains(r.effect(context.Background()), "no DNS of its own") {
		t.Errorf("only itself: %q", r.effect(context.Background()))
	}
	os.WriteFile(rc, []byte("nameserver 127.0.0.1\nnameserver 192.168.1.1\n"), 0o644)
	if strings.Contains(r.effect(context.Background()), "no DNS") {
		t.Errorf("with another server: %q", r.effect(context.Background()))
	}
	_ = effect
}

// Review M10 (1.96.0): a WireGuard server's listen port stays open on the
// base firewall, as a router's own rule kept it.
func TestATunnelsListenPortIsOpenOnTheBaseFirewall(t *testing.T) {
	h := newHostFixture(t, false)
	h.gate.SetHooks("vpn", ModuleHooks{Ports: func() []nftconf.HostService {
		return []nftconf.HostService{{Module: "vpn", Name: "WireGuard", Proto: "udp", Port: "51820", Scope: "anywhere"}}
	}})
	h.gate.Changed(context.Background(), "", "")
	if !strings.Contains(h.conf(t), "udp dport 51820 ") {
		t.Errorf("the tunnel's port is closed:\n%s", h.conf(t))
	}
	setModule(t, h.gate, "vpn", false, proto.Actor{User: "x"})
	if strings.Contains(h.conf(t), "51820") {
		t.Errorf("open with the VPN off:\n%s", h.conf(t))
	}
}

/* Review follow-up (1.96.0): a module switched while a base-firewall
 * change awaits confirmation is caught up once that change is settled. */
func TestTheBaseFirewallCatchesUpAfterAChangeIsSettled(t *testing.T) {
	h := newHostFixture(t, false)
	open := true
	h.gate.SetHooks("vpn", ModuleHooks{Ports: func() []nftconf.HostService {
		if !open {
			return nil
		}
		return []nftconf.HostService{{Module: "vpn", Name: "WireGuard", Proto: "udp", Port: "51820", Scope: "anywhere"}}
	}})
	h.call(t, "core.modules.set", map[string]any{"id": "fw", "enabled": true})
	own := map[string]any{"rules": []map[string]any{
		{"id": "web", "action": "accept", "chain": "input", "proto": "tcp", "port": "8080"}}}
	got := h.call(t, "fw.ruleset.commit", map[string]any{"model": own})
	// While it waits, the tunnel closes its port: nothing can reconcile yet.
	open = false
	h.gate.Changed(context.Background(), "", "")
	h.call(t, "fw.ruleset.confirm", map[string]any{"token": got["token"]})
	eventually(t, "the closed port is gone once the change is kept", func() bool {
		return !strings.Contains(h.conf(t), "51820") && strings.Contains(h.conf(t), "8080")
	})
}

/* Review follow-up (1.96.0): the VPN's port is the one the tunnel really
 * listens on, and only while it is up -- never a number read from a file,
 * which could name another service's port. */
func TestTheVPNOpensOnlyThePortItListensOn(t *testing.T) {
	dir := t.TempDir()
	up := filepath.Join(dir, "up")
	wg := filepath.Join(dir, "wg")
	os.WriteFile(wg, []byte("#!/bin/sh\n[ -e '"+up+"' ] || exit 1\n[ \"$3\" = listen-port ] && echo 51821\nexit 0\n"), 0o755)
	conf := filepath.Join(dir, "wgtest.conf")
	v := vpnModule{cfg: WireguardConfig{Interface: "wgtest"}, confPath: conf, wgBin: wg}
	os.WriteFile(conf, []byte("[Interface]\nListenPort = 5353\n"), 0o600)
	if p := v.ports(); len(p) != 0 {
		t.Errorf("a tunnel that is down opens %v", p)
	}
	os.WriteFile(up, nil, 0o644)
	if p := v.ports(); len(p) != 1 || p[0].Port != "51821" || p[0].Proto != "udp" {
		t.Errorf("up: %v (the file says 5353; WireGuard says 51821)", p)
	}
	os.WriteFile(conf, []byte("[Interface]\n"), 0o600)
	if p := v.ports(); len(p) != 0 {
		t.Errorf("a tunnel that only dials out opens %v", p)
	}
}
