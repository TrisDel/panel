package qos

import (
	"strings"
	"testing"
	"time"
)

func model() Model {
	return Model{Enabled: true, DownKbit: 100000, UpKbit: 20000, Devices: map[string]Device{
		"aa:bb:cc:dd:ee:01": {Level: High}, "aa:bb:cc:dd:ee:02": {Level: Low}, "AA:BB:CC:DD:EE:03": {Level: High}}}
}

/* Fair per device, both ways, at 90% of the line; High and Low by the
 * device's hardware address, carried in the connection's mark (1.149.0,
 * decision 228). */
func TestSharingTheLineIsPutInPlaceBothWays(t *testing.T) {
	p, err := On(model(), "eth0", "wlan0", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"table inet panel_qos {",
		"set high {\n\t\ttype ether_addr\n\t\telements = { aa:bb:cc:dd:ee:01 }",
		"set low {\n\t\ttype ether_addr\n\t\telements = { aa:bb:cc:dd:ee:02 }",
		"type filter hook forward priority mangle; policy accept;",
		`iifname "wlan0" ct mark set ct mark & 0xffffff00 | 0x80`,
		`iifname "wlan0" ether saddr @high ct mark set ct mark & 0xffffff00 | 0xa2`,
		`iifname "wlan0" ether saddr @low ct mark set ct mark & 0xffffff00 | 0x88`,
		"ct mark & 0xff == 0xa2 ip dscp set af41", "ct mark & 0xff == 0xa2 ip6 dscp set af41",
		"ct mark & 0xff == 0x88 ip dscp set cs1",
	} {
		if !strings.Contains(p.Nft, want) {
			t.Errorf("the table lacks %q:\n%s", want, p.Nft)
		}
	}
	if strings.Contains(p.Nft, "AA:BB") {
		t.Error("a hardware address not as the panel writes them was used")
	}
	run := p.Signature()
	for _, want := range []string{
		"tc qdisc replace dev eth0 root cake bandwidth 18000kbit diffserv4 dual-srchost nat",
		"tc qdisc replace dev eth0 handle ffff: ingress",
		"tc filter add dev eth0 parent ffff: protocol all matchall action ctinfo dscp 0x3f 0x80 action mirred egress redirect dev panelifb",
		"tc qdisc replace dev panelifb root cake bandwidth 90000kbit diffserv4 dual-dsthost nat ingress",
		"ip link set panelifb up",
	} {
		if !strings.Contains(run, want) {
			t.Errorf("the plan lacks %q:\n%s", want, run)
		}
	}
	if len(p.Try) != 2 || p.Try[0][3] != IFB {
		t.Errorf("tried %v", p.Try)
	}
	// Removing names what On put in place.
	off := Off("eth0")
	got := ""
	for _, c := range off.Try {
		got += strings.Join(c, " ") + "\n"
	}
	if got != "tc qdisc del dev eth0 root\ntc qdisc del dev eth0 ingress\nip link del panelifb\n" {
		t.Errorf("off:\n%s", got)
	}
	if len(Off("bad name!").Try) != 1 {
		t.Error("a port that is not a name was used")
	}
}

func TestSharingIsRefusedWithoutWhatItNeeds(t *testing.T) {
	m := model()
	if _, err := On(m, "", "wlan0", time.Now()); err == nil {
		t.Error("no internet port, and a plan")
	}
	if _, err := On(m, "eth0", "wl an", time.Now()); err == nil {
		t.Error("a port with a space, and a plan")
	}
	m.DownKbit = 0
	if _, err := On(m, "eth0", "wlan0", time.Now()); err == nil || !strings.Contains(err.Error(), "speeds are needed") {
		t.Errorf("no speeds: %v", err)
	}
	if Shaped(100000) != 90000 {
		t.Error("not 90%")
	}
}

/* A boost is High until its time, then the level it had; ended ones are
 * taken back (1.149.0). */
