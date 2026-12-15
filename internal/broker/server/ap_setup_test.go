package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"panel/internal/dnsmasqconf"
	"panel/internal/mikrotik"
	"panel/internal/mikrotik/mikrotiktest"
)

/* A new access point, found and set up (1.218.0): MikroTiks in the
 * leases offered once, "Not now" until gone and back; set up with the
 * sticker password, the Wi-Fi copied, its address kept; an AP stuck in
 * CAP mode given its Wi-Fi back; a network's width changed. */

func (b *apBench) seen(seen ...apSeen) map[string]any {
	b.t.Helper()
	if seen == nil {
		seen = []apSeen{}
	}
	out, err := b.call("ap.list", map[string]any{"seen": seen})
	if err != nil {
		b.t.Fatal(err)
	}
	return out
}

func foundMACs(out map[string]any) []string {
	var macs []string
	list, _ := out["found"].([]any)
	for _, f := range list {
		macs = append(macs, f.(map[string]any)["mac"].(string))
	}
	return macs
}

func TestANewMikroTikIsFoundOnceAndNotNowUntilItIsBack(t *testing.T) {
	b := newAPBench(t)
	b.add()
	newOne := apSeen{MAC: "38:32:7A:00:CF:41", Address: "192.168.10.102", Hostname: "MikroTik"}
	known := apSeen{MAC: "48:a9:8a:00:00:09", Address: "127.0.0.1", Hostname: "Hallway AP"}
	out := b.seen(newOne, known)
	if got := foundMACs(out); len(got) != 1 || got[0] != "38:32:7a:00:cf:41" {
		t.Fatalf("found: %v", out["found"])
	}
	// The listing without "seen" (Home's card) says nothing of it.
	if out, _ := b.call("ap.list", map[string]any{}); out["found"] != nil {
		t.Errorf("found without seen: %v", out["found"])
	}
	if _, err := b.call("ap.dismiss", map[string]any{"mac": "38:32:7a:00:cf:41"}); err != nil {
		t.Fatal(err)
	}
	if got := foundMACs(b.seen(newOne)); len(got) != 0 {
		t.Errorf("after Not now: %v", got)
	}
	if _, err := b.call("ap.dismiss", map[string]any{"mac": "not a mac"}); err == nil {
		t.Error("a bad address taken")
	}
	// Gone from the leases, then back: offered again.
	b.seen()
	if got := foundMACs(b.seen(newOne)); len(got) != 1 {
		t.Errorf("back: %v", got)
	}
}

func TestANewAPIsSetUpWithTheSameWiFiAndItsAddressKept(t *testing.T) {
	b := newAPBench(t)
	b.ap.ResetToCAP()
	var reserved []string
	b.cfg.MainWiFi = func() (string, string, string, bool) { return "HomeWiFi", "a long password", "NL", true }
	b.cfg.Reserve = func(mac, addr string) error { reserved = append(reserved, mac+" "+addr); return nil }
	b.restart()
	if offer := b.seen()["offer"].(map[string]any); offer["ssid"] != "HomeWiFi" || offer["from"] != "panel" ||
		offer["country"] != "Netherlands" || offer["passphrase"] != nil {
		t.Errorf("offer: %v", offer)
	}
	out, err := b.call("ap.add", map[string]any{"address": "127.0.0.1:" + strconv.Itoa(b.ap.TLSPort()),
		"user": mikrotiktest.AdminUser, "password": mikrotiktest.AdminPass, "mac": "38:32:7a:00:cf:41",
		"setup": map[string]any{"name": "Living room", "same": true}})
	if err != nil {
		t.Fatal(err)
	}
	steps, _ := out["steps"].([]any)
	var titles []string
	for _, x := range steps {
		st := x.(map[string]any)
		titles = append(titles, st["title"].(string))
		if st["ok"] != true {
			t.Errorf("step %v", st)
		}
	}
	if strings.Join(titles, "|") != "Logged in with the sticker password|Took the Wi-Fi back from waiting mode|"+
		"Wi-Fi name and password|Country: Netherlands|Its name: Living room|Kept its address" {
		t.Errorf("steps: %q", titles)
	}
	if out["name"] != "Living room" || len(reserved) != 1 || reserved[0] != "38:32:7a:00:cf:41 127.0.0.1" {
		t.Errorf("name %v, reserved %v", out["name"], reserved)
	}
	w2 := b.ap.Row("/interface/wifi", "wifi2")
	if w2["configuration.ssid"] != "HomeWiFi" || w2["security.passphrase"] != "a long password" || w2["channel.width"] != mikrotik.MaxWidth80 {
		t.Errorf("wifi2: %v", w2)
	}
	l := b.list()
	if len(l.APs) != 1 || l.APs[0].Name != "Living room" {
		t.Fatalf("listed: %+v", l)
	}
	// Its name is kept with it, for when it does not answer.
	raw, _ := os.ReadFile(filepath.Join(b.cfg.StateDir, "aps.json"))
	if !strings.Contains(string(raw), `"identity": "Living room"`) {
		t.Errorf("the file:\n%s", raw)
	}
}

