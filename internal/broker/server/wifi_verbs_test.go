package server

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"panel/internal/broker/proto"
	"panel/internal/hostapdconf"
)

const wifiPhy = `Wiphy phy0
	Supported interface modes:
		 * managed
		 * AP
	Band 1:
		Frequencies:
			* 2412 MHz [1] (20.0 dBm)
			* 2437 MHz [6] (20.0 dBm)
			* 2462 MHz [11] (20.0 dBm)
	Band 2:
		Frequencies:
			* 5180 MHz [36] (20.0 dBm)
			* 5200 MHz [40] (20.0 dBm)
			* 5260 MHz [52] (20.0 dBm) (no IR, radar detection)
`

type fakeIfaces struct {
	method string
	set    []string
}

func (f *fakeIfaces) Method(string) string { return f.method }
func (f *fakeIfaces) SetStatic(iface, addr, actor, note string) error {
	f.set = append(f.set, iface+" "+addr)
	f.method = "static"
	return nil
}

type wifiBench struct {
	t      *testing.T
	dir    string
	conf   string
	reg    *Registry
	mgr    *CommitManager
	ifaces *fakeIfaces
	// bridge is what the ports' roles say of the radio (1.213.0); ctl writes the file again.
	bridge string
	ctl    *WiFiControl
}

/* A machine with a Wi-Fi radio: /sys with wlan0 and its kill switch;
 * systemctl that writes down what it is asked, starts hostapd unless told
 * to refuse, and says whether it runs; iw that knows the radio and says
 * an access point is up while hostapd runs. */
func newWiFiBench(t *testing.T) *wifiBench { return newWiFiBenchLan(t, "wlan0") }