func TestABoostEndsByItself(t *testing.T) {
	now := time.Date(2026, 10, 8, 20, 0, 0, 0, time.UTC)
	until := now.Add(2 * time.Hour)
	m := Model{Devices: map[string]Device{
		"aa:bb:cc:dd:ee:01": {Level: High, Until: &until, Was: Low},
		"aa:bb:cc:dd:ee:02": {Level: High, Until: &until, Was: Normal},
		"aa:bb:cc:dd:ee:03": {Level: Low},
	}}
	if m.LevelOf("aa:bb:cc:dd:ee:01", now) != High || m.LevelOf("aa:bb:cc:dd:ee:09", now) != Normal {
		t.Error("levels now")
	}
	later := until.Add(time.Second)
	if m.LevelOf("aa:bb:cc:dd:ee:01", later) != Low || m.LevelOf("aa:bb:cc:dd:ee:02", later) != Normal {
		t.Error("levels after the boost")
	}
	if m.Expire(now) {
		t.Error("expired before its time")
	}
	if !m.Expire(later) {
		t.Fatal("not expired after its time")
	}
	if d := m.Devices["aa:bb:cc:dd:ee:01"]; d.Level != Low || d.Until != nil {
		t.Errorf("back to %+v", d)
	}
	if _, ok := m.Devices["aa:bb:cc:dd:ee:02"]; ok {
		t.Error("a boost from Normal left an entry")
	}
	if m.Devices["aa:bb:cc:dd:ee:03"].Level != Low {
		t.Error("a device without a boost changed")
	}
}

// The advice after the trial (1.200.0): 85% of each shaped speed is reaching it.
func TestAdvise(t *testing.T) {
	m := Model{DownKbit: 909000, UpKbit: 47000} // shaped to 818100 and 42300
	for _, c := range []struct {
		down, up int
		want     string
	}{
		{750000, 42000, "fine"},    // the R5S, its ports spread over its cores
		{200000, 42000, "uploads"}, // before
		{200000, 30000, "off"},
		{800000, 30000, "off"},
	} {
		if got := Advise(m, c.down, c.up); got != c.want {
			t.Errorf("%d/%d: %s, want %s", c.down, c.up, got, c.want)
		}
	}
}

// Uploads only: CAKE going out, nothing coming in, and no-split-gso both ways (1.200.0).
func TestUploadsOnly(t *testing.T) {
	m := Model{Enabled: true, DownKbit: 909000, UpKbit: 47000, UploadsOnly: true}
	p, err := On(m, "wan0", "lan1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	sig := p.Signature()
	if !p.UploadsOnly || len(p.Run) != 1 || strings.Contains(sig, IFB) || strings.Contains(sig, "ingress") ||
		!strings.Contains(sig, "tc qdisc replace dev wan0 root cake bandwidth 42300kbit diffserv4 dual-srchost nat no-split-gso") {
		t.Errorf("%s", sig)
	}
	m.UploadsOnly = false
	p, _ = On(m, "wan0", "lan1", time.Now())
	if !strings.Contains(p.Signature(), "dual-dsthost nat ingress no-split-gso") {
		t.Errorf("both ways: %s", p.Signature())
	}
}

/* What comes in from the internet is washed, then High's and Low's marks
 * put back (1.227.0): in that order, uploads-only too, so the access
 * points' Wi-Fi queues follow the panel's priority only. */
func TestTheInternetsMarksAreWashedComingIn(t *testing.T) {
	m := Model{Enabled: true, DownKbit: 909000, UpKbit: 47000, UploadsOnly: true,
		Devices: map[string]Device{"aa:bb:cc:00:00:01": {Level: High}}}
	p, err := On(m, "wan0", "lan1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	wash := strings.Index(p.Nft, `iifname "wan0" ip dscp != cs0 ip dscp set cs0`)
	wash6 := strings.Index(p.Nft, `iifname "wan0" ip6 dscp != cs0 ip6 dscp set cs0`)
	high := strings.Index(p.Nft, "ip dscp set af41")
	if wash < 0 || wash6 < 0 || high < 0 || high < wash || high < wash6 {
		t.Errorf("washed %d %d, High's mark at %d:\n%s", wash, wash6, high, p.Nft)
	}
}
