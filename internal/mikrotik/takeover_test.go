package mikrotik_test

import (
	"strings"
	"testing"

	"panel/internal/mikrotik"
	"panel/internal/mikrotik/mikrotiktest"
)

/* Taking over an AP reset to CAP mode (1.218.0): what the operator typed
 * by hand on 2 December 2026 -- CAP mode off, the radios back on the AP
 * on capdp's bridge, the name, password, country, 80 MHz at most on 5 GHz,
 * its name -- and the page told why its radios did not run before. */

func takeOverBench(t *testing.T) (*mikrotiktest.Fake, *mikrotik.Client) {
	f := mikrotiktest.New(t)
	f.ResetToCAP()
	a, err := mikrotik.Bootstrap(ctx(t), f.Login())
	if err != nil {
		t.Fatal(err)
	}
	c := mikrotik.NewClient(a.Base, a.User, a.Pass, a.Pin)
	t.Cleanup(c.Close)
	return f, c
}

func TestCAPModeIsReadAsWaitingForAController(t *testing.T) {
	_, c := takeOverBench(t)
	st, err := c.Read(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	if st.Identity != "MikroTik" || len(st.Radios) != 2 {
		t.Fatalf("state: %+v", st)
	}
	for _, r := range st.Radios {
		if r.Running || r.State != "no connection to CAPsMAN" {
			t.Errorf("%s: running %v, state %q", r.Name, r.Running, r.State)
		}
	}
	// Not running and nothing set: the band is its radio's.
	if st.Radios[0].Band != "2.4" || st.Radios[1].Band != "5" {
		t.Errorf("bands: %q %q", st.Radios[0].Band, st.Radios[1].Band)
	}
}

func TestTakeOverDoesWhatTheOperatorTyped(t *testing.T) {
	f, c := takeOverBench(t)
	steps, err := c.TakeOver(ctx(t), mikrotik.Plan{Identity: "Living room", SSID: "HomeWiFi", Passphrase: "a long password",
		Country: mikrotik.CountryName("nl"), Width: mikrotik.MaxWidth80})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range steps {
		if !s.OK {
			t.Errorf("step %q: %s", s.Title, s.Problem)
		}
	}
	if len(steps) != 4 {
		t.Errorf("steps: %+v", steps)
	}
	var capOn string
	f.With(func() { capOn = f.Cap["enabled"] })
	if capOn != "false" {
		t.Errorf("CAP mode is still %s", capOn)
	}
	w1, w2 := f.Row("/interface/wifi", "wifi1"), f.Row("/interface/wifi", "wifi2")
	for _, w := range []map[string]string{w1, w2} {
		if w["configuration.manager"] != "local" || w["datapath"] != "capdp" || w["configuration.ssid"] != "HomeWiFi" ||
			w["security.passphrase"] != "a long password" || w["security.authentication-types"] != "wpa2-psk,wpa3-psk" ||
			w["configuration.country"] != "Netherlands" || w["disabled"] != "false" {
			t.Errorf("%s: %v", w["name"], w)
		}
	}
	if w1["channel.width"] != "" || w2["channel.width"] != "20/40/80mhz" {
		t.Errorf("widths: 2.4 %q, 5 %q", w1["channel.width"], w2["channel.width"])
	}
	var id string
	f.With(func() { id = f.Identity })
	if id != "Living room" {
		t.Errorf("identity %q", id)
	}
	// On the bridge by capdp: no port added by hand.
	if ports := f.Dump("/interface/bridge/port"); strings.Contains(ports, "wifi") {
		t.Errorf("ports: %s", ports)
	}
	st, err := c.Read(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range st.Radios {
		if !r.Running || r.State != "" || r.SSID != "HomeWiFi" || r.Country != "Netherlands" {
			t.Errorf("%s after: %+v", r.Name, r)
		}
	}
	if st.Radios[1].Width != "20/40/80mhz" || st.Radios[1].WidthInUse != 80 {
		t.Errorf("5 GHz width: %q, %d", st.Radios[1].Width, st.Radios[1].WidthInUse)
	}
	// Again: nothing breaks, nothing more is made.
	if _, err := c.TakeOver(ctx(t), mikrotik.Plan{SSID: "HomeWiFi", Passphrase: "a long password"}); err != nil {
		t.Fatal(err)
	}
}

// With no datapath to use, each radio becomes a port of the AP's one bridge.
func TestTakeOverWithoutADatapathAddsBridgePorts(t *testing.T) {
	f, c := takeOverBench(t)
	f.With(func() { f.Cap["slaves-datapath"] = "" })
	steps, err := c.TakeOver(ctx(t), mikrotik.Plan{})
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 2 || !steps[0].OK || !steps[1].OK || steps[1].Title != "Wi-Fi switched on" {
		t.Errorf("steps: %+v", steps)
	}
	ports := f.Dump("/interface/bridge/port")
	if !strings.Contains(ports, "interface=wifi1") || !strings.Contains(ports, "interface=wifi2") {
		t.Errorf("ports: %s", ports)
	}
	if w := f.Row("/interface/wifi", "wifi1"); w["configuration.ssid"] != "" || w["datapath"] != "" {
		t.Errorf("nothing asked for was set: %v", w)
	}
}

// A country the AP does not know costs only that step.
func TestTakeOverTellsACountryRefused(t *testing.T) {
	_, c := takeOverBench(t)
	steps, err := c.TakeOver(ctx(t), mikrotik.Plan{SSID: "Home", Passphrase: "12345678", Country: "Narnia", Identity: "Attic"})
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	for _, s := range steps {
		if !s.OK {
			bad = append(bad, s.Title)
		}
	}
	if len(bad) != 1 || bad[0] != "Country: Narnia" || !steps[len(steps)-1].OK {
		t.Errorf("steps: %+v", steps)
	}
}

func TestTakeOverRefusesTheOldPackage(t *testing.T) {
	f, c := takeOverBench(t)
	f.Rename("/interface/wifi", "/interface/wireless")
	if _, err := c.TakeOver(ctx(t), mikrotik.Plan{}); err != mikrotik.ErrOldWireless {
		t.Errorf("err %v", err)
	}
}

func TestWidthIsCheckedAndARadarWaitIsSaid(t *testing.T) {
	if err := (mikrotik.Setting{Key: mikrotik.KeyWidth, Value: "20/40/80mhz"}).Check(); err != nil {
		t.Error(err)
	}
	if err := (mikrotik.Setting{Key: mikrotik.KeyWidth, Value: "320mhz"}).Check(); err == nil {
		t.Error("320 MHz taken")
	}
	f := mikrotiktest.New(t)
	f.Set("/interface/wifi", "wifi2", "fake-dfs", "true")
	a, err := mikrotik.Bootstrap(ctx(t), f.Login())
	if err != nil {
		t.Fatal(err)
	}
	c := mikrotik.NewClient(a.Base, a.User, a.Pass, a.Pin)
	defer c.Close()
	st, err := c.Read(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	if r := st.Radios[1]; r.Running || r.State != "DFS channel availability check (10 min)" || r.InUse != 0 {
		t.Errorf("wifi2: %+v", r)
	}
	if r := st.Radios[0]; r.State != "" || r.WidthInUse != 40 {
		t.Errorf("wifi1: %+v", r)
	}
	if mikrotik.CountryName("NL") != "Netherlands" || mikrotik.CountryName("XX") != "" {
		t.Error("country names")
	}
}
