package server

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"panel/internal/broker/proto"
	"panel/internal/dnsmasqconf"
	"panel/internal/ifupdown"
	"panel/internal/nftconf"
	"panel/internal/wgconf"
)

/* The broker installs only what it rendered itself (1.92.1).
 *
 * HANDOVER's open item: `dns.conf.commit` installed the text the page sent,
 * so an account allowed to edit DHCP could add `dhcp-script=`, which
 * dnsmasq runs as root. The same shape was in every commit subject -- see
 * commitVerbs.Render -- so these are written against the property, for
 * all four, not against dnsmasq. */

type subjectCase struct {
	name     string
	prefix   string
	reg      *Registry
	confPath string
	// args is a valid commit: the model the page sends, and the body the
	// render verb gave it.
	args map[string]any
	// evil is one line no model can produce, which runs or reads as root.
	evil string
}

func subjectCases(t *testing.T) []subjectCase {
	t.Helper()
	var out []subjectCase

	{ // dnsmasq
		reg, cfg := dhcpRegistry(t, "eth1")
		def := runDHCP(t, reg, "dns.conf.default", map[string]any{})
		r := runDHCP(t, reg, "dns.conf.render", def["model"])
		out = append(out, subjectCase{"dns", "dns.conf", reg, cfg.ConfPath,
			map[string]any{"model": r["model"], "body": r["body"]},
			"dhcp-script=/tmp/panel-test-pwned"})
	}
	{ // nftables
		reg := firewallRegistry(t)
		def := run(t, reg, "fw.ruleset.default", map[string]int{"panel_port": 443, "ssh_port": 22})
		r := run(t, reg, "fw.ruleset.render", def["model"])
		out = append(out, subjectCase{"fw", "fw.ruleset", reg, "",
			map[string]any{"model": def["model"], "body": r["body"]},
			`include "/etc/shadow"`})
	}
	{ // wireguard
		reg, cfg := wgRegistry(t)
		created := runWG(t, reg, "vpn.conf.create", map[string]any{})
		r := runWG(t, reg, "vpn.conf.render", created["model"])
		out = append(out, subjectCase{"vpn", "vpn.conf", reg,
			filepath.Join(cfg.Dir, cfg.Interface+".conf"),
			map[string]any{"model": r["model"], "body": r["body"]},
			"PostUp = touch /tmp/panel-test-pwned"})
	}
	{ // /etc/network/interfaces
		reg, cfg := ifaceRegistry(t)
		want := ifupdown.Interface{Name: "eth1", Auto: true, Family: "inet", Method: "dhcp"}
		r := runIface(t, reg, "net.iface.render", want, proto.Actor{})
		out = append(out, subjectCase{"net", "net.iface", reg, cfg.ConfPath,
			map[string]any{"interface": want, "iface": "eth1", "body": r["body"]},
			"    up touch /tmp/panel-test-pwned"})
	}
	return out
}

func callVerb(t *testing.T, reg *Registry, name string, args any) (map[string]any, error) {
	t.Helper()
	v, ok := reg.Lookup(name)
	if !ok {
		t.Fatalf("%s is not registered", name)
	}
	raw, _ := json.Marshal(args)
	if v.Validate != nil {
		if err := v.Validate(raw); err != nil {
			return nil, err
		}
	}
	got, err := v.Run(context.Background(), proto.Request{Verb: name, Args: raw})
	m, _ := got.(map[string]any)
	if m == nil {
		// Commit returns *PendingInfo on success; say so as a map.
		if got != nil {
			m = map[string]any{"ok": true, "result": got}
		}
	}
	return m, err
}

// A body carrying a line its model cannot produce is refused, by check and
// by commit, and nothing is installed.
func TestNoSubjectInstallsTextItsModelDoesNotProduce(t *testing.T) {
	for _, c := range subjectCases(t) {
		t.Run(c.name, func(t *testing.T) {
			before := ""
			if c.confPath != "" {
				b, _ := os.ReadFile(c.confPath)
				before = string(b)
			}
			bad := map[string]any{}
			for k, v := range c.args {
				bad[k] = v
			}
			bad["body"] = c.args["body"].(string) + "\n" + c.evil + "\n"

			for _, verb := range []string{c.prefix + ".check", c.prefix + ".commit"} {
				got, err := callVerb(t, c.reg, verb, bad)
				if err == nil && got["ok"] != false {
					t.Errorf("%s accepted a body with %q in it: %v", verb, c.evil, got)
				}
			}
			if c.confPath != "" {
				after, _ := os.ReadFile(c.confPath)
				if string(after) != before {
					t.Errorf("the installed file changed")
				}
				if strings.Contains(string(after), c.evil) {
					t.Errorf("%q reached the installed file", c.evil)
				}
			}
		})
	}
}