func TestANewAPCopiesAnotherAPOrTakesItsOwnWiFi(t *testing.T) {
	b := newAPBench(t)
	b.add() // Hallway AP: "Home", "correct horse"
	if offer := b.seen()["offer"].(map[string]any); offer["ssid"] != "Home" || offer["from"] != "Hallway AP" {
		t.Errorf("offer: %v", offer)
	}
	second := mikrotiktest.New(t)
	second.ResetToCAP()
	second.EnableHTTPS()
	addr := "127.0.0.1:" + strconv.Itoa(second.TLSPort())
	if _, err := b.call("ap.add", map[string]any{"address": addr, "user": mikrotiktest.AdminUser, "password": mikrotiktest.AdminPass,
		"setup": map[string]any{"name": "Attic", "same": true}}); err != nil {
		t.Fatal(err)
	}
	if w := second.Row("/interface/wifi", "wifi1"); w["configuration.ssid"] != "Home" || w["security.passphrase"] != "correct horse" {
		t.Errorf("copied: %v", w)
	}
	// Its own name and password; a bad one refused before anything is done.
	if _, err := b.call("ap.add", map[string]any{"address": addr, "user": mikrotiktest.AdminUser, "password": mikrotiktest.AdminPass,
		"setup": map[string]any{"name": "Attic", "ssid": "Guests", "passphrase": "short"}}); err == nil {
		t.Error("a short password taken")
	}
	if _, err := b.call("ap.add", map[string]any{"address": addr, "user": mikrotiktest.AdminUser, "password": mikrotiktest.AdminPass,
		"setup": map[string]any{"name": "Attic", "ssid": "Guests", "passphrase": "guests welcome"}}); err != nil {
		t.Fatal(err)
	}
	if w := second.Row("/interface/wifi", "wifi2"); w["configuration.ssid"] != "Guests" {
		t.Errorf("its own: %v", w)
	}
}

func TestTheSameWiFiWithNothingToCopyIsRefused(t *testing.T) {
	b := newAPBench(t)
	b.ap.ResetToCAP()
	if out := b.seen(); out["offer"] != nil {
		t.Errorf("offer: %v", out["offer"])
	}
	_, err := b.call("ap.add", map[string]any{"address": "127.0.0.1:" + strconv.Itoa(b.ap.TLSPort()),
		"user": mikrotiktest.AdminUser, "password": mikrotiktest.AdminPass, "setup": map[string]any{"same": true}})
	if err == nil || !strings.Contains(err.Error(), "nothing here to copy") && !strings.Contains(err.Error(), "no Wi-Fi here to copy") {
		t.Errorf("err %v", err)
	}
}

func TestAnAPWaitingForAControllerGetsItsWiFiBack(t *testing.T) {
	b := newAPBench(t)
	id := b.add()
	b.ap.With(func() { b.ap.Cap["enabled"] = "true"; b.ap.Cap["slaves-datapath"] = "capdp" })
	b.ap.Set("/interface/wifi", "wifi1", "configuration.manager", "capsman")
	out, _ := b.call("ap.list", map[string]any{"fresh": true})
	j, _ := json.Marshal(out)
	if !strings.Contains(string(j), `"state":"no connection to CAPsMAN"`) {
		t.Errorf("not said: %s", j)
	}
	got, err := b.call("ap.takeover", map[string]any{"id": id})
	if err != nil || got["ok"] != true {
		t.Fatalf("%v %v", got, err)
	}
	if w := b.ap.Row("/interface/wifi", "wifi1"); w["configuration.manager"] != "local" || w["configuration.ssid"] != "Home" {
		t.Errorf("wifi1: %v", w)
	}
}

