package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/broker/proto"
	"panel/internal/ifupdown"
)

const existingInterfaces = `# /etc/network/interfaces

auto lo
iface lo inet loopback

auto eth0
iface eth0 inet dhcp

auto eth1
iface eth1 inet static
	address 192.168.50.1
	netmask 255.255.255.0
	pre-up /usr/local/sbin/warm-the-switch
`

func ifaceRegistry(t *testing.T) (*Registry, InterfacesConfig) {
	t.Helper()
	quietAtEnd(t) // 1.138.1: its windows stopped and its background work waited for at its end
	dir := t.TempDir()
	cfg := InterfacesConfig{
		ConfPath: filepath.Join(dir, "interfaces"),
		StateDir: filepath.Join(dir, "state"),
		// Nothing is brought up or down in a test.
		IfupPath:   "true",
		IfdownPath: "true",
	}
	if err := os.WriteFile(cfg.ConfPath, []byte(existingInterfaces), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry()
	if err := RegisterInterfaceVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	return reg, cfg
}

func runIface(t *testing.T, reg *Registry, name string, args any, actor proto.Actor) map[string]any {
	t.Helper()
	v, ok := reg.Lookup(name)
	if !ok {
		t.Fatalf("%s is not registered", name)
	}
	raw, _ := json.Marshal(args)
	got, err := v.Run(context.Background(), proto.Request{Verb: name, Args: raw, Actor: actor})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	m, _ := got.(map[string]any)
	return m
}

func TestInterfaceVerbsAreRegistered(t *testing.T) {
	reg, _ := ifaceRegistry(t)
	for _, n := range []string{
		"net.iface.list", "net.iface.render", "net.iface.check",
		"net.iface.commit", "net.iface.confirm", "net.iface.rollback",
		"net.iface.pending",
	} {
		if _, ok := reg.Lookup(n); !ok {
			t.Errorf("%s is not registered", n)
		}
	}
}

func TestListReadsTheFile(t *testing.T) {
	reg, _ := ifaceRegistry(t)
	got := runIface(t, reg, "net.iface.list", map[string]any{}, proto.Actor{})
	raw, _ := json.Marshal(got["interfaces"])
	var ifaces []ifupdown.Interface
	json.Unmarshal(raw, &ifaces)
	if len(ifaces) != 3 {
		t.Fatalf("expected three interfaces, got %d", len(ifaces))
	}
}

func TestRenderKeepsWhatItDoesNotUnderstand(t *testing.T) {
	/* The whole reason the model is lines. Changing eth1's address must
	 * not lose somebody's pre-up, which is a line their network may
	 * depend on and which this panel has never heard of.
	 */
	reg, _ := ifaceRegistry(t)
	got := runIface(t, reg, "net.iface.render", ifupdown.Interface{
		Name: "eth1", Auto: true, Family: "inet", Method: "static",
		Address: "10.0.0.1", Netmask: "255.255.255.0",
	}, proto.Actor{RemoteAddr: "10.0.0.5:1234"})
	if got["ok"] != true {
		t.Fatalf("render refused: %v", got["problems"])
	}
	body := got["body"].(string)
	if !strings.Contains(body, "pre-up /usr/local/sbin/warm-the-switch") {
		t.Fatalf("an option the panel does not understand was dropped:\n%s", body)
	}
	if !strings.Contains(body, "iface eth0 inet dhcp") {
		t.Fatalf("another interface was disturbed:\n%s", body)
	}
}

func TestRenderWarnsWhenItWouldStrandTheCaller(t *testing.T) {
	/* Reported, not refused. There is no dry run for ifupdown, so this
	 * warning plus the rollback timer is the whole protection -- and the
	 * warning has to reach the drawer for somebody to act on it.
	 */
	reg, _ := ifaceRegistry(t)
	got := runIface(t, reg, "net.iface.render", ifupdown.Interface{
		Name: "eth1", Auto: true, Family: "inet", Method: "static",
		Address: "10.9.9.1", Netmask: "255.255.255.0",
	}, proto.Actor{RemoteAddr: "192.168.50.133:54321"})
	if got["ok"] != true {
		t.Fatalf("render refused rather than warned: %v", got["problems"])
	}
	/* eth0 is still DHCP in this file, so the answer is uncertain rather
	 * than a confident "stranded" -- which is correct and is exactly the
	 * distinction Evaluate exists to make. */
	if got["certain"] == true && got["strands"] != true {
		t.Errorf("a certain answer that is not 'stranded' is wrong here: %v", got)
	}
	if got["why"] == "" {
		t.Error("no reason was given, so the drawer has nothing to show")
	}
}

func TestAnInterfaceNameThatWouldReachAShellIsRefused(t *testing.T) {
	/* The name goes into `ifdown <name> && ifup <name>`. It comes from
	 * the panel's own render step, which is a reason to check it where it
	 * is used rather than a reason to trust it.
	 */
	reg, _ := ifaceRegistry(t)
	v, _ := reg.Lookup("net.iface.commit")
	for _, bad := range []string{
		"eth1; rm -rf /", "eth1 && reboot", "$(reboot)", "`reboot`",
		"", "../../etc", "eth1|sh",
	} {
		raw, _ := json.Marshal(map[string]any{
			"body": "auto lo\niface lo inet loopback\n", "iface": bad,
		})
		if err := v.Validate(raw); err == nil {
			// Validate may not catch it; BeforeCommit must.
			if _, err := v.Run(context.Background(),
				proto.Request{Verb: "net.iface.commit", Args: raw}); err == nil {
				t.Errorf("interface name %q was accepted", bad)
			}
		}
	}
}

func TestACommitWithNoInterfaceNamedIsRefused(t *testing.T) {
	// Without a name there is nothing to bring back up, and the change
	// would sit in the file doing nothing until a reboot.
	reg, _ := ifaceRegistry(t)
	v, _ := reg.Lookup("net.iface.commit")
	raw, _ := json.Marshal(map[string]any{"body": "auto lo\niface lo inet loopback\n"})
	if _, err := v.Run(context.Background(),
		proto.Request{Verb: "net.iface.commit", Args: raw}); err == nil {
		t.Fatal("a commit naming no interface was accepted")
	}
}

func TestNoFileIsAStateNotAnError(t *testing.T) {
	/* A machine configured entirely from the initramfs has no
	 * /etc/network/interfaces. The page should offer to write one rather
	 * than report a fault.
	 */
	dir := t.TempDir()
	reg := NewRegistry()
	if err := RegisterInterfaceVerbs(reg, InterfacesConfig{
		ConfPath: filepath.Join(dir, "interfaces"),
		StateDir: filepath.Join(dir, "state"),
		IfupPath: "true", IfdownPath: "true",
	}); err != nil {
		t.Fatal(err)
	}
	got := runIface(t, reg, "net.iface.list", map[string]any{}, proto.Actor{})
	if got["unavailable"] != nil {
		t.Fatalf("a missing file was reported as a fault: %v", got["unavailable"])
	}
	if got["configured"] != false {
		t.Error("the page was not told there is nothing configured yet")
	}
}
