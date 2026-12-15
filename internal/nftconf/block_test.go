package nftconf

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

/* 1.157.0: a device kept from a far end -- a drop per address, by the
 * device's hardware address and the far end's address, first in the
 * forward chain, ahead of the established rule; once each; nothing that
 * is not an address. */
func TestBlockedRules(t *testing.T) {
	base := DayZero(443, 22, "eth1")
	rs := base.WithBlocked("eth1", []Blocked{
		{MAC: "AA:BB:CC:00:11:22", What: "www.youtube.com", Addrs: []string{"2a00:1450:400e:80c::200e", "::ffff:142.250.74.110", "142.250.74.110", "not-an-address", "fe80::1%eth1"}},
		{MAC: "aa:bb:cc:00:11:22", What: "1.1.1.1", Addrs: []string{"1.1.1.1"}},
		{MAC: "aa:bb:cc:00:11:33", What: "1.1.1.1", Addrs: []string{"1.1.1.1"}},
		{MAC: "bad", What: "x", Addrs: []string{"1.1.1.1"}},
	})
	if errs := rs.Validate(); len(errs) > 0 {
		t.Fatal(errs)
	}
	var fwd []string
	for _, r := range rs.Rules {
		if r.Chain == "forward" {
			fwd = append(fwd, r.ID+" "+r.MAC+" "+r.To+" "+r.In+" "+r.Action)
		}
	}
	want := []string{
		"auto_blk_aabbcc001122_0 aa:bb:cc:00:11:22 142.250.74.110 eth1 drop",
		"auto_blk_aabbcc001122_1 aa:bb:cc:00:11:22 2a00:1450:400e:80c::200e eth1 drop",
		"auto_blk_aabbcc001122_2 aa:bb:cc:00:11:22 1.1.1.1 eth1 drop",
		"auto_blk_aabbcc001133_0 aa:bb:cc:00:11:33 1.1.1.1 eth1 drop",
	}
	if len(fwd) < len(want)+1 || strings.Join(fwd[:len(want)], "\n") != strings.Join(want, "\n") || !strings.HasPrefix(fwd[len(want)], "fwd_established ") {
		t.Fatalf("the forward chain:\n%s", strings.Join(fwd, "\n"))
	}
	if rs.Rules[0].Label != "blocked for aa:bb:cc:00:11:22: www.youtube.com" || !rs.Rules[0].Quick {
		t.Errorf("label: %+v", rs.Rules[0])
	}
	body, err := rs.RenderFor(time.Now(), "eth0")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{
		`iifname "eth1" ether saddr aa:bb:cc:00:11:22 ip daddr 142.250.74.110 counter name "panel_rule_auto_blk_aabbcc001122_0" drop`,
		`iifname "eth1" ether saddr aa:bb:cc:00:11:22 ip6 daddr 2a00:1450:400e:80c::200e counter name "panel_rule_auto_blk_aabbcc001122_1" drop`,
	} {
		if !strings.Contains(body, w) {
			t.Errorf("not rendered: %s\n%s", w, body)
		}
	}
	if base.WithBlocked("eth1", nil) != base {
		t.Error("nothing to add changed the ruleset")
	}
	// A long name, or one with a line break, still makes a label the ruleset takes.
	long := base.WithBlocked("eth1", []Blocked{{MAC: "aa:bb:cc:00:11:22", What: strings.Repeat("a", 200) + "\nx", Addrs: []string{"1.1.1.1"}}})
	if errs := long.Validate(); len(errs) > 0 {
		t.Errorf("a long name: %v", errs)
	}
	nl := base.WithBlocked("eth1", []Blocked{{MAC: "aa:bb:cc:00:11:22", What: "a\nb\rc", Addrs: []string{"1.1.1.1"}}})
	if nl.Rules[0].Label != "blocked for aa:bb:cc:00:11:22: a b c" {
		t.Errorf("line breaks: %q", nl.Rules[0].Label)
	}
}

/* On a real kernel: a device blocked from one far address loses a
 * connection already running to it, while it still reaches another, and
 * another device still reaches the blocked one. */
func TestBlockedRulesOnAKernel(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	for _, p := range []string{"ip", "nft", "ping"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("no " + p)
		}
	}
	id := "bk" + strings.ReplaceAll(t.Name()[len(t.Name())-6:], "/", "")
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
ip -n ` + id + `net link set ` + id + `f up; ip -n ` + id + `net addr add 10.8.0.2/24 dev ` + id + `f; ip -n ` + id + `net addr add 10.8.0.3/24 dev ` + id + `f; ip -n ` + id + `net route add default via 10.8.0.1
`
	if out, err := sh(setup); err != nil {
		t.Skipf("no namespaces to try it in: %v: %s", err, out)
	}
	dir := t.TempDir()
	load := func(blocks []Blocked) {
		t.Helper()
		body, err := DayZero(443, 22, "lan0").WithBlocked("lan0", blocks).RenderFor(time.Now(), "wan0")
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
		t.Fatalf("not blocked, no answer: %s", out)
	}
	bg := exec.Command("ip", "netns", "exec", ns("dev"), "ping", "-i", "0.2", "-c", "20", "-W", "1", "10.8.0.2")
	var outb strings.Builder
	bg.Stdout = &outb
	bg.Start()
	time.Sleep(1200 * time.Millisecond)
	load([]Blocked{{MAC: "aa:bb:cc:00:11:22", What: "far", Addrs: []string{"10.8.0.2"}}})
	bg.Wait()
	got := outb.String()
	if !strings.Contains(got, "received") || strings.Contains(got, " 20 received") || strings.Contains(got, " 0 received") {
		t.Errorf("the running ping did not stop at the block (or never ran):\n%s", got)
	}
	if out, err := sh("ip netns exec " + ns("dev") + " ping -c1 -W1 10.8.0.2"); err == nil {
		t.Errorf("blocked, and the far end answers: %s", out)
	}
	if out, err := sh("ip netns exec " + ns("dev") + " ping -c1 -W1 10.8.0.3"); err != nil {
		t.Errorf("blocked from one address, and another does not answer: %s", out)
	}
	if out, err := sh("ip netns exec " + ns("dev2") + " ping -c1 -W1 10.8.0.2"); err != nil {
		t.Errorf("another device lost the far end: %s", out)
	}
	load(nil)
	if out, err := sh("ip netns exec " + ns("dev") + " ping -c1 -W1 10.8.0.2"); err != nil {
		t.Errorf("let through, and still no answer: %s", out)
	}
}
