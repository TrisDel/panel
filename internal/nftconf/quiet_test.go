package nftconf

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

/* An app kept off the network's multicast (1.128.3, decision 165): its
 * account's multicast and broadcast dropped first in the output chain,
 * and nothing else of its or anybody's. */
func TestQuietRules(t *testing.T) {
	base, _ := HostWith(443, 22, nil, nil, []string{"192.168.1.0/24"})
	rs := base.WithQuiet([]HostQuiet{{Module: "apps", Name: "Plex", UID: "998"}, {Module: "apps", Name: "Plex", UID: "998"}, {Name: "none"}})
	if errs := rs.Validate(); len(errs) > 0 {
		t.Fatal(errs)
	}
	var out []Rule
	for _, r := range rs.Rules {
		if r.Chain == "output" {
			out = append(out, r)
		}
	}
	if len(out) < 4 || out[0].ID != "auto_quiet_998_m4" || out[1].ID != "auto_quiet_998_m6" || out[2].ID != "auto_quiet_998_b4" {
		t.Fatalf("not first in the output chain, once each: %+v", out)
	}
	body, err := rs.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"meta skuid 998 ip daddr 224.0.0.0/4", "meta skuid 998 ip6 daddr ff00::/8", "meta skuid 998 ip daddr 255.255.255.255"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if base.WithQuiet(nil) != base {
		t.Error("nothing to add changed the ruleset")
	}
	// An account is the panel's own rules' to match, on what is sent, by number.
	for _, bad := range []Rule{
		{ID: "mine", Action: "drop", Chain: "output", UID: "998"},
		{ID: "auto_x", Action: "drop", Chain: "input", UID: "998"},
		{ID: "auto_x", Action: "drop", Chain: "output", UID: "plex"},
		{ID: "auto_x", Action: "drop", Chain: "output", UID: "0"},
	} {
		c := *base
		c.Rules = append(append([]Rule{}, base.Rules...), bad)
		if len(c.Validate()) == 0 {
			t.Errorf("taken: %+v", bad)
		}
	}
}

/* And on a real kernel, where there is one to use: in a network
 * namespace of its own, the account's multicast and broadcast are refused
 * as they are sent, its packets to one address are not, and another
 * account's are not. */
func TestQuietRulesOnAKernel(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	for _, p := range []string{"unshare", "nft", "ip", "python3"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip("no " + p)
		}
	}
	base, _ := HostWith(443, 22, nil, nil, []string{"192.168.1.0/24"})
	body, err := base.WithQuiet([]HostQuiet{{Module: "apps", Name: "Test", UID: "998"}}).Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "rs.nft"), []byte(body), 0o600)
	os.WriteFile(filepath.Join(dir, "send.py"), []byte(`import os, socket, sys
os.setgid(int(sys.argv[1])); os.setuid(int(sys.argv[1]))
for dst in ["239.255.255.250", "255.255.255.255", "127.0.0.1"]:
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
    try:
        s.sendto(b"M-SEARCH", (dst, 1900)); print(sys.argv[1], dst, "sent")
    except OSError:
        print(sys.argv[1], dst, "refused")
`), 0o644)
	script := "ip link set lo up && ip link set lo multicast on && ip route add 224.0.0.0/4 dev lo && " +
		"ip route add 255.255.255.255 dev lo && nft -f " + dir + "/rs.nft && python3 " + dir + "/send.py 998 && python3 " + dir + "/send.py 999"
	out, err := exec.Command("unshare", "-n", "sh", "-c", script).CombinedOutput()
	if err != nil {
		t.Skipf("no network namespace to try it in: %v: %s", err, out)
	}
	for _, want := range []string{"998 239.255.255.250 refused", "998 255.255.255.255 refused", "998 127.0.0.1 sent",
		"999 239.255.255.250 sent", "999 255.255.255.255 sent"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("want %q in:\n%s", want, out)
		}
	}
}