// And a commit with no model installs nothing, whatever body it carries.
func TestACommitWithoutAModelInstallsNothing(t *testing.T) {
	for _, c := range subjectCases(t) {
		t.Run(c.name, func(t *testing.T) {
			args := map[string]any{"body": c.args["body"], "iface": c.args["iface"]}
			got, err := callVerb(t, c.reg, c.prefix+".commit", args)
			if err == nil && got["ok"] != false {
				t.Errorf("a commit with no model was accepted: %v", got)
			}
		})
	}
}

// What IS installed is the render: a commit carrying only the model
// installs what the model renders to. Not the firewall, whose commit loads
// the ruleset into the kernel.
func TestAModelAloneIsRenderedAndInstalled(t *testing.T) {
	for _, c := range subjectCases(t) {
		if c.name == "fw" {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			if c.name == "dns" {
				if _, err := exec.LookPath("dnsmasq"); err != nil {
					t.Skip("dnsmasq not on PATH")
				}
			}
			args := map[string]any{}
			for k, v := range c.args {
				if k != "body" {
					args[k] = v
				}
			}
			got, err := callVerb(t, c.reg, c.prefix+".commit", args)
			if err != nil || got["ok"] == false {
				t.Fatalf("a commit with the model alone failed: %v %v", got, err)
			}
			installed, err := os.ReadFile(c.confPath)
			if err != nil {
				t.Fatal(err)
			}
			inst := string(installed)
			if c.name == "vpn" {
				/* The render a page holds has its keys redacted (1.135.2);
				 * what is installed has the real one. */
				if !strings.Contains(inst, "PrivateKey = ") || strings.Contains(inst, wgconf.KeptMark) {
					t.Errorf("the installed tunnel has no key:\n%s", inst)
				}
				inst = wgconf.Redacted(inst)
			}
			if stripComments(inst) != stripComments(c.args["body"].(string)) {
				t.Errorf("what was installed is not the render:\n%s", installed)
			}
		})
	}
}

// The firewall's own escape hatch, Custom, cannot include a file either:
// nft -c prints an included file's lines in its errors.
func TestTheFirewallsCustomRulesCannotIncludeAFile(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte("the-secret-line\n"), 0o600)

	reg := firewallRegistry(t)
	def := run(t, reg, "fw.ruleset.default", map[string]int{"panel_port": 443, "ssh_port": 22})
	m := def["model"].(*nftconf.Ruleset)
	for _, custom := range []string{
		`include "` + secret + `"`,
		`  INCLUDE   "` + secret + `"`,
		"tcp dport 22 accept\ninclude \"" + secret + "\"",
	} {
		m.Custom = custom
		got, _ := callVerb(t, reg, "fw.ruleset.check", map[string]any{"model": m})
		if got["ok"] != false {
			t.Errorf("a custom rule including a file passed the check: %q", custom)
		}
		if out, _ := got["output"].(string); strings.Contains(out, "the-secret-line") {
			t.Errorf("the check returned the included file's contents")
		}
	}
}

// A commit subject without a Render cannot be registered.
func TestACommitSubjectWithoutARendererIsRefused(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a subject with no Render was registered")
		}
	}()
	registerCommitVerbs(NewRegistry(), commitVerbs{Module: "x", Prefix: "x.conf", Subject: "x"})
}

/* --- no line through a model's strings --------------------------------
 *
 * Rendering on the broker holds only if a string INSIDE a model cannot
 * become a line of its own: a peer named "phone\nPostUp = ..." would put
 * the command back through the front door. So every string in each model,
 * one at a time, is given a newline and a marker, and either the model is
 * refused or the marker does not start a line of the render.
 */

const injected = "PANEL-INJECTED-LINE"

// stringSetters finds every settable string reachable from v: struct
// fields, slice elements, pointers followed. Maps are left out -- the
// models have none that render.
func stringSetters(v reflect.Value, path string, out *[]struct {
	path string
	set  func(string)
}) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			stringSetters(v.Elem(), path, out)
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				stringSetters(v.Field(i), path+"."+v.Type().Field(i).Name, out)
			}
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			stringSetters(v.Index(i), path+"[]", out)
		}
	case reflect.String:
		if v.CanSet() {
			f := v
			*out = append(*out, struct {
				path string
				set  func(string)
			}{path, func(s string) { f.SetString(s) }})
		}
	}
}

func lineInjected(body string) bool {
	for _, l := range strings.Split(body, "\n") {
		/* Either case (1.138.0): a renderer may lower a field -- the home's
		 * domain is -- and the line is injected all the same. */
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(l)), injected) {
			return true
		}
	}
	return false
}

