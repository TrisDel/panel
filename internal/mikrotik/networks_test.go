package mikrotik_test

import (
	"strings"
	"testing"
	"time"

	"panel/internal/mikrotik"
	"panel/internal/mikrotik/mikrotiktest"
)

/* Wi-Fi for guests and devices moved by hardware address (1.223.0): what
 * the panel makes on the AP, that running it again changes nothing, and
 * that taking it all away leaves the AP as it was. */

func netBench(t *testing.T) (*mikrotiktest.Fake, *mikrotik.Client) {
	f := mikrotiktest.New(t)
	a, err := mikrotik.Bootstrap(ctx(t), f.Login())
	if err != nil {
		t.Fatal(err)
	}
	c := mikrotik.NewClient(a.Base, a.User, a.Pass, a.Pin)
	t.Cleanup(c.Close)
	return f, c
}

var everything = mikrotik.Networks{Tags: []int{15, 80},
	Guest: &mikrotik.Guest{SSID: "HomeWiFi Guest", Passphrase: "welkom-bij-ons-42", VLAN: 80},
	Moves: map[string]int{"aa:bb:cc:00:00:01": 15, "aa:bb:cc:00:00:09": 80}}

func TestSyncNetworksMakesWhatIsWanted(t *testing.T) {
	f, c := netBench(t)
	got, err := c.SyncNetworks(ctx(t), "wifi", everything, 3*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Armed || len(got.Changed) == 0 {
		t.Errorf("synced: %+v", got)
	}
	// The bridge filters, carrying both tags on the cable and the radios.
	if b := f.Row("/interface/bridge", "bridgeLocal"); b["vlan-filtering"] != "yes" {
		t.Errorf("bridge: %v", b)
	}
	vl := f.Dump("/interface/bridge/vlan")
	for _, want := range []string{"vlan-ids=15", "vlan-ids=80", "tagged=ether1,wifi1,wifi2", "comment=panel"} {
		if !strings.Contains(vl, want) {
			t.Errorf("bridge VLANs lack %q:\n%s", want, vl)
		}
	}
	// A guest network on each radio, on Guest's tag, its devices kept apart.
	for _, r := range []string{"wifi1", "wifi2"} {
		g := f.Row("/interface/wifi", r+"-guest")
		if g == nil || g["master-interface"] != r || g["configuration.ssid"] != "HomeWiFi Guest" ||
			g["security.passphrase"] != "welkom-bij-ons-42" || g["datapath.vlan-id"] != "80" ||
			g["datapath.client-isolation"] != "yes" || g["datapath.bridge"] != "bridgeLocal" || g["comment"] != mikrotik.CommentGuest {
			t.Errorf("%s's guest network: %v", r, g)
		}
	}
	// The moved devices, the one connected disconnected to come back.
	al := f.Dump("/interface/wifi/access-list")
	if !strings.Contains(al, "mac-address=AA:BB:CC:00:00:01") || !strings.Contains(al, "vlan-id=15") ||
		!strings.Contains(al, "mac-address=AA:BB:CC:00:00:09") || !strings.Contains(al, "vlan-id=80") {
		t.Errorf("access list:\n%s", al)
	}
	if got.Disconnected != 1 || strings.Contains(f.Dump("/interface/wifi/registration-table"), "AA:BB:CC:00:00:01") {
		t.Errorf("disconnected %d:\n%s", got.Disconnected, f.Dump("/interface/wifi/registration-table"))
	}
	// The undo waits on the AP's own clock, three minutes on, past midnight.
	task := f.Row("/system/scheduler", mikrotik.UndoTask)
	if task == nil || task["start-date"] != "2026-12-03" || task["start-time"] != "00:01:30" ||
		!strings.Contains(task["on-event"], `vlan-filtering=no`) || !strings.Contains(task["on-event"], `"bridgeLocal"`) {
		t.Errorf("undo task: %v", task)
	}
	if err := c.Disarm(ctx(t)); err != nil || f.Row("/system/scheduler", mikrotik.UndoTask) != nil {
		t.Errorf("disarm: %v", err)
	}

	// Read back: the guest networks are said as such.
	st, err := c.Read(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	guests := 0
	for _, r := range st.Radios {
		if r.Guest {
			guests++
		}
	}
	if guests != 2 {
		t.Errorf("guest networks read: %d", guests)
	}

	// Again: nothing to do.
	again, err := c.SyncNetworks(ctx(t), "wifi", everything, 3*time.Minute)
	if err != nil || len(again.Changed) != 0 || again.Armed {
		t.Errorf("again: %+v %v", again, err)
	}
}

func TestSyncNetworksChangesOnlyWhatDiffers(t *testing.T) {
	f, c := netBench(t)
	if _, err := c.SyncNetworks(ctx(t), "wifi", everything, 0); err != nil {
		t.Fatal(err)
	}
	if f.Row("/system/scheduler", mikrotik.UndoTask) != nil {
		t.Error("no undo was asked for")
	}
	next := everything
	next.Guest = &mikrotik.Guest{SSID: "Gasten", Passphrase: "welkom-bij-ons-42", VLAN: 80}
	next.Moves = map[string]int{"aa:bb:cc:00:00:01": 80}
	got, err := c.SyncNetworks(ctx(t), "wifi", next, 0)
	if err != nil {
		t.Fatal(err)
	}
	if f.Row("/interface/wifi", "wifi1-guest")["configuration.ssid"] != "Gasten" {
		t.Error("the guest name was not changed")
	}
	al := f.Dump("/interface/wifi/access-list")
	if strings.Contains(al, "AA:BB:CC:00:00:09") || !strings.Contains(al, "vlan-id=80") || strings.Contains(al, "vlan-id=15") {
		t.Errorf("access list:\n%s", al)
	}
	if strings.Contains(strings.Join(got.Changed, "; "), "VLAN 15 carried") {
		t.Errorf("changed again what was there: %v", got.Changed)
	}
}

func TestSyncNetworksTakesItAllAway(t *testing.T) {
	f, c := netBench(t)
	if _, err := c.SyncNetworks(ctx(t), "wifi", everything, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SyncNetworks(ctx(t), "wifi", mikrotik.Networks{Tags: []int{15, 80}}, 0); err != nil {
		t.Fatal(err)
	}
	if b := f.Row("/interface/bridge", "bridgeLocal"); b["vlan-filtering"] != "no" {
		t.Errorf("bridge: %v", b)
	}
	for _, tbl := range []string{"/interface/bridge/vlan", "/interface/wifi/access-list"} {
		if d := f.Dump(tbl); d != "" {
			t.Errorf("%s left:\n%s", tbl, d)
		}
	}
	if f.Row("/interface/wifi", "wifi1-guest") != nil || f.Row("/interface/wifi", "wifi2-guest") != nil {
		t.Error("guest networks left")
	}
}

func TestSyncNetworksLeavesOthersAlone(t *testing.T) {
	f, c := netBench(t)
	// The owner's own entry and VLAN: the panel's go first, and filtering stays on when it is done.
	f.AddRow("/interface/wifi/access-list", map[string]string{"mac-address": "AA:BB:CC:00:00:07", "action": "reject"})
	f.AddRow("/interface/bridge/vlan", map[string]string{"bridge": "bridgeLocal", "vlan-ids": "30", "tagged": "ether1"})
	if _, err := c.SyncNetworks(ctx(t), "wifi", everything, 0); err != nil {
		t.Fatal(err)
	}
	var order []string
	f.With(func() {
		for _, it := range f.Tables["/interface/wifi/access-list"] {
			order = append(order, it["comment"])
		}
	})
	if len(order) != 3 || order[2] != "" || order[0] != mikrotik.CommentMove {
		t.Errorf("access list order: %q", order)
	}
	if _, err := c.SyncNetworks(ctx(t), "wifi", mikrotik.Networks{Tags: []int{15, 80}}, 0); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.Dump("/interface/wifi/access-list"), "action=reject") || !strings.Contains(f.Dump("/interface/bridge/vlan"), "vlan-ids=30") {
		t.Error("the owner's entries went")
	}
	if b := f.Row("/interface/bridge", "bridgeLocal"); b["vlan-filtering"] != "yes" {
		t.Errorf("filtering was turned off under the owner's VLAN: %v", b)
	}
}

func TestSyncNetworksAfterTakeOver(t *testing.T) {
	// The operator's wAP ax: radios on bridgeLocal through capdp, not as ports.
	f, c := takeOverBench(t)
	if _, err := c.TakeOver(ctx(t), mikrotik.Plan{SSID: "HomeWiFi", Passphrase: "a long password", Width: mikrotik.MaxWidth80}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SyncNetworks(ctx(t), "wifi", everything, time.Minute); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.Dump("/interface/bridge/vlan"), "tagged=ether1,wifi1,wifi2") || f.Row("/interface/wifi", "wifi2-guest") == nil {
		t.Errorf("vlans:\n%s", f.Dump("/interface/bridge/vlan"))
	}
}

func TestSyncNetworksRefuses(t *testing.T) {
	_, c := netBench(t)
	bad := []mikrotik.Networks{
		{Tags: []int{15}, Guest: &mikrotik.Guest{SSID: "G", Passphrase: "short", VLAN: 15}},
		{Tags: []int{15}, Guest: &mikrotik.Guest{SSID: "G", Passphrase: "long enough", VLAN: 80}},
		{Tags: []int{15}, Moves: map[string]int{"not-a-mac": 15}},
		{Tags: []int{1}},
	}
	for i, n := range bad {
		if _, err := c.SyncNetworks(ctx(t), "wifi", n, 0); err == nil {
			t.Errorf("%d: accepted %+v", i, n)
		}
	}
	if _, err := c.SyncNetworks(ctx(t), "wireless", everything, 0); err == nil {
		t.Error("the old package was changed")
	}
}