func newWiFiBenchLan(t *testing.T, lan string) *wifiBench {
	dir := t.TempDir()
	sys := filepath.Join(dir, "sys")
	os.MkdirAll(filepath.Join(sys, "class", "net", "wlan0"), 0o755)
	os.MkdirAll(filepath.Join(sys, "class", "ieee80211", "phy0"), 0o755)
	os.Symlink("../../ieee80211/phy0", filepath.Join(sys, "class", "net", "wlan0", "phy80211"))
	rf := filepath.Join(sys, "class", "rfkill", "rfkill0")
	os.MkdirAll(rf, 0o755)
	os.WriteFile(filepath.Join(rf, "type"), []byte("wlan\n"), 0o644)
	os.WriteFile(filepath.Join(rf, "soft"), []byte("1\n"), 0o644)
	os.WriteFile(filepath.Join(rf, "hard"), []byte("0\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "phy.txt"), []byte(wifiPhy), 0o644)
	os.WriteFile(filepath.Join(dir, "systemctl"), []byte(`#!/bin/sh
echo "$*" >> `+dir+`/systemctl.log
case "$1" in
is-active)
	[ "$2" = hostapd ] || [ "$2" = "--quiet" ] || { echo inactive; exit 3; }
	[ -e `+dir+`/up ] && { [ "$2" = "--quiet" ] || echo active; exit 0; }
	echo inactive; exit 3 ;;
restart)
	if [ -e `+dir+`/refuse ]; then rm -f `+dir+`/up; echo "Job for hostapd.service failed" >&2; exit 1; fi
	touch `+dir+`/up ;;
esac
exit 0
`), 0o755)
	os.WriteFile(filepath.Join(dir, "iw"), []byte(`#!/bin/sh
case "$1 $2" in
"phy phy0") cat `+dir+`/phy.txt ;;
"dev ") [ -e `+dir+`/up ] && printf 'phy#0\n\tInterface wlan0\n\t\ttype AP\n' ;;
"dev wlan0") printf 'Station AA:BB:CC:00:00:01 (on wlan0)\n\tsignal:  \t-48 dBm\n\tconnected time:\t60 seconds\n' ;;
*) exit 1 ;;
esac
`), 0o755)
	// rfkill: switches the radio's soft block off in the bench's /sys.
	os.WriteFile(filepath.Join(dir, "rfkill"), []byte(`#!/bin/sh
[ "$1 $2" = "unblock wlan" ] || exit 1
echo 0 > `+rf+`/soft
`), 0o755)
	os.MkdirAll(filepath.Join(dir, "interfaces.d"), 0o755)
	conf := filepath.Join(dir, "hostapd", "hostapd.conf")
	os.MkdirAll(filepath.Dir(conf), 0o755)
	os.WriteFile(conf, []byte("interface=wlan0\nssid=Handmade\nwpa_passphrase=hand made\n"), 0o644)
	b := &wifiBench{t: t, dir: dir, conf: conf, reg: NewRegistry(), ifaces: &fakeIfaces{}, ctl: &WiFiControl{}}
	var err error
	b.mgr, err = RegisterWiFiVerbs(b.reg, WiFiConfig{ConfPath: conf, StateDir: filepath.Join(dir, "state"),
		Logger: log.New(io.Discard, "", 0), Systemctl: filepath.Join(dir, "systemctl"), Iw: filepath.Join(dir, "iw"), Rfkill: filepath.Join(dir, "rfkill"),
		SysRoot: sys, BootConfig: filepath.Join(dir, "config.txt"), InterfacesDir: filepath.Join(dir, "interfaces.d"),
		Lan: func() (string, string) { return lan, "192.168.50.1" }, Ifaces: b.ifaces, Settle: 1,
		Bridge: func(string) string { return b.bridge }, Control: b.ctl})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (b *wifiBench) call(name string, args any) (any, error) {
	b.t.Helper()
	raw, _ := json.Marshal(args)
	v, ok := b.reg.Lookup(name)
	if !ok {
		b.t.Fatalf("%s is not registered", name)
	}
	if v.Validate != nil {
		if err := v.Validate(raw); err != nil {
			return nil, err
		}
	}
	return v.Run(context.Background(), proto.Request{Args: raw, Actor: proto.Actor{User: "robin"}})
}

func (b *wifiBench) state() WiFiState {
	b.t.Helper()
	got, err := b.call("wifi.state", map[string]any{})
	if err != nil {
		b.t.Fatal(err)
	}
	return got.(WiFiState)
}

func (b *wifiBench) log() string {
	l, _ := os.ReadFile(filepath.Join(b.dir, "systemctl.log"))
	return string(l)
}

func settings(pass string) hostapdconf.Settings {
	return hostapdconf.Settings{Iface: "wlan0", SSID: "Thuis", Passphrase: pass, Band: "5", Channel: 40, Country: "NL"}
}

/* The Wi-Fi as a normal setup has it (1.145.0, decisions 216-219): the
 * radio read; a bad setting refused with nothing touched; a good one --
 * hostapd unmasked and enabled, the radio unblocked, the home network's
 * address given to the port, the file written for the panel only, hostapd
 * restarted and found an access point -- waiting three minutes to be kept;
 * kept, the settings are the page's; a file hostapd will not start with
 * put back at once; another file's stanza for the port refused. */
func TestTheWiFiIsSetUp(t *testing.T) {
	b := newWiFiBench(t)
	st := b.state()
	if st.Iface != "wlan0" || st.Radio == nil || !st.Radio.AP || st.Settings != nil || !st.HandWritten || st.Running || !st.Lan {
		t.Fatalf("before: %+v", st)
	}
	if strings.Join(intsWords(st.Channels["2.4"]), ",") != "1,6,11" || strings.Join(intsWords(st.Channels["5"]), ",") != "36,40" {
		t.Errorf("the channels offered: %v", st.Channels)
	}
	if len(st.Problems) != 0 {
		t.Errorf("problems: %v", st.Problems)
	}

	// Refused, nothing touched.
	if _, err := b.call("wifi.conf.commit", map[string]any{"model": settings("short"), "window_sec": 180}); err == nil || !strings.Contains(err.Error(), "at least 8") {
		t.Errorf("a short password: %v", err)
	}
	radar := settings("long enough")
	radar.Channel = 52
	if _, err := b.call("wifi.conf.commit", map[string]any{"model": radar, "window_sec": 180}); err == nil || !strings.Contains(err.Error(), "channel 52") {
		t.Errorf("a radar channel: %v", err)
	}
	if strings.Contains(b.log(), "unmask") || len(b.ifaces.set) != 0 {
		t.Errorf("touched for a refused change: %q %v", b.log(), b.ifaces.set)
	}

	// A good one, waiting three minutes.
	got, err := b.call("wifi.conf.commit", map[string]any{"model": settings("correct horse"), "window_sec": 180, "note": "Wi-Fi: Thuis"})
	if err != nil {
		t.Fatal(err)
	}
	info := got.(*PendingInfo)
	if info == nil || info.Token == "" {
		t.Fatalf("not waiting: %+v", got)
	}
	if l := b.log(); !strings.Contains(l, "unmask hostapd\nenable hostapd\n") || !strings.Contains(l, "restart hostapd") {
		t.Errorf("systemctl asked: %q", l)
	}
	if soft, _ := os.ReadFile(filepath.Join(b.dir, "sys", "class", "rfkill", "rfkill0", "soft")); strings.TrimSpace(string(soft)) != "0" {
		t.Errorf("the radio left blocked: %q", soft)
	}
	if strings.Join(b.ifaces.set, "|") != "wlan0 192.168.50.1" {
		t.Errorf("the port's address: %v", b.ifaces.set)
	}
	body, _ := os.ReadFile(b.conf)
	fi, _ := os.Stat(b.conf)
	if !strings.HasPrefix(string(body), hostapdconf.Marker) || !strings.Contains(string(body), "hw_mode=a\nchannel=40\n") || fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("the file (%v):\n%s", fi.Mode(), body)
	}
	if st := b.state(); !st.Running || st.HandWritten || st.Settings != nil || len(st.Stations) != 1 || st.Stations[0].SignalDBm == nil || *st.Stations[0].SignalDBm != -48 {
		t.Errorf("waiting: %+v", st)
	}
	pend, _ := b.call("wifi.conf.pending", map[string]any{})
	if p, ok := pend.(map[string]any); !ok || p["pending"] == nil {
		t.Errorf("pending: %+v", pend)
	}
	if _, err := b.call("wifi.conf.commit", map[string]any{"model": settings("another one"), "window_sec": 180}); err == nil || !strings.Contains(err.Error(), "waiting") {
		t.Errorf("a second change while one waits: %v", err)
	}
	if n := strings.Count(b.log(), "unmask"); n != 1 || len(b.ifaces.set) != 1 {
		t.Errorf("prepared again for a change refused while one waits: %d unmasks, %v", n, b.ifaces.set)
	}
	if _, err := b.call("wifi.conf.confirm", map[string]any{"token": info.Token}); err != nil {
		t.Fatal(err)
	}
	if st := b.state(); st.Settings == nil || st.Settings.SSID != "Thuis" || st.Settings.Passphrase != "correct horse" {
		t.Errorf("kept: %+v", st.Settings)
	}

	// hostapd will not start: put back at once, and running as before.
	os.WriteFile(filepath.Join(b.dir, "refuse"), nil, 0o644)
	bad := settings("correct horse")
	bad.Channel = 36
	if _, err := b.call("wifi.conf.commit", map[string]any{"model": bad, "window_sec": 180}); err == nil {
		t.Error("a file hostapd would not start with was kept")
	}
	os.Remove(filepath.Join(b.dir, "refuse"))
	if body, _ := os.ReadFile(b.conf); !strings.Contains(string(body), "channel=40") {
		t.Errorf("not put back:\n%s", body)
	}

	// Not kept: undone.
	other := settings("correct horse")
	other.SSID = "Gasten"
	got, _ = b.call("wifi.conf.commit", map[string]any{"model": other, "window_sec": 180})
	if _, err := b.call("wifi.conf.rollback", map[string]any{"token": got.(*PendingInfo).Token}); err != nil {
		t.Fatal(err)
	}
	if body, _ := os.ReadFile(b.conf); !strings.Contains(string(body), `"Thuis"`) {
		t.Errorf("undone, not put back:\n%s", body)
	}
}

func intsWords(xs []int) []string {
	var out []string
	for _, x := range xs {
		out = append(out, strconv.Itoa(x))
	}
	return out
}

// Another file sets the port up: refused, saying which; and the problems a radio can have.
func TestTheWiFiSaysWhatStandsInItsWay(t *testing.T) {
	b := newWiFiBench(t)
	os.WriteFile(filepath.Join(b.dir, "interfaces.d", "wlan0"), []byte("allow-hotplug wlan0\niface wlan0 inet static\n  address 192.168.50.1/24\n"), 0o644)
	if _, err := b.call("wifi.conf.commit", map[string]any{"model": settings("correct horse"), "window_sec": 180}); err == nil ||
		!strings.Contains(err.Error(), "interfaces.d/wlan0 sets wlan0 up as well") {
		t.Errorf("another file's stanza: %v", err)
	}
	// Static already (the hand-made stanza in the main file): left as it is.
	os.Remove(filepath.Join(b.dir, "interfaces.d", "wlan0"))
	b.ifaces.method = "static"
	if _, err := b.call("wifi.conf.commit", map[string]any{"model": settings("correct horse"), "window_sec": 180}); err != nil || len(b.ifaces.set) != 0 {
		t.Errorf("a static stanza already: %v %v", err, b.ifaces.set)
	}

	none := newWiFiBench(t)
	os.Remove(filepath.Join(none.dir, "sys", "class", "net", "wlan0", "phy80211"))
	os.WriteFile(filepath.Join(none.dir, "config.txt"), []byte("[all]\ndtoverlay=disable-wifi\n"), 0o644)
	if st := none.state(); st.Iface != "" || len(st.Problems) != 1 || !strings.Contains(st.Problems[0], "dtoverlay=disable-wifi") {
		t.Errorf("switched off at boot: %+v", st)
	}
	os.WriteFile(filepath.Join(none.dir, "config.txt"), []byte("#dtoverlay=disable-wifi\n"), 0o644)
	if st := none.state(); len(st.Problems) != 1 || st.Problems[0] != "This machine has no Wi-Fi radio." {
		t.Errorf("no radio: %+v", st.Problems)
	}
	if _, err := none.call("wifi.conf.commit", map[string]any{"model": settings("correct horse"), "window_sec": 180}); err == nil {
		t.Error("set up with no radio")
	}

	// The home network on another port: the radio is not it, and its address is not touched.
	wired := newWiFiBench(t)
	if st := wired.state(); !st.Lan {
		t.Error("the radio as the home network not said")
	}
	other := newWiFiBenchLan(t, "eth1")
	if st := other.state(); st.Lan {
		t.Error("the radio said to be the home network when eth1 is")
	}
	if _, err := other.call("wifi.conf.commit", map[string]any{"model": settings("correct horse"), "window_sec": 180}); err != nil || len(other.ifaces.set) != 0 {
		t.Errorf("another port's home network: %v %v", err, other.ifaces.set)
	}

	hard := newWiFiBench(t)
	os.WriteFile(filepath.Join(hard.dir, "sys", "class", "rfkill", "rfkill0", "hard"), []byte("1\n"), 0o644)
	os.WriteFile(filepath.Join(hard.dir, "phy.txt"), []byte(strings.Replace(wifiPhy, "\t\t * AP\n", "", 1)), 0o644)
	st := hard.state()
	if strings.Join(st.Problems, "|") != "This radio cannot be an access point.|The radio is switched off by a switch on the machine." {
		t.Errorf("problems: %v", st.Problems)
	}
	if _, err := hard.call("wifi.conf.commit", map[string]any{"model": settings("correct horse"), "window_sec": 180}); err == nil ||
		!strings.Contains(err.Error(), "cannot be an access point") {
		t.Errorf("no AP mode: %v", err)
	}
}

/* The radio in the home network's bridge (1.213.0): the file written again
 * with bridge=, hostapd restarted with it, at once; taken out again the
 * same way; nothing done when it is already so, or when the panel has no
 * settings of its own. */
func TestTheWiFiFollowsTheBridge(t *testing.T) {
	b := newWiFiBenchLan(t, LANBridge)
	if b.state().Lan {
		t.Error("the radio taken for the home network before it is in its bridge")
	}
	if err := b.ctl.Rebridge(context.Background(), "robin", "test"); err != nil {
		t.Fatalf("no settings of the panel's: %v", err)
	}
	if strings.Contains(b.log(), "restart") {
		t.Fatal("restarted with nothing to write")
	}
	if _, err := b.call("wifi.conf.commit", map[string]any{"model": settings("long enough"), "window_sec": 180}); err != nil {
		t.Fatal(err)
	}
	b.call("wifi.conf.confirm", map[string]any{"token": b.mgr.Pending().Token})
	os.Remove(filepath.Join(b.dir, "systemctl.log"))
	b.bridge = LANBridge
	if err := b.ctl.Rebridge(context.Background(), "robin", "test"); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(b.conf)
	if !strings.Contains(string(body), "\nbridge=br-lan\n") || !strings.Contains(b.log(), "restart hostapd") || b.mgr.Pending() != nil {
		t.Fatalf("in the bridge:\n%s\n%s", body, b.log())
	}
	if !b.state().Lan {
		t.Error("a radio in the home network's bridge is not said to be the home network's")
	}
	os.Remove(filepath.Join(b.dir, "systemctl.log"))
	b.ctl.Rebridge(context.Background(), "robin", "test")
	if strings.Contains(b.log(), "restart") {
		t.Error("restarted though nothing changed")
	}
	b.bridge = ""
	b.ctl.Rebridge(context.Background(), "robin", "test")
	if body, _ := os.ReadFile(b.conf); strings.Contains(string(body), "bridge=") {
		t.Errorf("still in the bridge:\n%s", body)
	}
}
