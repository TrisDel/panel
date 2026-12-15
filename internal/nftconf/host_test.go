package nftconf

import (
	"strings"
	"testing"
	"time"
)

var hostServices = []HostService{
	{Module: "media", Name: "Jellyfin", Proto: "tcp", Port: "8096", Scope: "anywhere"},
	{Module: "nas", Name: "SMB", Proto: "tcp", Port: "445", Scope: "local"},
}

func TestTheBaseFirewallRendersAndLoads(t *testing.T) {
	rs, skipped := Host(8443, 2222, hostServices, nil)
	if errs := rs.Validate(); len(errs) > 0 {
		t.Fatal(errs)
	}
	body, err := rs.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	checkWithRealNft(t, body)
	for _, want := range []string{"# panel-mode: host", "tcp dport 8443 ", "tcp dport 2222 ", "tcp dport 80 ",
		"tcp dport 8096 ", "policy drop"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q:\n%s", want, body)
		}
	}
	// Nothing about the machine's interfaces, and nothing routed.
	for _, not := range []string{"iifname", "masquerade", "dnat", "chain postrouting", "chain prerouting"} {
		if strings.Contains(body, not) {
			t.Errorf("a base firewall has %q:\n%s", not, body)
		}
	}
	// "Local network" is left closed until it means something (and said).
	if strings.Contains(body, "dport 445") || strings.Join(skipped, ",") != "SMB (tcp/445)" {
		t.Errorf("local scope: skipped %v", skipped)
	}
}

// The person's rules come after the automatic ones: a drop of everything
// cannot close the panel or SSH (decision 5).
func TestOwnRulesCannotCloseThePanel(t *testing.T) {
	custom := []Rule{{ID: "shut", Action: "drop", Chain: "input", Label: "everything else"}}
	rs, _ := Host(443, 22, nil, custom)
	var order []string
	for _, r := range rs.Rules {
		order = append(order, r.ID)
	}
	if order[len(order)-1] != "shut" {
		t.Errorf("custom rules are not last: %v", order)
	}
	if errs := rs.Validate(); len(errs) > 0 {
		t.Errorf("refused: %v", errs)
	}
}

func TestOwnRulesAreAboutThisMachineOnly(t *testing.T) {
	good := Ruleset{Rules: []Rule{{ID: "web", Action: "accept", Chain: "input", Proto: "tcp", Port: "8080"}}}
	if errs := CheckCustom(good); len(errs) > 0 {
		t.Errorf("a plain input rule: %v", errs)
	}
	for name, bad := range map[string]Ruleset{
		"forward":      {Rules: []Rule{{ID: "f", Action: "accept", Chain: "forward"}}},
		"auto id":      {Rules: []Rule{{ID: "auto_panel", Action: "drop", Chain: "input"}}},
		"a port fwd":   {NAT: []NATRule{{ID: "n", Kind: "forward"}}},
		"raw nftables": {Custom: "flush ruleset"},
	} {
		if len(CheckCustom(bad)) == 0 {
			t.Errorf("%s was accepted", name)
		}
	}
}

// Review M5 (1.96.0): replies go out before any own output rule.
func TestOwnOutputRulesCannotDropTheReplies(t *testing.T) {
	rs, _ := Host(443, 22, nil, []Rule{{ID: "shut", Action: "drop", Chain: "output"}})
	for _, r := range rs.Rules {
		if r.Chain != "output" {
			continue
		}
		if !(r.ID == "auto_established_out" && r.Established) {
			t.Errorf("the first output rule is %s", r.ID)
		}
		break
	}
	// Neighbour discovery is not tracked, so it needs its own (follow-up).
	sawND := false
	for _, r := range rs.Rules {
		if r.Chain == "output" && r.ID == "shut" {
			break
		}
		if r.Chain == "output" && r.Proto == "icmpv6" && r.Action == "accept" {
			sawND = true
		}
	}
	if !sawND {
		t.Error("IPv6 neighbour discovery can be dropped by an own output rule")
	}
	body, err := rs.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	checkWithRealNft(t, body)
}

// Review L3 (1.96.0): a long name, or a port declared twice, cannot break
// the base firewall.
func TestLongNamesAndRepeatsDoNotBreakTheBaseFirewall(t *testing.T) {
	rs, _ := Host(443, 22, []HostService{
		{Module: "media", Name: "Jellyfin media server HTTP", Proto: "tcp", Port: "8096", Scope: "anywhere"},
		{Module: "media2", Name: "Jellyfin again", Proto: "tcp", Port: "8096", Scope: "anywhere"},
	}, nil)
	if errs := rs.Validate(); len(errs) > 0 {
		t.Fatal(errs)
	}
	n := 0
	for _, r := range rs.Rules {
		if r.Port == "8096" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d rules for one port", n)
	}
}
