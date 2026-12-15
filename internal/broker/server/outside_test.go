package server

import (
	"panel/internal/testns"

	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/broker/proto"
	"panel/internal/ifupdown"
)

/* Decision 56 (1.104.0): once the broker is confined, ifup and ifdown go
 * through systemd-run, so the DHCP client ifup starts is not confined with
 * the broker for as long as it runs. A systemd-run on PATH here writes down
 * how it was called and runs the command, as the real one would have
 * systemd do. */
func TestIfupGoesThroughSystemdOnceTheBrokerIsConfined(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	tool := func(name, body string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755)
		return p
	}
	tool("systemd-run", `echo "systemd-run $*" >> `+shQuote(calls)+`
while [ "$1" != "--" ]; do shift; done; shift; exec "$@"`)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	cfg := InterfacesConfig{
		ConfPath:   filepath.Join(dir, "interfaces"),
		StateDir:   filepath.Join(dir, "state"),
		IfupPath:   tool("ifup", `echo "ifup $1" >> `+shQuote(calls)),
		IfdownPath: tool("ifdown", `echo "ifdown $1" >> `+shQuote(calls)),
		Logger:     log.New(io.Discard, "", 0),
	}
	os.WriteFile(cfg.ConfPath, []byte(existingInterfaces), 0o644)

	commit := func() string {
		os.Remove(calls)
		reg := NewRegistry()
		if err := RegisterInterfaceVerbs(reg, cfg); err != nil {
			t.Fatal(err)
		}
		v, _ := reg.Lookup("net.iface.commit")
		args, _ := json.Marshal(map[string]any{
			"iface": "eth1",
			"interface": ifupdown.Interface{Name: "eth1", Auto: true, Family: "inet",
				Method: "static", Address: "10.9.9.1", Netmask: "255.255.255.0"},
			"window_sec": 3600,
		})
		if _, err := v.Run(context.Background(), proto.Request{Verb: "net.iface.commit", Args: args,
			Actor: proto.Actor{User: "robin"}}); err != nil {
			t.Fatal(err)
		}
		if v, ok := reg.Lookup("net.iface.rollback"); ok {
			v.Run(context.Background(), proto.Request{Verb: "net.iface.rollback", Args: []byte(`{}`)})
		}
		b, _ := os.ReadFile(calls)
		return string(b)
	}

	// Not confined: as before.
	SetOutsideSandbox(false)
	got := commit()
	if strings.Contains(got, "systemd-run") || !strings.Contains(got, "ifup eth1") {
		t.Errorf("unconfined, the tools were run as:\n%s", got)
	}

	SetOutsideSandbox(true)
	defer SetOutsideSandbox(false)
	got = commit()
	if !strings.Contains(got, "systemd-run --wait --collect --quiet --pipe --service-type=oneshot -p KillMode=process") ||
		!strings.Contains(got, "ifup eth1") {
		t.Errorf("confined, ifup was not run through systemd:\n%s", got)
	}
	for _, line := range strings.Split(strings.TrimSpace(got), "\n") {
		if strings.HasPrefix(line, "ifup") {
			break
		}
		if !strings.HasPrefix(line, "systemd-run") && !strings.HasPrefix(line, "ifdown") {
			t.Errorf("ran before systemd-run: %s", line)
		}
	}
	if !strings.HasPrefix(got, "systemd-run") {
		t.Errorf("the first thing run was not systemd-run:\n%s", got)
	}
}

/* The tests here run their own systemd-run, and this machine may have no
 * system bus: the one it would check is any file that is there. And in
 * namespaces of their own (1.145.7): they load rulesets with the real nft,
 * delete tables named filter and nat, and switch forwarding. */
func TestMain(m *testing.M) {
	systemBus = os.Args[0]
	testns.Main(m)
}

/* No bus: every command sent outside says so, in words, rather than
 * systemd-run's "Failed to connect to system scope bus" (1.111.1). */
