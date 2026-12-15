package homecards

import "testing"

/* More than one tunnel (1.211.0): how many are up, the devices over them,
 * and the one that's down named. */
func TestTheCardCountsTunnels(t *testing.T) {
	c := VPNTunnels([]VPNTunnel{{Tunnel: "wg0", First: true, Label: "Home", Up: true, Peers: 2},
		{Tunnel: "wg1", Label: "Proton US", Up: true, Devices: 2}, {Tunnel: "wg2", Label: "Mullvad NL", Devices: 1}})
	if c.Number.Value == nil || *c.Number.Value != 2 || c.Number.Unit != " of 3" || c.Number.Caption != "tunnels up" {
		t.Errorf("the number: %+v", c.Number)
	}
	if c.Level != "bad" || c.Msg != "the VPN tunnel Mullvad NL is not running" {
		t.Errorf("the one down: %s %q", c.Level, c.Msg)
	}
	if c.Number.Figures[0].Value != "3" {
		t.Errorf("the devices: %+v", c.Number.Figures)
	}
	got := VPNTunnelChanges(map[string]bool{"wg1": true, "wg2": true}, map[string]bool{"wg1": true, "wg2": false, "wg3": true},
		map[string]string{"wg2": "Mullvad NL", "wg3": "New"})
	if len(got) != 1 || got[0].Text != "The VPN tunnel Mullvad NL went down" || got[0].Level != "bad" {
		t.Errorf("the moments: %+v (a tunnel new since is no moment)", got)
	}
}
