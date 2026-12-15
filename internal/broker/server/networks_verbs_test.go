package server

import (
	"context"
	"encoding/json"
	"os"
	"panel/internal/netzones"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

/* The Isolated and Guest networks (1.198.0): only while Router is on;
 * switched on through the firewall's window -- the machine made to match
 * at once, the rules in -- kept, or put back with the machine; and made to
 * match again by a broker that starts. Real nft; the script recorded. */
func TestTheNetworksAreSwitchedOnAndOffWithTheirRules(t *testing.T) {
	var mu sync.Mutex
	var scripts []string
	f := newPlainFixtureWith(t, func(dir string, cfg *FirewallConfig) {
		cfg.Nets = newNetworksStore(cfg.StateDir, filepath.Join(dir, "networks-dnsmasq.conf"))
		cfg.Nets.run = func(ctx context.Context, s string) error {
			mu.Lock()
			scripts = append(scripts, s)
			mu.Unlock()
			return nil
		}
	})
	last := func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(scripts) == 0 {
			return ""
		}
		return scripts[len(scripts)-1]
	}
	// Router off: said, and refused.
	if st := f.call(t, "core.networks.state", nil); !strings.Contains(st["unavailable"].(string), "Router is off") {
		t.Errorf("state with Router off: %v", st)
	}
	if got := f.call(t, "core.networks.set", map[string]any{"id": "isolated", "on": true}); got["ok"] != false {
		t.Errorf("on with Router off: %v", got)
	}
	if res := f.on(t, "eth1", ""); res["ok"] != true {
		t.Fatalf("%v", res)
	}
	f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
	eventually(t, "Router settled", func() bool { return f.pendingToken(t) == "" && !f.hostFixture.cfg.Nets.pending() })

	var got map[string]any
	eventually(t, "Router's switch settled, and the network on", func() bool {
		got = f.call(t, "core.networks.set", map[string]any{"id": "isolated", "on": true})
		p, _ := got["problem"].(string)
		return !strings.Contains(p, "still being settled")
	})
	if got["ok"] != true {
		t.Fatalf("on: %v", got)
	}
	if s := last(); !strings.Contains(s, "ip link add link 'eth1' name 'eth1.15' type vlan id 15") || !strings.Contains(s, "systemd-run --unit='panel-networks-dns'") {
		t.Errorf("the machine not made to match:\n%s", s)
	}
	rules := f.conf(t)
	for _, want := range []string{`iifname "eth1.15" counter name "panel_rule_auto_net_isolated_in_drop" drop`,
		`iifname "eth1.15" oifname "eth0" ip saddr 192.168.15.0/24`, `iifname "eth1.15" udp dport 53 dnat ip to 192.168.15.1`} {
		if !strings.Contains(rules, want) {
			t.Errorf("no %q in the rules", want)
		}
	}
	if strings.Contains(rules, "eth1.80") {
		t.Error("Guest's rules, and Guest is off")
	}
	// One change at a time.
	if got := f.call(t, "core.networks.set", map[string]any{"id": "guest", "on": true}); got["ok"] != false {
		t.Errorf("a second change while one waits: %v", got)
	}
	f.call(t, "fw.ruleset.confirm", map[string]any{"token": f.pendingToken(t)})
	eventually(t, "kept", func() bool {
		b, _ := os.ReadFile(filepath.Join(f.cfg.StateDir, "networks.json"))
		return strings.Contains(string(b), `"id":"isolated","on":true`) && !f.hostFixture.cfg.Nets.pending()
	})
	st := f.call(t, "core.networks.state", nil)
	if st["unavailable"] != "" || st["lan"] != "eth1" {
		t.Errorf("state: %v", st)
	}

	// Guest on, and not kept: put back, the machine with it.
	if got := f.call(t, "core.networks.set", map[string]any{"id": "guest", "on": true}); got["ok"] != true {
		t.Fatalf("guest on: %v", got)
	}
	if !strings.Contains(last(), "eth1.80") || !strings.Contains(f.conf(t), "auto_net_guest_home_drop") {
		t.Error("guest not set up")
	}
	f.call(t, "fw.ruleset.rollback", map[string]any{"token": f.pendingToken(t)})
	eventually(t, "put back", func() bool {
		return !f.hostFixture.cfg.Nets.pending() && strings.Contains(last(), "ip link del 'eth1.80'")
	})
	if strings.Contains(f.conf(t), "eth1.80") || !strings.Contains(f.conf(t), "eth1.15") {
		t.Errorf("the rules after putting it back:\n%s", f.conf(t))
	}
	if s := last(); strings.Contains(s, "ip link add link 'eth1' name 'eth1.80'") || !strings.Contains(s, "eth1.15") {
		t.Errorf("the machine after putting it back:\n%s", s)
	}
	// An exception, and no internet for a camera: at once, no window (1.198.1).
	if got := f.call(t, "core.networks.allow", map[string]any{"mac": "AA:BB:CC:00:00:15", "to": "192.168.50.20", "name": "NAS", "on": true}); got["ok"] != true {
		t.Fatalf("allow: %v", got)
	}
	if got := f.call(t, "core.offline.set", map[string]any{"mac": "aa:bb:cc:00:00:99", "off": true}); got["ok"] != true {
		t.Fatalf("offline: %v", got)
	}
	eventually(t, "the exception and the camera's rule in", func() bool {
		r := f.conf(t)
		return strings.Contains(r, `iifname "eth1.15" oifname "eth1" ether saddr aa:bb:cc:00:00:15 ip daddr 192.168.50.20`) &&
			strings.Contains(r, "panel_rule_auto_offline_aabbcc000099")
	})
	if f.pendingToken(t) != "" {
		t.Error("an exception waited to be kept")
	}
	st = f.call(t, "core.offline.state", nil)
	if st["isolated"] != "192.168.15.0/24" || len(st["allow"].([]any)) != 1 || len(st["offline"].([]any)) != 1 {
		t.Errorf("offline state: %v", st)
	}
	if nn := f.call(t, "net.networks", nil); nn["lan"] != "eth1" || nn["isolated"] != "eth1.15" {
		t.Errorf("net.networks: %v", nn)
	}
	for _, bad := range []map[string]any{{"mac": "nope", "to": "192.168.50.20", "on": true}, {"mac": "aa:bb:cc:00:00:15", "to": "8.8.8.8", "on": true},
		{"mac": "aa:bb:cc:00:00:15", "to": "192.168.50.20"}} {
		v, _ := f.hostFixture.reg.Lookup("core.networks.allow")
		raw, _ := json.Marshal(bad)
		if v.Validate(raw) == nil {
			t.Errorf("allowed %v", bad)
		}
	}
	f.call(t, "core.networks.allow", map[string]any{"mac": "aa:bb:cc:00:00:15", "to": "192.168.50.20", "on": false})
	f.call(t, "core.offline.set", map[string]any{"mac": "aa:bb:cc:00:00:99", "off": false})
	eventually(t, "both taken out", func() bool {
		r := f.conf(t)
		return !strings.Contains(r, "aa:bb:cc:00:00:15") && !strings.Contains(r, "auto_offline_")
	})

	// Router off: the networks taken down; what was chosen stays for when it is on again.
	if r := f.call(t, "core.modules.set", map[string]any{"id": "router", "enabled": false, "lan": "keep"}); r["ok"] != true {
		t.Logf("router off: %v", r)
	}
	if tok := f.pendingToken(t); tok != "" {
		f.call(t, "fw.ruleset.confirm", map[string]any{"token": tok})
	}
	eventually(t, "taken down with Router off", func() bool {
		s := last()
		return strings.Contains(s, "ip link del 'eth1.15'") && strings.Contains(s, "systemctl stop 'panel-networks-dns'")
	})
	if b, _ := os.ReadFile(filepath.Join(f.cfg.StateDir, "networks.json")); !strings.Contains(string(b), `"id":"isolated","on":true`) {
		t.Errorf("the choice forgotten: %s", b)
	}
}

