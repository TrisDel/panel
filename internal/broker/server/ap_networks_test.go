package server

import (
	"strings"
	"testing"
	"time"

	"panel/internal/mikrotik"
)

/* Wi-Fi for guests and moved devices through the verbs (1.223.0): made
 * on the AP, kept, undone, refused while the router's network is off, and
 * a device moved only while its network is on. */

func newNetBench(t *testing.T, on map[string]int) *apBench {
	b := &apBench{t: t}
	nb := newAPBench(t)
	*b = *nb
	b.cfg.Networks = func() map[string]int { return on }
	b.cfg.BackWait = time.Millisecond
	b.restart()
	return b
}

func guestOn(b *apBench, ssid string) map[string]any {
	b.t.Helper()
	out, err := b.call("ap.guest.commit", map[string]any{"on": true, "ssid": ssid, "passphrase": "welkom-bij-ons-42"})
	if err != nil {
		b.t.Fatal(err)
	}
	return out
}

func TestGuestWiFiIsMadeAndKept(t *testing.T) {
	b := newNetBench(t, map[string]int{"isolated": 15, "guest": 80})
	b.add()
	out := guestOn(b, "HomeWiFi Guest")
	if out["ok"] != true || out["pending"] == nil {
		t.Fatalf("commit: %v", out)
	}
	for _, r := range []string{"wifi1", "wifi2"} {
		g := b.ap.Row("/interface/wifi", r+"-guest")
		if g == nil || g["configuration.ssid"] != "HomeWiFi Guest" || g["datapath.vlan-id"] != "80" {
			t.Errorf("%s: %v", r, g)
		}
	}
	if b.ap.Row("/interface/bridge", "bridgeLocal")["vlan-filtering"] != "yes" {
		t.Error("no VLANs on the bridge")
	}
	// Read back: its undo is off the AP.
	if b.ap.Row("/system/scheduler", mikrotik.UndoTask) != nil {
		t.Error("the AP's undo was left on")
	}
	// Changing the guest network while it waits is refused.
	if _, err := b.call("ap.guest.commit", map[string]any{"on": false}); err == nil {
		t.Error("a second change while one waits")
	}
	l := b.list()
	if _, err := b.call("ap.wifi.confirm", map[string]any{"token": l.Pending.Token}); err != nil {
		t.Fatal(err)
	}
	g, _ := b.call("ap.guest", nil)
	if gg := g["guest"].(map[string]any); gg["on"] != true || gg["ssid"] != "HomeWiFi Guest" {
		t.Errorf("ap.guest: %v", g)
	}
	// Its networks are listed as guest networks, and cannot be changed as an AP's own.
	full, _ := b.call("ap.list", map[string]any{"fresh": true})
	aps := full["aps"].([]any)
	var gid string
	for _, r := range aps[0].(map[string]any)["radios"].([]any) {
		if m := r.(map[string]any); m["guest"] == true {
			gid = m["id"].(string)
		}
	}
	if gid == "" {
		t.Fatal("no guest network listed")
	}
	if _, err := b.call("ap.wifi.commit", map[string]any{"ap": aps[0].(map[string]any)["id"], "radio": gid, "ssid": "Other"}); err == nil ||
		!strings.Contains(err.Error(), "guests") {
		t.Errorf("a guest network changed as an AP's own: %v", err)
	}
}

func TestGuestWiFiUndone(t *testing.T) {
	b := newNetBench(t, map[string]int{"guest": 80})
	b.add()
	guestOn(b, "HomeWiFi Guest")
	l := b.list()
	if _, err := b.call("ap.wifi.rollback", map[string]any{"token": l.Pending.Token}); err != nil {
		t.Fatal(err)
	}
	if b.ap.Row("/interface/wifi", "wifi1-guest") != nil || b.ap.Row("/interface/bridge", "bridgeLocal")["vlan-filtering"] != "no" {
		t.Errorf("not undone:\n%s", b.ap.Dump("/interface/wifi"))
	}
	g, _ := b.call("ap.guest", nil)
	if gg := g["guest"].(map[string]any); gg["on"] != false {
		t.Errorf("ap.guest: %v", g)
	}
}

func TestGuestWiFiNeedsTheRoutersGuestNetwork(t *testing.T) {
	b := newNetBench(t, map[string]int{"isolated": 15})
	b.add()
	out := guestOn(b, "HomeWiFi Guest")
	if out["ok"] != false || !strings.Contains(out["problem"].(string), "Guest network is off") {
		t.Errorf("commit: %v", out)
	}
	if b.ap.Row("/interface/wifi", "wifi1-guest") != nil {
		t.Error("made anyway")
	}
	// Bad names and passwords never reach the AP.
	for _, a := range []map[string]any{{"on": true, "ssid": "", "passphrase": "welkom-bij-ons"}, {"on": true, "ssid": "G", "passphrase": "short"}} {
		if _, err := b.call("ap.guest.commit", a); err == nil {
			t.Errorf("accepted %v", a)
		}
	}
}

func TestDevicesAreMovedWhileTheirNetworkIsOn(t *testing.T) {
	b := newNetBench(t, map[string]int{"isolated": 15})
	b.add()
	out, err := b.call("ap.moves.set", map[string]any{"moves": map[string]string{"AA:BB:CC:00:00:01": "isolated", "aa:bb:cc:00:00:02": "guest"}})
	if err != nil || out["ok"] != true || out["problem"] != "" {
		t.Fatalf("moves: %v %v", out, err)
	}
	al := b.ap.Dump("/interface/wifi/access-list")
	if !strings.Contains(al, "mac-address=AA:BB:CC:00:00:01") || !strings.Contains(al, "vlan-id=15") || strings.Contains(al, "00:00:02") {
		t.Errorf("access list:\n%s", al)
	}
	// Sorted back: taken off.
	if _, err := b.call("ap.moves.set", map[string]any{"moves": map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	if al := b.ap.Dump("/interface/wifi/access-list"); al != "" || b.ap.Row("/interface/bridge", "bridgeLocal")["vlan-filtering"] != "no" {
		t.Errorf("left:\n%s", al)
	}
	if _, err := b.call("ap.moves.set", map[string]any{"moves": map[string]string{"nope": "isolated"}}); err == nil {
		t.Error("a bad address accepted")
	}
	if _, err := b.call("ap.moves.set", map[string]any{"moves": map[string]string{"aa:bb:cc:00:00:01": "home"}}); err == nil {
		t.Error("a bad network accepted")
	}
}

/* The Wi-Fi queues follow the panel's marks while sharing the line is on
 * (1.227.0), and go back to the access point's own when it is off. */
func TestTheWiFiQueuesFollowSharingTheLine(t *testing.T) {
	b := newNetBench(t, map[string]int{})
	marking := true
	b.cfg.Marking = func() bool { return marking }
	b.restart()
	b.add()
	b.s.resync("test")
	for _, r := range []string{"wifi1", "wifi2"} {
		if v := b.ap.Row("/interface/wifi", r)["configuration.qos-classifier"]; v != mikrotik.QoSByMark {
			t.Errorf("on, %s: %q", r, v)
		}
	}
	marking = false
	b.s.resync("test")
	for _, r := range []string{"wifi1", "wifi2"} {
		if v := b.ap.Row("/interface/wifi", r)["configuration.qos-classifier"]; v != mikrotik.QoSByPriority {
			t.Errorf("off, %s: %q", r, v)
		}
	}
	b.s.mu.Lock()
	left := len(b.s.file.QoSSet)
	b.s.mu.Unlock()
	if left != 0 {
		t.Errorf("still noted as the panel's: %d", left)
	}
}