func TestNoModelStringBecomesALineOfItsOwn(t *testing.T) {
	// Each case builds a fresh valid model, and renders one after a
	// string in it has been changed.
	type modelCase struct {
		name   string
		fresh  func() any
		render func(m any) (string, bool) // body, and whether it rendered
		// exempt names fields that are verbatim by design.
		exempt map[string]bool
	}

	dnsReg, dnsCfg := dhcpRegistry(t, "eth1")
	dnsDef := runDHCP(t, dnsReg, "dns.conf.default", map[string]any{})
	dnsJSON, _ := json.Marshal(dnsDef["model"])

	// A tunnel with its key (since 1.135.2 vpn.conf.create's answer has none).
	_, wgCfg := wgRegistry(t)
	wgWithPeer := wgStored(t, wgCfg, "")
	// A second tunnel, only for a public key that is not this one's.
	otherModel := wgStored(t, wgCfg, "")
	wgWithPeer.Peers = append(wgWithPeer.Peers, wgconf.Peer{
		Name: "phone", PublicKey: otherModel.PublicKey, AllowedIPs: []string{"10.8.0.2/32"},
		Endpoint: "vpn.example.net:51820",
	})
	wgJSON, _ := json.Marshal(wgWithPeer)

	fwReg := firewallRegistry(t)
	fwDef := run(t, fwReg, "fw.ruleset.default", map[string]int{"panel_port": 443, "ssh_port": 22})
	fwJSON, _ := json.Marshal(fwDef["model"])

	ifaceDir := t.TempDir()
	os.WriteFile(filepath.Join(ifaceDir, "interfaces"), []byte(existingInterfaces), 0o644)

	cases := []modelCase{
		{"dnsmasq", func() any {
			var c dnsmasqconf.Config
			json.Unmarshal(dnsJSON, &c)
			// Something in each list, so its strings exist to be tried.
			c.StaticLeases = append(c.StaticLeases, dnsmasqconf.StaticLease{
				MAC: "aa:bb:cc:dd:ee:ff", Address: "192.168.50.20", Name: "printer"})
			c.LocalNames = append(c.LocalNames, dnsmasqconf.LocalName{
				Name: "nas", Address: "192.168.50.30"})
			if len(c.Upstreams) == 0 {
				c.Upstreams = []string{"9.9.9.9"}
			}
			// The home's domain set (1.138.0), so its string is tried too.
			d := "home.arpa"
			c.Domain = &d
			return &c
		}, func(m any) (string, bool) {
			raw, _ := json.Marshal(m)
			r, _, err := renderDNSModel(raw, dnsCfg)
			return r.Body, err == nil && len(r.Problems) == 0
		}, nil},
		{"wireguard", func() any {
			var c wgconf.Config
			json.Unmarshal(wgJSON, &c)
			return &c
		}, func(m any) (string, bool) {
			raw, _ := json.Marshal(m)
			r, _, err := renderWGModel(raw)
			return r.Body, err == nil && len(r.Problems) == 0
		}, nil},
		{"nftables", func() any {
			var rs nftconf.Ruleset
			json.Unmarshal(fwJSON, &rs)
			return &rs
		}, func(m any) (string, bool) {
			raw, _ := json.Marshal(m)
			r, err := renderFirewallModel(context.Background(), raw, FirewallConfig{})
			return r.Body, err == nil && len(r.Problems) == 0
		}, map[string]bool{
			// Verbatim nft by design; include is refused (above) and
			// nft cannot run a program.
			".Custom": true,
		}},
		{"interfaces", func() any {
			return &ifupdown.Interface{Name: "eth1", Auto: true, Family: "inet",
				Method: "static", Address: "192.168.50.1", Netmask: "255.255.255.0",
				Gateway: "192.168.50.254"}
		}, func(m any) (string, bool) {
			body, err := renderInterfaces(filepath.Join(ifaceDir, "interfaces"), *m.(*ifupdown.Interface))
			return body, err == nil
		}, nil},
	}

	for _, mc := range cases {
		t.Run(mc.name, func(t *testing.T) {
			if _, ok := mc.render(mc.fresh()); !ok {
				t.Fatal("the fixture model does not render; nothing would be tested")
			}
			var probe []struct {
				path string
				set  func(string)
			}
			stringSetters(reflect.ValueOf(mc.fresh()), "", &probe)
			tried := 0
			for i := range probe {
				if mc.exempt[probe[i].path] {
					continue
				}
				m := mc.fresh()
				var setters []struct {
					path string
					set  func(string)
				}
				stringSetters(reflect.ValueOf(m), "", &setters)
				setters[i].set("x\n" + injected + " = 1")
				tried++
				if body, ok := mc.render(m); ok && lineInjected(body) {
					t.Errorf("%s: a newline in it became a line of the rendered file", probe[i].path)
				}
			}
			// A check that looked at nothing is not a check.
			if tried < 3 {
				t.Fatalf("only %d string fields were tried", tried)
			}
			t.Logf("%d string fields tried", tried)
		})
	}
}
