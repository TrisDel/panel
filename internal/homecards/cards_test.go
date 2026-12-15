package homecards

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"panel/internal/cards"
	"panel/internal/sysinfo"
)

func TestTheStatusCard(t *testing.T) {
	r := sysinfo.Report{Host: sysinfo.Host{NCPU: 4, UptimeSec: 3 * 3600},
		CPU: &sysinfo.CPU{Busy: 12.5}, Memory: &sysinfo.Memory{UsedPct: 40},
		Disks: []sysinfo.Disk{{MountPoint: "/", UsedPct: 50}, {MountPoint: "/var/db", UsedPct: 91}}}
	c := Status(r)
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if *c.Number.Value != 12.5 || c.Number.Caption != "processor load · 4 cores" ||
		c.Number.Figures[1].Label != "Busiest · /var/db" || c.Number.Figures[1].Value != "91.0%" {
		t.Errorf("%+v", c.Number)
	}
	if c.Level != cards.LevelBad || c.Msg != "a disk is nearly full" {
		t.Errorf("a nearly full disk is not reported: %s %q", c.Level, c.Msg)
	}
	if c.Facts["uptime_sec"] != 3*3600 || c.Pill.Text != "3h 0m uptime" {
		t.Errorf("uptime: %v %+v", c.Facts, c.Pill)
	}
	if c := Status(sysinfo.Report{}); c.Number.Value != nil || c.Level != cards.LevelGood || len(c.Facts) != 0 {
		t.Errorf("nothing read: %+v", c)
	}
	// What Home's tiles read on a machine that is not a router (1.167.0).
	r.Memory.TotalBytes = 4 << 30
	r.Disks[0].AvailBytes, r.Disks[0].TotalBytes = 10, 30
	f := Status(r).Facts
	if f["cpu_pct"] != 12.5 || f["mem_pct"] != 40 || f["mem_bytes"] != 4<<30 || f["root_free"] != 10 || f["root_bytes"] != 30 {
		t.Errorf("facts: %v", f)
	}
}

func TestTheDNSCard(t *testing.T) {
	if c := DNS(0, 0, 0, ""); c.Number.Value != nil || c.Number.Caption != "nothing asked yet" {
		t.Errorf("a resolver nobody asked shows a rate: %+v", c.Number)
	}
	c := DNS(1200, 63.2, 150, "")
	if *c.Number.Value != 63.2 || c.Number.Figures[0].Value != "1,200" || !c.Pill.Good {
		t.Errorf("%+v", c.Number)
	}
	if c := DNS(5, 1, 1, "dnsmasq is not running"); c.Level != cards.LevelGood || c.Pill.Text != "not reporting" {
		t.Errorf("figures that cannot be read are not a failing resolver: %+v", c)
	}
}

func TestTheVPNCard(t *testing.T) {
	now := time.Now()
	model := map[string]any{"listen_port": float64(51820), "peers": []any{
		map[string]any{"public_key": "a"}, map[string]any{"public_key": "b"}, map[string]any{"public_key": "c"}}}
	state := map[string]any{"up": true, "interface": map[string]any{"peers": []any{
		map[string]any{"public_key": "a", "last_handshake": now.Add(-time.Minute).Format(time.RFC3339)},
		map[string]any{"public_key": "b", "last_handshake": now.Add(-10 * time.Minute).Format(time.RFC3339)},
	}}}
	c := VPN(model, state, "", now)
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if *c.Number.Value != 1 || c.Number.Unit != " of 3" || c.Number.Figures[0].Value != "inbound" || c.Level != cards.LevelGood {
		t.Errorf("%+v", c.Number)
	}
	state["up"] = false
	if c := VPN(model, state, "", now); c.Level != cards.LevelBad {
		t.Error("a tunnel set up and not running is not reported")
	}
	if c := VPN(nil, nil, "", now); c.Number.Caption != "no tunnel set up" || c.Level != cards.LevelGood {
		t.Errorf("no tunnel: %+v", c)
	}
}

func TestTheConnectionsCard(t *testing.T) {
	c := Connections(5, 8192, "", []float64{3, 5})
	if *c.Number.Bar != 1 || c.Note != "under 1%" || len(c.Number.Spark) != 2 {
		t.Errorf("an idle table: %+v %q", c.Number, c.Note)
	}
	c = Connections(7500, 8192, "", nil)
	if !c.Number.Hot || c.Level != cards.LevelBad || c.Note != "91.6%" {
		t.Errorf("a nearly full table: %+v", c)
	}
	if c := Connections(0, 0, "the kernel is not tracking connections", nil); c.Level != cards.LevelGood || c.Number.Value != nil {
		t.Errorf("untracked: %+v", c)
	}
}