/* The networks' resolver file found otherwise than made (1.207.0): on the
 * operator's router it answered DNS where Unbound does, and dnsmasq
 * restarted every three seconds for hours. The same networks looked at
 * again make it again; a file as made, or one the broker can't read, is
 * left alone. */
func TestTheNetworksResolverIsMadeAgainWhenItsFileIsWrong(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "networks-dnsmasq.conf")
	n := newNetworksStore(dir, conf)
	runs := 0
	n.run = func(ctx context.Context, script string) error {
		runs++
		// The script would write the file; here it is written as it says.
		i := strings.Index(script, "printf '%s' ")
		j := strings.Index(script, " > ")
		body := script[i+len("printf '%s' ") : j]
		body = strings.TrimSuffix(strings.TrimPrefix(body, "'"), "'")
		body = strings.ReplaceAll(body, `'\''`, `'`)
		return os.WriteFile(conf, []byte(body), 0o644)
	}
	nets := netzones.Defaults()
	nets[0].On = true
	up := netzones.Upstream{DHCPOnly: true}
	ctx := context.Background()
	if err := n.match(ctx, nets, "eth1", up, false); err != nil || runs != 1 {
		t.Fatalf("first: %v, %d runs", err, runs)
	}
	if b, _ := os.ReadFile(conf); !strings.Contains(string(b), "port=0") {
		t.Fatalf("the file:\n%s", b)
	}
	n.match(ctx, nets, "eth1", up, false)
	if runs != 1 {
		t.Errorf("the same again, as made: %d runs", runs)
	}
	// Found answering DNS, as on the operator's router.
	os.WriteFile(conf, []byte("interface=eth1.15\nbind-dynamic\nno-resolv\nserver=9.9.9.9\n"), 0o644)
	n.match(ctx, nets, "eth1", up, false)
	if b, _ := os.ReadFile(conf); runs != 2 || !strings.Contains(string(b), "port=0") {
		t.Errorf("found otherwise: %d runs, the file:\n%s", runs, b)
	}
	// Gone: made again.
	os.Remove(conf)
	n.match(ctx, nets, "eth1", up, false)
	if runs != 3 {
		t.Errorf("gone: %d runs", runs)
	}
	// Not readable by the broker: left as made.
	if os.Geteuid() != 0 {
		os.Chmod(conf, 0)
		n.match(ctx, nets, "eth1", up, false)
		if runs != 3 {
			t.Errorf("unreadable, made again: %d runs", runs)
		}
	}
}
