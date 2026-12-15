package nftconf

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

/* A device's internet paused (1.133.0): a drop by its hardware address,
 * first in the forward chain -- ahead of the established rule -- once
 * per device; an account's rules may not match one. */
func TestPausedRules(t *testing.T) {
	base := DayZero(443, 22, "eth1")
	rs := base.WithPaused("eth1", []string{"AA:BB:CC:00:11:22", "aa:bb:cc:00:11:22", "not-a-mac"})
	if errs := rs.Validate(); len(errs) > 0 {
		t.Fatal(errs)
	}
	var fwd []Rule
	for _, r := range rs.Rules {
		if r.Chain == "forward" {
			fwd = append(fwd, r)
		}
	}
	if len(fwd) < 2 || fwd[0].ID != "auto_pause_aabbcc001122" || fwd[0].MAC != "aa:bb:cc:00:11:22" || fwd[1].ID != "fwd_established" {
		t.Fatalf("not first, once: %+v", fwd)
	}
	body, err := rs.RenderFor(time.Now(), "eth0")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `iifname "eth1" ether saddr aa:bb:cc:00:11:22 counter name "panel_rule_auto_pause_aabbcc001122" drop`) {
		t.Errorf("rendered:\n%s", body)
	}
	if base.WithPaused("eth1", nil) != base {
		t.Error("nothing to add changed the ruleset")
	}
	// Everyone (1.161.0): one rule, no hardware address, first; once.
	ev := base.WithPaused("eth1", []string{"aa:bb:cc:00:11:22", "EVERYONE", "everyone"})
	if errs := ev.Validate(); len(errs) > 0 {
		t.Fatal(errs)
	}
	if r := ev.Rules; r[0].ID != "auto_pause_everyone" || r[0].MAC != "" || r[0].In != "eth1" || r[0].Chain != "forward" || r[0].Action != "drop" || !r[0].Quick ||
		r[1].ID != "auto_pause_aabbcc001122" || r[2].ID == "auto_pause_everyone" {
		t.Errorf("everyone: %+v", r[:3])
	}
	if body, _ := ev.RenderFor(time.Now(), "eth0"); !strings.Contains(body, `iifname "eth1" counter name "panel_rule_auto_pause_everyone" drop`) {
		t.Errorf("everyone, rendered:\n%s", body)
	}
	for _, bad := range []Rule{
		{ID: "mine", Action: "drop", Chain: "forward", MAC: "aa:bb:cc:00:11:22"},
		{ID: "auto_x", Action: "drop", Chain: "input", MAC: "aa:bb:cc:00:11:22"},
		{ID: "auto_x", Action: "drop", Chain: "forward", MAC: "aa:bb:cc:00:11:2"},
	} {
		c := *base
		c.Rules = append(append([]Rule{}, base.Rules...), bad)
		if len(c.Validate()) == 0 {
			t.Errorf("taken: %+v", bad)
		}
	}
}

/* On a real kernel: a device, a router and the internet, each a network
 * namespace of its own. A ping already running from the device stops when
 * it is paused -- the drop is ahead of the established rule -- the device
 * still reaches the router itself, and another device is untouched. */