func TestTheInternetCard(t *testing.T) {
	if c := Internet(true, "10.0.2.2:53", ""); c.Level != cards.LevelGood {
		t.Error(c)
	}
	c := Internet(false, "10.0.2.2:53", "i/o timeout")
	if c.Level != cards.LevelBad || c.Msg != "cannot reach 10.0.2.2:53" || c.Status.Detail != "i/o timeout" {
		t.Errorf("%+v", c)
	}
	if c := Internet(false, "", "no default route"); c.Msg != "no route out" {
		t.Errorf("%+v", c)
	}
}

func TestTrafficRates(t *testing.T) {
	var r Rates
	if got := r.Sample(100, map[string][2]float64{"eth0": {1000, 0}}); len(got) != 0 {
		t.Errorf("a rate from one reading: %v", got)
	}
	got := r.Sample(100.5, map[string][2]float64{"eth0": {2000, 500}, "eth1": {5, 5}})
	if got["eth0"][0] != 2000 || got["eth0"][1] != 1000 || got["eth1"] != nil {
		t.Errorf("%v", got)
	}
	if got := r.Sample(101, map[string][2]float64{"eth0": {10, 10}}); got["eth0"] != nil {
		t.Errorf("a reset counter gave a rate: %v", got)
	}
	if got := r.Sample(110, map[string][2]float64{"eth0": {20, 20}}); got["eth0"] != nil {
		t.Errorf("a gap gave a rate: %v", got)
	}
	c := Traffic(110, nil, "eth0", []string{"eth0", "eth1"})
	if err := c.Validate(); err != nil || c.Chart.Values == nil {
		t.Errorf("%v %+v", err, c.Chart)
	}
	var s Spark
	s.Keep = 3
	for i := 0; i < 5; i++ {
		s.Add(float64(i))
	}
	if got := s.Add(5); len(got) != 3 || got[0] != 3 {
		t.Errorf("spark: %v", got)
	}
}

func TestWants(t *testing.T) {
	r := httptest.NewRequest("GET", "/cards?ids=dns,vpn", nil)
	if !Wants(r, "vpn") || Wants(r, "status") {
		t.Error("ids")
	}
	if !Wants(httptest.NewRequest("GET", "/cards", nil), "status") {
		t.Error("no ids means all")
	}
}

func TestTheVPNsLinesSayWhoCameAndWent(t *testing.T) {
	now := time.Now()
	model := map[string]any{"peers": []any{
		map[string]any{"public_key": "AAAAAAAAAAAA", "name": "phone"},
		map[string]any{"public_key": "BBBBBBBBBBBB", "name": ""},
		map[string]any{"public_key": "CCCCCCCCCCCC", "name": "laptop"},
	}}
	state := map[string]any{"up": true, "interface": map[string]any{"peers": []any{
		map[string]any{"public_key": "AAAAAAAAAAAA", "last_handshake": now.Add(-time.Minute).Format(time.RFC3339)},
		map[string]any{"public_key": "BBBBBBBBBBBB", "last_handshake": now.Add(-time.Minute).Format(time.RFC3339)},
		map[string]any{"public_key": "CCCCCCCCCCCC", "last_handshake": now.Add(-time.Hour).Format(time.RFC3339)},
	}}}
	up, peers := VPNPeers(model, state, now)
	active := VPNOn(nil, up, peers)
	if !up || len(active) != 2 || active["AAAAAAAAAAAA"] != "phone" || active["BBBBBBBBBBBB"] != "the device with key BBBBBBBB…" {
		t.Fatalf("%v %v", up, active)
	}
	// Four minutes silent: not yet gone for a device that was on, and not
	// arrived for one that was not.
	quiet := map[string]VPNPeer{"AAAAAAAAAAAA": {Name: "phone", Age: 4 * time.Minute}, "CCCCCCCCCCCC": {Name: "laptop", Age: 4 * time.Minute}}
	if on := VPNOn(map[string]string{"AAAAAAAAAAAA": "phone"}, true, quiet); len(on) != 1 || on["AAAAAAAAAAAA"] != "phone" {
		t.Errorf("drifting past three minutes: %v", on)
	}
	quiet["AAAAAAAAAAAA"] = VPNPeer{Name: "phone", Age: 6 * time.Minute}
	if on := VPNOn(map[string]string{"AAAAAAAAAAAA": "phone"}, true, quiet); len(on) != 0 {
		t.Errorf("silent six minutes: %v", on)
	}
	if on := VPNOn(active, false, peers); len(on) != 0 {
		t.Errorf("the tunnel down: %v", on)
	}
	got := VPNChanges(true, map[string]string{"CCCCCCCCCCCC": "laptop", "AAAAAAAAAAAA": "phone"}, false, active)
	var texts []string
	for _, m := range got {
		texts = append(texts, m.Level+": "+m.Text)
	}
	want := "bad: The VPN tunnel went down|good: the device with key BBBBBBBB… connected over the VPN|good: laptop is no longer on the VPN"
	if strings.Join(texts, "|") != want {
		t.Errorf("%s", strings.Join(texts, "|"))
	}
	if len(VPNChanges(true, active, true, active)) != 0 {
		t.Error("nothing changed, and something was said")
	}
}