func TestAWidthIsChangedAndUndone(t *testing.T) {
	b := newAPBench(t)
	id := b.add()
	l := b.list()
	radio := l.APs[0].Radios[1].ID
	out, err := b.call("ap.wifi.commit", map[string]any{"ap": id, "radio": radio, "width": "20/40/80mhz"})
	if err != nil || out["ok"] != true {
		t.Fatalf("%v %v", out, err)
	}
	if w := b.ap.Row("/interface/wifi", "wifi2"); w["channel.width"] != "20/40/80mhz" {
		t.Errorf("wifi2: %v", w)
	}
	tok := out["pending"].(map[string]any)["token"]
	if _, err := b.call("ap.wifi.rollback", map[string]any{"token": tok}); err != nil {
		t.Fatal(err)
	}
	if w := b.ap.Row("/interface/wifi", "wifi2"); w["channel.width"] != "" {
		t.Errorf("not undone: %v", w)
	}
	if _, err := b.call("ap.wifi.commit", map[string]any{"ap": id, "radio": radio, "width": "320mhz"}); err == nil {
		t.Error("320 MHz taken")
	}
}

func TestADHCPReservationIsKeptForANewAP(t *testing.T) {
	stubStartup(t, nil)
	dir := t.TempDir()
	ctl := &DHCPControl{}
	if err := RegisterDHCPVerbs(NewRegistry(), DHCPConfig{BlocklistDir: filepath.Join(dir, "blocklists"),
		ConfPath: filepath.Join(dir, "dnsmasq.conf"), StateDir: filepath.Join(dir, "state"),
		LanIface: "eth1", LanAddr: "192.168.50.1", ServiceCmd: []string{"true"},
		BlocklistFile: filepath.Join(dir, ".panel-blocked.servers"), Control: ctl}); err != nil {
		t.Fatal(err)
	}
	stored := func() dnsmasqconf.Config {
		var m dnsmasqconf.Config
		b, _ := os.ReadFile(ctl.mgr.ModelPath())
		json.Unmarshal(b, &m)
		return m
	}
	if err := ctl.Reserve("38:32:7A:00:CF:41", "192.168.50.102"); err != nil {
		t.Fatal(err)
	}
	ctl.Reserve("38:32:7a:00:cf:41", "192.168.50.102")
	if m := stored(); len(m.StaticLeases) != 1 || m.StaticLeases[0].MAC != "38:32:7a:00:cf:41" || m.StaticLeases[0].Address != "192.168.50.102" {
		t.Fatalf("leases: %+v", m.StaticLeases)
	}
	conf, _ := os.ReadFile(filepath.Join(dir, "dnsmasq.conf"))
	if !strings.Contains(string(conf), "dhcp-host=38:32:7a:00:cf:41,192.168.50.102") {
		t.Errorf("dnsmasq was not told:\n%s", conf)
	}
	if err := ctl.Reserve("aa:bb:cc:dd:ee:ff", "192.168.50.102"); err == nil {
		t.Error("one address kept for two")
	}
	var nobody *DHCPControl
	if err := nobody.Reserve("aa:bb:cc:dd:ee:ff", "192.168.50.9"); err == nil {
		t.Error("no DHCP here, and kept")
	}

	// A device forgotten gives its address back (1.224.0); the others keep theirs.
	ctl.Reserve("aa:bb:cc:dd:ee:01", "192.168.50.103")
	if freed, err := ctl.Unreserve("38:32:7A:00:CF:41"); err != nil || !freed {
		t.Fatalf("unreserve: %v %v", freed, err)
	}
	if m := stored(); len(m.StaticLeases) != 1 || m.StaticLeases[0].MAC != "aa:bb:cc:dd:ee:01" {
		t.Errorf("leases after: %+v", m.StaticLeases)
	}
	if freed, err := ctl.Unreserve("38:32:7a:00:cf:41"); err != nil || freed {
		t.Errorf("none kept, and freed: %v %v", freed, err)
	}
	if freed, err := nobody.Unreserve("38:32:7a:00:cf:41"); err != nil || freed {
		t.Errorf("no DHCP here: %v %v", freed, err)
	}
}