func TestPausedRulesOnAKernel(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	for _, p := range []string{"ip", "nft", "ping"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("no " + p)
		}
	}
	id := "pz" + strings.ReplaceAll(t.Name()[len(t.Name())-6:], "/", "")
	ns := func(n string) string { return id + n }
	sh := func(script string) (string, error) {
		out, err := exec.Command("sh", "-c", script).CombinedOutput()
		return string(out), err
	}
	t.Cleanup(func() {
		for _, n := range []string{"dev", "dev2", "rtr", "net"} {
			exec.Command("ip", "netns", "del", ns(n)).Run()
		}
	})
	setup := `set -e
for n in dev dev2 rtr net; do ip netns add ` + id + `$n; ip -n ` + id + `$n link set lo up; done
ip link add ` + id + `a type veth peer name ` + id + `b
ip link set ` + id + `a netns ` + id + `dev; ip link set ` + id + `b netns ` + id + `rtr
ip link add ` + id + `c type veth peer name ` + id + `d
ip link set ` + id + `c netns ` + id + `dev2; ip link set ` + id + `d netns ` + id + `rtr
ip link add ` + id + `e type veth peer name ` + id + `f
ip link set ` + id + `e netns ` + id + `rtr; ip link set ` + id + `f netns ` + id + `net
ip -n ` + id + `rtr link add lan0 type bridge; ip -n ` + id + `rtr link set lan0 up
ip -n ` + id + `rtr link set ` + id + `b master lan0; ip -n ` + id + `rtr link set ` + id + `d master lan0
ip -n ` + id + `rtr link set ` + id + `b up; ip -n ` + id + `rtr link set ` + id + `d up
ip -n ` + id + `rtr addr add 10.9.0.1/24 dev lan0
ip -n ` + id + `rtr link set ` + id + `e name wan0; ip -n ` + id + `rtr addr add 10.8.0.1/24 dev wan0; ip -n ` + id + `rtr link set wan0 up
ip netns exec ` + id + `rtr sysctl -qw net.ipv4.ip_forward=1
ip -n ` + id + `dev link set ` + id + `a address aa:bb:cc:00:11:22; ip -n ` + id + `dev link set ` + id + `a up; ip -n ` + id + `dev addr add 10.9.0.2/24 dev ` + id + `a; ip -n ` + id + `dev route add default via 10.9.0.1
ip -n ` + id + `dev2 link set ` + id + `c up; ip -n ` + id + `dev2 addr add 10.9.0.3/24 dev ` + id + `c; ip -n ` + id + `dev2 route add default via 10.9.0.1
ip -n ` + id + `net link set ` + id + `f up; ip -n ` + id + `net addr add 10.8.0.2/24 dev ` + id + `f; ip -n ` + id + `net route add default via 10.8.0.1
`
	if out, err := sh(setup); err != nil {
		t.Skipf("no namespaces to try it in: %v: %s", err, out)
	}
	dir := t.TempDir()
	load := func(macs []string) {
		t.Helper()
		body, err := DayZero(443, 22, "lan0").WithPaused("lan0", macs).RenderFor(time.Now(), "wan0")
		if err != nil {
			t.Fatal(err)
		}
		f := filepath.Join(dir, "rs.nft")
		os.WriteFile(f, []byte(body), 0o600)
		if out, err := sh("ip netns exec " + ns("rtr") + " nft -f " + f); err != nil {
			t.Fatalf("nft: %v: %s", err, out)
		}
	}
	load(nil)
	if out, err := sh("ip netns exec " + ns("dev") + " ping -c1 -W1 10.8.0.2"); err != nil {
		t.Fatalf("not paused, no internet: %s", out)
	}
	// A ping running, then the pause: it stops.
	bg := exec.Command("ip", "netns", "exec", ns("dev"), "ping", "-i", "0.2", "-c", "20", "-W", "1", "10.8.0.2")
	var outb strings.Builder
	bg.Stdout = &outb
	bg.Start()
	time.Sleep(1200 * time.Millisecond)
	load([]string{"aa:bb:cc:00:11:22"})
	bg.Wait()
	got := outb.String()
	if !strings.Contains(got, "received") || strings.Contains(got, " 20 received") || strings.Contains(got, " 0 received") {
		t.Errorf("the running ping did not stop at the pause (or never ran):\n%s", got)
	}
	if out, err := sh("ip netns exec " + ns("dev") + " ping -c1 -W1 10.8.0.2"); err == nil {
		t.Errorf("paused, and the internet answers: %s", out)
	}
	if out, err := sh("ip netns exec " + ns("dev") + " ping -c1 -W1 10.9.0.1"); err != nil {
		t.Errorf("paused, and the router itself does not answer: %s", out)
	}
	if out, err := sh("ip netns exec " + ns("dev2") + " ping -c1 -W1 10.8.0.2"); err != nil {
		t.Errorf("another device lost the internet: %s", out)
	}
	load(nil)
	if out, err := sh("ip netns exec " + ns("dev") + " ping -c1 -W1 10.8.0.2"); err != nil {
		t.Errorf("resumed, and still no internet: %s", out)
	}
	// Everyone: neither device reaches the internet; both still reach the router.
	load([]string{"everyone"})
	for _, d := range []string{"dev", "dev2"} {
		if out, err := sh("ip netns exec " + ns(d) + " ping -c1 -W1 10.8.0.2"); err == nil {
			t.Errorf("everyone paused, and %s reaches the internet: %s", d, out)
		}
		if out, err := sh("ip netns exec " + ns(d) + " ping -c1 -W1 10.9.0.1"); err != nil {
			t.Errorf("everyone paused, and %s does not reach the router: %s", d, out)
		}
	}
}
