package nftconf

import (
	"strings"
	"testing"
	"time"
)

/* Other panels can find this one: the mDNS group's port is open on a
 * router and on a plain device, and a router's stored model is not
 * changed by it. */
func TestMDNSIsLetIn(t *testing.T) {
	rs := DayZero(443, 22, "eth1")
	before := len(rs.Rules)
	out, err := rs.RenderFor(time.Now(), "eth0")
	if err != nil {
		t.Fatal(err)
	}
	// From the LAN only, and after the blocklist.
	if !strings.Contains(out, "iifname \"eth1\" ip daddr 224.0.0.251 udp dport 5353 counter name \"panel_rule_auto_mdns\" accept") {
		t.Errorf("a router does not let mDNS in from its LAN, and only there:\n%s", out)
	}
	if b, m := strings.Index(out, "panel_rule_blocklist"), strings.Index(out, "panel_rule_auto_mdns"); b < 0 || m < b {
		t.Errorf("mDNS is let in before the blocklist is looked at:\n%s", out)
	}
	// A router with no LAN named has no local side to be found on.
	if out, _ := DayZero(443, 22, "").RenderFor(time.Now(), "eth0"); strings.Contains(out, "auto_mdns") {
		t.Errorf("mDNS let in with no LAN:\n%s", out)
	}
	if len(rs.Rules) != before {
		t.Error("rendering changed the stored model")
	}
	host, _ := Host(443, 22, nil, nil)
	hout, err := host.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(hout, "ip daddr 224.0.0.251 udp dport 5353 counter name \"panel_rule_auto_mdns\" accept") {
		t.Errorf("a plain device does not let mDNS in:\n%s", hout)
	}
}
