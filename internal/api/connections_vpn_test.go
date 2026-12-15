package api

import (
	"context"
	"encoding/json"
	"net/netip"
	"testing"

	"panel/internal/purpose"
)

/* The VPN's devices and its tunnel, named and said (1.186.0, decision
 * 375): the operator's phone opening the panel over the VPN had read
 * "This panel · Not recognised". */
func TestTheVPNsConnectionsAreSaid(t *testing.T) {
	var o vpnOverview
	json.Unmarshal([]byte(`{"model":{"listen_port":51820,"peers":[
		{"name":"Robin's phone","public_key":"K1","allowed_ips":["10.0.1.12/32"]},
		{"name":"Laptop","public_key":"K2","allowed_ips":["10.0.1.13/32","fd00:1::13/128"]},
		{"name":"","public_key":"K3","allowed_ips":["10.0.1.14/32","bad"]},
		{"name":"Cottage","public_key":"K4","allowed_ips":["192.168.50.0/24"]}]},
		"state":{"up":true,"interface":{"listen_port":51821,"peers":[{"public_key":"K1","endpoint":"[::ffff:198.51.100.7]:40001"},{"public_key":"K2","endpoint":"bad"},{"public_key":"K3","endpoint":"203.0.113.50:7"}]}}}`), &o)
	v := o.info([]netip.Addr{netip.MustParseAddr("10.0.1.1"), netip.MustParseAddr("192.168.50.1")})
	if v.Port != 51821 || len(v.Peers) != 4 || v.Peers[0].Endpoint.String() != "198.51.100.7:40001" || v.Peers[1].Endpoint.IsValid() || len(v.Peers[2].Nets) != 1 {
		t.Fatalf("read: %+v", v)
	}
	conns := []connView{
		{Dir: "vpn", Proto: "tcp", Device: "10.0.1.12", Far: "10.0.1.1", FarPort: 443},
		{Dir: "vpn", Proto: "tcp", Device: "10.0.1.13", Far: "192.168.50.1", FarPort: 53},
		{Dir: "vpn", Proto: "tcp", Device: "10.0.1.99", Far: "192.168.50.40", FarPort: 445},
		{Dir: "vpn", Proto: "tcp", Device: "10.0.1.14", Far: "192.168.50.40", FarPort: 8096},
		{Dir: "out", Proto: "tcp", Device: "10.0.1.12", DeviceName: "10.0.1.12", Far: "142.250.74.110", FarPort: 443},
		{Dir: "out", Proto: "tcp", Device: "192.168.50.23", MAC: "aa", DeviceName: "TV", Far: "142.250.74.110", FarPort: 443},
		{Dir: "self", Proto: "udp", Far: "198.51.100.7", FarPort: 40001, LocalPort: 51821},
		{Dir: "self", Proto: "udp", Far: "203.0.113.9", FarPort: 5000, LocalPort: 51821},
		{Dir: "self", Proto: "tcp", Far: "203.0.113.9", FarPort: 5000, LocalPort: 51821},
		{Dir: "self", Proto: "udp", Far: "203.0.113.9", FarPort: 5000, LocalPort: 51820},
		{Dir: "self", Proto: "udp", Far: "::ffff:198.51.100.7", FarPort: 40001, LocalPort: 51821},
		{Dir: "out", Proto: "tcp", Device: "10.0.1.14", DeviceName: "10.0.1.14", Far: "1.1.1.1", FarPort: 443},
		{Dir: "self", Proto: "udp", DeviceName: "x", Far: "203.0.113.50", FarPort: 7, LocalPort: 51821},
	}
	for i := range conns {
		conns[i].Guess = purpose.Guess{Group: purpose.Unknown, Doing: "Not recognised"}
	}
	sayVPN(conns, v)
	want := []string{
		"Robin's phone|vpn|Using the panel, over the VPN",
		"Laptop|vpn|Asking names, over the VPN",
		"A device on the VPN|vpn|Using the shares on 192.168.50.40, over the VPN",
		"A device on the VPN|vpn|Reaching 192.168.50.40, over the VPN",
		"Robin's phone|unknown|Not recognised",
		"TV|unknown|Not recognised",
		"Robin's phone|vpn|Connected to the VPN, from outside",
		"|vpn|Connected to the VPN, from outside",
		"|unknown|Not recognised",
		"|unknown|Not recognised",
		"Robin's phone|vpn|Connected to the VPN, from outside",
		"10.0.1.14|unknown|Not recognised",
		"x|vpn|Connected to the VPN, from outside",
	}
	for i, c := range conns {
		if got := c.DeviceName + "|" + c.Group + "|" + c.Doing; got != want[i] {
			t.Errorf("%d: %s, not %s", i, got, want[i])
		}
	}
	if !conns[0].Known || conns[0].Basis != "Robin's phone is on the VPN, at 10.0.1.12; port 443 of this panel." {
		t.Errorf("why: %+v", conns[0].Guess)
	}
	if conns[3].Basis != "A device on the VPN is on the VPN, at 10.0.1.14; port 8096 at home." {
		t.Errorf("why, at home: %s", conns[3].Basis)
	}
	if conns[6].Basis != "Robin's phone's VPN, from where it is now: WireGuard's port on this panel, 51821." ||
		conns[7].Basis != "From outside to WireGuard's port on this panel, 51821." {
		t.Errorf("the tunnel's why: %s / %s", conns[6].Basis, conns[7].Basis)
	}
	// The panel's words, port by port.
	for _, c := range []struct {
		panel bool
		port  uint16
		want  string
	}{{true, 80, "Using the panel, over the VPN"}, {true, 853, "Asking names, over the VPN"}, {true, 22, "SSH to the panel, over the VPN"},
		{true, 139, "Using the shares, over the VPN"}, {true, 445, "Using the shares, over the VPN"}, {true, 9, "Reaching the panel, over the VPN"},
		{false, 139, "Using the shares on m, over the VPN"}, {false, 443, "Reaching m, over the VPN"}} {
		if got := overVPN(c.panel, "m", c.port); got != c.want {
			t.Errorf("%v %d: %s", c.panel, c.port, got)
		}
	}
	// No VPN: nothing said of a port nought, nor of devices.
	none := []connView{{Dir: "self", Proto: "udp", Far: "203.0.113.9", LocalPort: 0}}
	none[0].Guess = purpose.Guess{Group: purpose.Unknown}
	sayVPN(none, vpnOverview{}.info(nil))
	if none[0].Group != purpose.Unknown {
		t.Errorf("no VPN: %+v", none[0])
	}
	// The port as the model has it, when the tunnel says none.
	var o2 vpnOverview
	json.Unmarshal([]byte(`{"model":{"listen_port":51820,"peers":[]},"state":{"interface":{"listen_port":0,"peers":[]}}}`), &o2)
	if p := o2.info(nil).Port; p != 51820 {
		t.Errorf("the model's port: %d", p)
	}
	// Not answering: still knows which addresses are this machine's.
	if len(mkTestPanel(t).srv.vpnNow(context.Background()).Own) == 0 {
		t.Error("no VPN module: this machine's addresses not known")
	}
	if (vpnInfo{}).isOwn("x") || !v.isOwn("::ffff:10.0.1.1") {
		t.Error("own")
	}
	if len(ownAddrs()) == 0 {
		t.Error("this machine has no address")
	}
}

/* A tunnel dialing out, by its name (1.211.0): this panel to its far end,
 * from any port of its own. */
func TestATunnelDialingOutIsNamed(t *testing.T) {
	v := vpnInfo{Out: []vpnOut{{Label: "Proton US", Far: netip.MustParseAddrPort("185.159.157.13:51820")}}}
	conns := []connView{
		{Dir: "self", Proto: "udp", Far: "185.159.157.13", FarPort: 51820, LocalPort: 40123},
		{Dir: "self", Proto: "udp", Far: "185.159.157.13", FarPort: 443, LocalPort: 40123},
	}
	sayVPN(conns, v)
	if g := conns[0].Guess; g.Group != purpose.VPN || g.Doing != "The VPN tunnel Proton US" || g.Block == "" {
		t.Errorf("the tunnel: %+v", g)
	}
	if conns[1].Guess.Known {
		t.Errorf("another port at the same address is not the tunnel: %+v", conns[1].Guess)
	}
}
