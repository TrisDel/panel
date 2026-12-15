package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"panel/internal/conntrack"
	"panel/internal/devid"
	"panel/internal/linuxnetinfo"
)

/* 1.156.0: only what crosses the house's edge, each with its device and
 * the right way round -- into the house is down, whichever end opened it. */
func TestTheFlowsThatCrossTheEdgeAreKeptTheRightWayRound(t *testing.T) {
	_, lan, _ := net.ParseCIDR("192.168.50.0/24")
	_, lan6, _ := net.ParseCIDR("fd00::/64")
	nets := []*net.IPNet{lan, lan6}
	own := []net.IP{net.ParseIP("192.168.50.1"), net.ParseIP("203.0.113.5")}
	est := func(f conntrack.Flow) conntrack.Flow {
		if f.Proto == "" {
			f.Proto = "tcp"
		}
		if f.Proto == "tcp" && f.State == "" {
			f.State = "ESTABLISHED"
		}
		f.Replied = true
		return f
	}
	cases := []struct {
		name string
		f    conntrack.Flow
		want string // dir device far farPort localPort down up, or "" for dropped
	}{
		{"a device out", est(conntrack.Flow{Src: "192.168.50.23", Dst: "142.250.74.110", SPort: 50122, DPort: 443,
			RSrc: "142.250.74.110", RDst: "203.0.113.5", BytesOrig: 10, BytesReply: 900}),
			"out 192.168.50.23 142.250.74.110 443 50122 900 10"},
		{"this panel out", est(conntrack.Flow{Src: "203.0.113.5", Dst: "87.239.103.135", SPort: 40000, DPort: 443,
			RSrc: "87.239.103.135", RDst: "203.0.113.5", BytesOrig: 5, BytesReply: 7}),
			"self  87.239.103.135 443 40000 7 5"},
		{"in, forwarded to a device", est(conntrack.Flow{Src: "198.51.100.4", Dst: "203.0.113.5", SPort: 60000, DPort: 2222,
			RSrc: "192.168.50.40", RDst: "198.51.100.4", RSPort: 22, RDPort: 60000, BytesOrig: 300, BytesReply: 40}),
			"in 192.168.50.40 198.51.100.4 60000 22 300 40"},
		{"in, to a device's own v6 address", est(conntrack.Flow{Src: "2001:db8::9", Dst: "fd00::40", SPort: 60000, DPort: 443,
			RSrc: "fd00::40", RDst: "2001:db8::9"}),
			"in fd00::40 2001:db8::9 60000 443 0 0"},
		{"a device to the panel", est(conntrack.Flow{Src: "192.168.50.23", Dst: "192.168.50.1", DPort: 53, RSrc: "192.168.50.1"}), ""},
		{"a device to a device", est(conntrack.Flow{Src: "192.168.50.23", Dst: "192.168.50.40", RSrc: "192.168.50.40"}), ""},
		{"loopback", est(conntrack.Flow{Src: "127.0.0.1", Dst: "127.0.0.1", RSrc: "127.0.0.1"}), ""},
		{"multicast", est(conntrack.Flow{Proto: "udp", Src: "192.168.50.23", Dst: "239.255.255.250", RSrc: "239.255.255.250"}), ""},
		{"tcp not established", conntrack.Flow{Proto: "tcp", State: "TIME_WAIT", Replied: true, Src: "192.168.50.23", Dst: "1.1.1.1", RSrc: "1.1.1.1"}, ""},
		{"udp unanswered", conntrack.Flow{Proto: "udp", Src: "192.168.50.23", Dst: "1.1.1.1", RSrc: "1.1.1.1"}, ""},
	}
	for _, c := range cases {
		v, ok := viewOf(c.f, nets, own)
		got := ""
		if ok {
			got = v.Dir + " " + v.Device + " " + v.Far + " " + strconv.Itoa(int(v.FarPort)) + " " + strconv.Itoa(int(v.LocalPort)) + " " +
				strconv.Itoa(int(v.Down)) + " " + strconv.Itoa(int(v.Up))
		}
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

/* The device's name and kind, the far end's name, and a rate from the
 * counters since the last ask -- none on the first, nor a minute later. */
func TestFlowsAreNamedAndRated(t *testing.T) {
	_, lan, _ := net.ParseCIDR("192.168.50.0/24")
	nets := []*net.IPNet{lan}
	own := []net.IP{net.ParseIP("203.0.113.5")}
	fw := newFlowWatch()
	now := time.Unix(1791480000, 0)
	fw.names.Add("www.youtube.com", []netip.Addr{netip.MustParseAddr("142.250.74.110")}, now)
	clients := []clientView{{Client: linuxnetinfo.Client{MAC: "aa:aa:aa:aa:aa:02", Name: "aidenpc",
		Addresses: []linuxnetinfo.ClientAddress{{Addr: "192.168.50.23"}}}, Device: &devid.Identity{Kind: "Windows PC"}}}
	flow := func(orig, reply uint64) conntrack.Flow {
		return conntrack.Flow{ID: 7, Proto: "tcp", State: "ESTABLISHED", Replied: true, Counted: true,
			Src: "192.168.50.23", Dst: "142.250.74.110", SPort: 5, DPort: 443, RSrc: "142.250.74.110", RDst: "203.0.113.5",
			BytesOrig: orig, BytesReply: reply}
	}
	got := fw.annotate([]conntrack.Flow{flow(100, 1000)}, nets, own, clients, now)
	if len(got) != 1 || got[0].DeviceName != "aidenpc" || got[0].Kind != "Windows PC" || got[0].MAC != "aa:aa:aa:aa:aa:02" ||
		got[0].Name != "www.youtube.com" || got[0].RateDown != nil {
		t.Fatalf("first: %+v", got)
	}
	got = fw.annotate([]conntrack.Flow{flow(300, 5000)}, nets, own, clients, now.Add(2*time.Second))
	if got[0].RateDown == nil || *got[0].RateDown != 2000 || *got[0].RateUp != 100 {
		t.Errorf("rates: %+v", got[0])
	}
	got = fw.annotate([]conntrack.Flow{flow(400, 6000)}, nets, own, clients, now.Add(2*time.Minute))
	if got[0].RateDown != nil {
		t.Errorf("a rate over two minutes: %v", *got[0].RateDown)
	}
	// Busiest first.
	other := flow(0, 0)
	other.ID, other.Dst, other.BytesOrig, other.BytesReply = 8, "1.1.1.1", 1, 1
	got = fw.annotate([]conntrack.Flow{other, flow(500, 7000)}, nets, own, clients, now.Add(3*time.Minute))
	if got[0].ID != 7 {
		t.Errorf("not busiest first: %+v", got)
	}
}

/* 1.157.0: /names -- for each name asked, the addresses the house was
 * given for it lately, none for one it was not; at most namesMost names. */
func TestTheAddressesOfANameAreSaid(t *testing.T) {
	fw := newFlowWatch()
	now := time.Now()
	fw.names.Add("www.youtube.com", []netip.Addr{netip.MustParseAddr("142.250.74.110"), netip.MustParseAddr("2a00:1450:400e:80c::200e")}, now)
	fw.names.Add("example.com", []netip.Addr{netip.MustParseAddr("93.184.216.34")}, now)
	got := fw.addrsOf([]string{"WWW.YouTube.com.", "nothing.example", ""}, now)
	if len(got) != 2 || fmt.Sprint(got["www.youtube.com"]) != "[142.250.74.110 2a00:1450:400e:80c::200e]" || got["nothing.example"] == nil || len(got["nothing.example"]) != 0 {
		t.Errorf("%v", got)
	}
	many := make([]string, namesMost+3)
	for i := range many {
		many[i] = fmt.Sprintf("n%d.example", i)
	}
	if got := fw.addrsOf(many, now); len(got) != namesMost {
		t.Errorf("%d names answered", len(got))
	}
	// Served, to a reader only.
	h := handleNames(fw)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/names?name=example.com", nil)
	req.Header.Set("X-Panel-Grants", "net.access")
	h(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"example.com":["93.184.216.34"]`) {
		t.Errorf("served: %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	h(rec, httptest.NewRequest("GET", "/names?name=example.com", nil))
	if rec.Code == 200 {
		t.Errorf("served without the grant: %s", rec.Body)
	}
}

/* A device on the VPN (1.186.0, decision 375): to this machine or one at
 * home it is "vpn", the device the VPN's address; out to the internet it is
 * a device's like any other. Without the VPN's network known it was this
 * panel's own, with the device as the far end -- "Not recognised". */
func TestADeviceOnTheVPNIsADevice(t *testing.T) {
	_, lan, _ := net.ParseCIDR("192.168.50.0/24")
	_, vpn, _ := net.ParseCIDR("10.0.1.0/24")
	nets := []*net.IPNet{lan}
	own := []net.IP{net.ParseIP("192.168.50.1"), net.ParseIP("10.0.1.1"), net.ParseIP("203.0.113.5")}
	est := func(f conntrack.Flow) conntrack.Flow {
		f.Proto, f.State, f.Replied = "tcp", "ESTABLISHED", true
		return f
	}
	say := func(v flowView, ok bool) string {
		if !ok {
			return ""
		}
		return v.Dir + " " + v.Device + " " + v.Far + " " + strconv.Itoa(int(v.FarPort)) + " " + strconv.Itoa(int(v.LocalPort)) + " " +
			strconv.Itoa(int(v.Down)) + " " + strconv.Itoa(int(v.Up))
	}
	toPanel := est(conntrack.Flow{Src: "10.0.1.12", Dst: "10.0.1.1", SPort: 61778, DPort: 443, RSrc: "10.0.1.1", BytesOrig: 40, BytesReply: 900})
	for _, c := range []struct {
		name string
		f    conntrack.Flow
		want string
	}{
		{"to the panel", toPanel, "vpn 10.0.1.12 10.0.1.1 443 61778 900 40"},
		{"to the panel's LAN address", est(conntrack.Flow{Src: "10.0.1.12", Dst: "192.168.50.1", SPort: 5, DPort: 53, RSrc: "192.168.50.1"}), "vpn 10.0.1.12 192.168.50.1 53 5 0 0"},
		{"to a device at home", est(conntrack.Flow{Src: "10.0.1.12", Dst: "192.168.50.40", SPort: 6, DPort: 445, RSrc: "192.168.50.40", BytesOrig: 1, BytesReply: 2}), "vpn 10.0.1.12 192.168.50.40 445 6 2 1"},
		{"out to the internet", est(conntrack.Flow{Src: "10.0.1.12", Dst: "142.250.74.110", SPort: 7, DPort: 443, RSrc: "142.250.74.110", BytesOrig: 3, BytesReply: 4}), "out 10.0.1.12 142.250.74.110 443 7 4 3"},
		{"the panel to a device on the VPN", est(conntrack.Flow{Src: "10.0.1.1", Dst: "10.0.1.12", RSrc: "10.0.1.12"}), ""},
	} {
		if got := say(viewOf(c.f, nets, own, vpn)); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
	// Not known as the VPN's: as before.
	if got := say(viewOf(toPanel, nets, own)); got != "self  10.0.1.12 61778 0 40 900" {
		t.Errorf("without the VPN's network: %q", got)
	}
	// Through annotate, as /flows does.
	fw := newFlowWatch()
	if out := fw.annotate([]conntrack.Flow{toPanel}, nets, own, nil, time.Now(), vpn); len(out) != 1 || out[0].Dir != "vpn" {
		t.Errorf("annotated: %+v", out)
	}
	// The VPN's networks: its tunnels', not the LAN's.
	got := tunnelNetworks([]linuxnetinfo.Fact{{Interface: "eth1", Role: linuxnetinfo.Lan, Network: "192.168.50.0/24"},
		{Interface: "wg0", Role: linuxnetinfo.Tunnel, Network: "10.0.1.0/24"}, {Interface: "wg1", Role: linuxnetinfo.Tunnel},
		{Interface: "wg2", Role: linuxnetinfo.Tunnel, Network: "nonsense"}})
	if len(got) != 1 || got[0].String() != "10.0.1.0/24" {
		t.Errorf("tunnels: %v", got)
	}
}

/* The busiest only, when asked for a limit (1.188.0): kept as they are
 * read, listed busiest first and the oldest of equals first, the same as
 * the whole list would put them -- and what is said of every connection
 * counted over all of them, kept or not: how many, by how many devices,
 * how fast. The next look's rates need every one remembered. */
func TestFlowsKeepTheBusiest(t *testing.T) {
	_, lan, _ := net.ParseCIDR("192.168.50.0/24")
	nets := []*net.IPNet{lan}
	own := []net.IP{net.ParseIP("203.0.113.5")}
	now := time.Unix(1791480000, 0)
	mk := func(id uint32, dev string, bytes uint64, start int64) conntrack.Flow {
		return conntrack.Flow{ID: id, Proto: "tcp", State: "ESTABLISHED", Replied: true, Counted: true,
			Src: dev, Dst: "142.250.74.110", SPort: uint16(id), DPort: 443, RSrc: "142.250.74.110", RDst: "203.0.113.5",
			BytesOrig: 0, BytesReply: bytes, Start: start}
	}
	all := []conntrack.Flow{
		mk(1, "192.168.50.10", 50, 10), mk(2, "192.168.50.11", 900, 10), mk(3, "192.168.50.10", 10, 10),
		mk(4, "192.168.50.12", 900, 5), mk(5, "192.168.50.13", 300, 10), mk(6, "192.168.50.10", 0, 10),
	}
	fw := newFlowWatch()
	whole := fw.annotate(all, nets, own, nil, now)
	fw = newFlowWatch()
	got, sums := fw.annotateTop(all, nets, own, nil, now, 3)
	ids := func(vs []flowView) []uint32 {
		out := []uint32{}
		for _, v := range vs {
			out = append(out, v.ID)
		}
		return out
	}
	if fmt.Sprint(ids(got)) != "[4 2 5]" || fmt.Sprint(ids(whole)[:3]) != "[4 2 5]" {
		t.Errorf("the busiest three: %v (the whole list begins %v)", ids(got), ids(whole))
	}
	if sums.total != 6 || len(sums.devices) != 4 {
		t.Errorf("said of all: %d connections, %d devices; want 6, 4", sums.total, len(sums.devices))
	}
	if len(fw.prev) != 6 {
		t.Errorf("the next look remembers %d, not every one (6)", len(fw.prev))
	}
	// Rated over all of them, kept or not.
	for i := range all {
		all[i].BytesReply += 100
	}
	_, sums = fw.annotateTop(all, nets, own, nil, now.Add(2*time.Second), 1)
	if !sums.rated || sums.down != 300 {
		t.Errorf("rates over all six: %v %v; want 300 down (50 each)", sums.rated, sums.down)
	}
}

/* The names are kept across a restart (1.226.0): saved when the module
 * stops, read back when it starts; without a directory, nothing kept. */
func TestNamesAreKeptAcrossARestart(t *testing.T) {
	dir := t.TempDir()
	logger := log.New(io.Discard, "", 0)
	ctx, cancel := context.WithCancel(context.Background())
	first := newFlowWatch()
	final := first.keep(ctx, dir, logger)
	first.names.Add("mask.icloud.com", []netip.Addr{netip.MustParseAddr("17.253.73.61")}, time.Now())
	cancel()
	final()

	second := newFlowWatch()
	second.keep(context.Background(), dir, logger)
	if got, ok := second.names.Lookup(netip.MustParseAddr("17.253.73.61"), time.Now()); !ok || got != "mask.icloud.com" {
		t.Errorf("after the restart: %q %v", got, ok)
	}
	none := newFlowWatch()
	none.keep(context.Background(), "", logger)()
	if none.names.Len() != 0 {
		t.Error("kept without a directory")
	}
}