func TestOutsideSaysSoWhenThereIsNoSystemBus(t *testing.T) {
	SetOutsideSandbox(true)
	defer SetOutsideSandbox(false)
	saved := systemBus
	defer func() { systemBus = saved }()
	systemBus = filepath.Join(t.TempDir(), "no-bus")
	out, err := exec.Command(outside([]string{"groupadd", "panel-ssh"})[0], outside([]string{"groupadd", "panel-ssh"})[1:]...).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "dbus package is not installed") {
		t.Errorf("no bus: err %v, said %q", err, out)
	}
	systemBus = saved
	if got := outside([]string{"groupadd", "x"}); got[0] != "systemd-run" {
		t.Errorf("with a bus: %v", got)
	}
}

func TestOutsideLeavesTheCommandAsItIsWhenNotConfined(t *testing.T) {
	SetOutsideSandbox(false)
	if got := outside([]string{"ifdown", "eth1"}); strings.Join(got, " ") != "ifdown eth1" {
		t.Errorf("got %v", got)
	}
	SetOutsideSandbox(true)
	defer SetOutsideSandbox(false)
	got := outside([]string{"ifdown", "eth1"})
	if got[0] != "systemd-run" || got[len(got)-3] != "--" || got[len(got)-1] != "eth1" {
		t.Errorf("got %v", got)
	}
}

/* wg-quick too (decision 56, extended at 1.104.0): its resolvconf hooks
 * must be able to run, and a wireguard-go it starts must not stay
 * confined. Bringing the tunnel up by hand goes through systemd-run. */
func TestWgQuickGoesThroughSystemdOnceTheBrokerIsConfined(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	tool := func(name, body string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755)
		return p
	}
	tool("systemd-run", `echo "systemd-run $*" >> `+shQuote(calls)+`
while [ "$1" != "--" ]; do shift; done; shift; exec "$@"`)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	cfg := WireguardConfig{
		Dir: filepath.Join(dir, "wireguard"), Interface: "wgtest",
		StateDir:    filepath.Join(dir, "state"),
		WgQuickPath: tool("wg-quick", `echo "wg-quick $*" >> `+shQuote(calls)),
		WgPath:      "true",
		Logger:      log.New(io.Discard, "", 0),
	}
	os.MkdirAll(cfg.Dir, 0o700)
	os.WriteFile(filepath.Join(cfg.Dir, "wgtest.conf"), []byte("[Interface]\n"), 0o600)
	reg := NewRegistry()
	if err := RegisterWireguardVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	SetOutsideSandbox(true)
	defer SetOutsideSandbox(false)
	v, _ := reg.Lookup("vpn.tunnel.set")
	v.Run(context.Background(), proto.Request{Verb: "vpn.tunnel.set", Args: []byte(`{"up":true}`)})
	b, _ := os.ReadFile(calls)
	got := string(b)
	if !strings.HasPrefix(got, "systemd-run --wait") || !strings.Contains(got, "wg-quick up wgtest") {
		t.Errorf("wg-quick was not run through systemd:\n%s", got)
	}
}

/* Starting and stopping dnsmasq with Router (review, 1.106.0): `systemctl
 * enable` of a unit with a SysV script runs update-rc.d in the caller,
 * which rewrites /etc/rc?.d -- refused to a confined broker, and then
 * nothing is enabled or started. So through systemd-run. */
func TestRoutersDnsmasqSwitchGoesThroughSystemdOnceConfined(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	os.WriteFile(filepath.Join(dir, "systemd-run"), []byte("#!/bin/sh\necho \"systemd-run $*\" >> "+
		shQuote(calls)+"\nwhile [ \"$1\" != \"--\" ]; do shift; done; shift; exec \"$@\"\n"), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	SetOutsideSandbox(true)
	defer SetOutsideSandbox(false)
	r := &routerModule{cfg: FirewallConfig{Logger: log.New(io.Discard, "", 0)}}
	r.run("start dnsmasq", [][]string{{"true", "enable", "--now", "dnsmasq"}})
	if b, _ := os.ReadFile(calls); !strings.Contains(string(b), "-- true enable --now dnsmasq") {
		t.Errorf("not through systemd-run: %q", b)
	}
}
