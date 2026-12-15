package mikrotik_test

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"panel/internal/mikrotik"
	"panel/internal/mikrotik/mikrotiktest"
)

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return c
}

/* An AP out of the box: plain HTTP only. The panel switches HTTPS on with
 * a certificate of its own, makes its group and user, pins the
 * certificate, and from then on is itself, over HTTPS. */
func TestSetUpOnAnAPWithOnlyHTTP(t *testing.T) {
	f := mikrotiktest.New(t)
	a, err := mikrotik.Bootstrap(ctx(t), f.Login())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(a.Base, "https://127.0.0.1:") || a.User != "panel" || len(a.Pass) != 32 || a.Pin != f.Served() || a.Pin == "" {
		t.Fatalf("account: %+v (served %s)", a, f.Served())
	}
	if a.Identity != "Hallway AP" || a.Board != "cAP ax" || !strings.HasPrefix(a.Version, "7.16.2") {
		t.Errorf("what it read: %+v", a)
	}
	g := f.Row("/user/group", "panel")
	if g == nil || g["policy"] != mikrotik.Policies {
		t.Errorf("the group: %v", g)
	}
	u := f.Row("/user", "panel")
	if u == nil || u["group"] != "panel" || u["password"] != a.Pass || u["address"] != "127.0.0.1/32" || a.From != "127.0.0.1" {
		t.Errorf("the user: %v (from %s)", u, a.From)
	}
	if s := f.Row("/ip/service", "www-ssl"); s["disabled"] != "false" || !strings.HasPrefix(s["certificate"], mikrotik.CertName+"-") {
		t.Errorf("https: %v", s)
	}
	/* Signed by a CA of the panel's own (1.210.3): signing itself, the
	 * operator's AP said "failure: CA not found" -- as the fake now does. */
	if cas := f.Like("/certificate", mikrotik.CAName+"-"); len(cas) != 1 || !strings.Contains(cas[0]["key-usage"], "key-cert-sign") || cas[0]["fingerprint"] == "" {
		t.Errorf("the CA: %v", cas)
	}
	// The admin's calls: over HTTP until HTTPS was on; the panel's own, over HTTPS.
	if got := f.CallsFor("panel"); len(got) != 1 || got[0] != "GET /system/identity" {
		t.Errorf("the panel's own calls: %v", got)
	}
	// And it reads the AP as itself, with the certificate pinned.
	c := mikrotik.NewClient(a.Base, a.User, a.Pass, a.Pin)
	defer c.Close()
	st, err := c.Read(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	if st.Package != "wifi" || len(st.Radios) != 2 || len(st.Stations) != 2 {
		t.Fatalf("state: %+v", st)
	}
	r1, r2 := st.Radios[0], st.Radios[1]
	if r1.SSID != "Home" || r1.Passphrase != "correct horse" || r1.Band != "2.4" || r1.InUse != 2437 || r1.Profiled || !r1.Running || r1.Mode != "ap" {
		t.Errorf("the 2.4 GHz radio: %+v", r1)
	}
	if r2.SSID != "Home-5" || r2.Passphrase != "profile-pass" || r2.Band != "5" || r2.InUse != 5180 || !r2.Profiled {
		t.Errorf("the 5 GHz radio, its settings from profiles: %+v", r2)
	}
	if s := st.Stations[0]; s.Signal != -58 || s.Uptime != 3723 || s.Radio != "wifi1" || s.MAC != "AA:BB:CC:00:00:01" {
		t.Errorf("a device: %+v", s)
	}
	if st.Uptime != 3*86400+4*3600+5*60+6 {
		t.Errorf("uptime %d", st.Uptime)
	}
}

func TestSetUpWhereHTTPSIsAlreadyOn(t *testing.T) {
	f := mikrotiktest.New(t)
	f.EnableHTTPS()
	a, err := mikrotik.Bootstrap(ctx(t), f.Login())
	if err != nil {
		t.Fatal(err)
	}
	if a.Pin != f.Served() {
		t.Errorf("pinned %s, served %s", a.Pin, f.Served())
	}
	if len(f.Like("/certificate", mikrotik.CertName)) != 0 {
		t.Error("a certificate made where the AP had its own")
	}
	for _, c := range f.CallsFor("admin") {
		if strings.HasPrefix(c, "PATCH /ip/service") {
			t.Errorf("its HTTPS service changed: %s", c)
		}
	}
}

func TestSetUpAgainReplacesWhatItMade(t *testing.T) {
	f := mikrotiktest.New(t)
	f.With(func() { f.FingerprintColons = true }) // as a RouterOS might write it
	a1, err := mikrotik.Bootstrap(ctx(t), f.Login())
	if err != nil {
		t.Fatal(err)
	}
	a2, err := mikrotik.Bootstrap(ctx(t), f.Login())
	if err != nil {
		t.Fatal(err)
	}
	if a1.Pass == a2.Pass {
		t.Error("the same password twice")
	}
	if f.Row("/user", "panel")["password"] != a2.Pass {
		t.Error("the user's password is not the new one")
	}
	if n := strings.Count(f.Dump("/user"), "name=panel"); n != 1 {
		t.Errorf("%d panel users", n)
	}
}

func TestAnOlderRouterOSGetsTheOlderPolicies(t *testing.T) {
	f := mikrotiktest.New(t)
	f.With(func() { f.NoRestPolicy = true })
	if _, err := mikrotik.Bootstrap(ctx(t), f.Login()); err != nil {
		t.Fatal(err)
	}
	if p := f.Row("/user/group", "panel")["policy"]; strings.Contains(p, "rest-api") || !strings.Contains(p, "web") {
		t.Errorf("policy %q", p)
	}
}

func TestSetUpRefusals(t *testing.T) {
	f := mikrotiktest.New(t)
	l := f.Login()
	l.Pass = "wrong"
	if _, err := mikrotik.Bootstrap(ctx(t), l); !errors.Is(err, mikrotik.ErrLogin) {
		t.Errorf("a wrong password: %v", err)
	}
	f.With(func() { f.NoREST = true })
	if _, err := mikrotik.Bootstrap(ctx(t), f.Login()); !errors.Is(err, mikrotik.ErrNoREST) {
		t.Errorf("no REST: %v", err)
	}
	f.With(func() { f.NoREST = false })
	f.With(func() { f.Version = "6.49.10 (long-term)" })
	if _, err := mikrotik.Bootstrap(ctx(t), f.Login()); err == nil || !strings.Contains(err.Error(), "7.9 or newer") {
		t.Errorf("RouterOS 6: %v", err)
	}
	f.With(func() { f.Version = "7.16" })
	f.With(func() { f.Down = true })
	if _, err := mikrotik.Bootstrap(ctx(t), f.Login()); err == nil || !strings.Contains(err.Error(), "nothing answers") {
		t.Errorf("nothing there: %v", err)
	}
	if strings.Contains(f.Dump("/user"), "name=panel") {
		t.Error("a user made by a refused set-up")
	}
}

// Another certificate at the AP's address is refused, and nothing of the login is sent past the handshake.
func TestThePinHolds(t *testing.T) {
	f := mikrotiktest.New(t)
	a, err := mikrotik.Bootstrap(ctx(t), f.Login())
	if err != nil {
		t.Fatal(err)
	}
	f.ReplaceCert()
	c := mikrotik.NewClient(a.Base, a.User, a.Pass, a.Pin)
	defer c.Close()
	n := len(f.CallsFor("panel"))
	if _, err := c.Read(ctx(t)); !errors.Is(err, mikrotik.ErrPin) {
		t.Errorf("another certificate: %v", err)
	}
	if len(f.CallsFor("panel")) != n {
		t.Error("a call reached the AP past a certificate not pinned")
	}
}

func TestChangingAndPuttingBack(t *testing.T) {
	f := mikrotiktest.New(t)
	a, err := mikrotik.Bootstrap(ctx(t), f.Login())
	if err != nil {
		t.Fatal(err)
	}
	c := mikrotik.NewClient(a.Base, a.User, a.Pass, a.Pin)
	defer c.Close()
	st, _ := c.Read(ctx(t))
	r2 := st.Radios[1]
	keys := []string{mikrotik.KeySSID, mikrotik.KeyPassphrase, mikrotik.KeyFrequency, mikrotik.KeyDisabled}
	before, err := c.Current(ctx(t), st.Package, r2.ID, keys)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range before[:3] {
		if !s.Unset {
			t.Errorf("a profile's setting read as the interface's own: %+v", s)
		}
	}
	if before[3] != (mikrotik.Setting{Key: mikrotik.KeyDisabled, Value: "false"}) {
		t.Errorf("on: %+v", before[3])
	}
	set := []mikrotik.Setting{{Key: mikrotik.KeySSID, Value: "Upstairs"}, {Key: mikrotik.KeyPassphrase, Value: "new password"},
		{Key: mikrotik.KeyFrequency, Value: "5200"}}
	for _, s := range set {
		if err := s.Check(); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Apply(ctx(t), st.Package, r2.ID, set); err != nil {
		t.Fatal(err)
	}
	st, _ = c.Read(ctx(t))
	if r := st.Radios[1]; r.SSID != "Upstairs" || r.Passphrase != "new password" || r.Frequency != "5200" || r.InUse != 5200 {
		t.Errorf("changed: %+v", r)
	}
	// The profile is the profile still: only the interface changed.
	if p := f.Row("/interface/wifi/configuration", "cfg5"); p["ssid"] != "Home-5" {
		t.Errorf("the shared profile changed: %v", p)
	}
	if err := c.Apply(ctx(t), st.Package, r2.ID, before); err != nil {
		t.Fatal(err)
	}
	st, _ = c.Read(ctx(t))
	if r := st.Radios[1]; r.SSID != "Home-5" || r.Passphrase != "profile-pass" || r.Frequency != "" {
		t.Errorf("put back: %+v", r)
	}
	// A channel the AP's country refuses: its words.
	err = c.Apply(ctx(t), st.Package, r2.ID, []mikrotik.Setting{{Key: mikrotik.KeyFrequency, Value: "5260"}})
	if err == nil || !strings.Contains(err.Error(), "not allowed in this country") {
		t.Errorf("refused: %v", err)
	}
}

func TestOnlyTheWiFisOwnSettingsAreSent(t *testing.T) {
	for _, s := range []mikrotik.Setting{
		{Key: "name", Value: "x"}, {Key: "configuration.mode", Value: "station"},
		{Key: mikrotik.KeySSID, Value: ""}, {Key: mikrotik.KeySSID, Value: strings.Repeat("x", 33)}, {Key: mikrotik.KeySSID, Value: "a\nb"},
		{Key: mikrotik.KeyPassphrase, Value: "short"}, {Key: mikrotik.KeyPassphrase, Value: "café-café-café"},
		{Key: mikrotik.KeyFrequency, Value: "2400"}, {Key: mikrotik.KeyFrequency, Value: "5180-5240"},
		{Key: mikrotik.KeyDisabled, Value: "maybe"}, {Key: mikrotik.KeyDisabled, Unset: true},
	} {
		if err := s.Check(); err == nil {
			t.Errorf("taken: %+v", s)
		}
	}
	for _, s := range []mikrotik.Setting{{Key: mikrotik.KeySSID, Value: "Café \U0001F600"}, {Key: mikrotik.KeyFrequency, Unset: true},
		{Key: mikrotik.KeyFrequency, Value: "2412"}, {Key: mikrotik.KeyFrequency, Value: "5825"}, {Key: mikrotik.KeyDisabled, Value: "true"}} {
		if err := s.Check(); err != nil {
			t.Errorf("refused %+v: %v", s, err)
		}
	}
}

func TestTheOldWirelessPackageIsRead(t *testing.T) {
	f := mikrotiktest.New(t)
	a, err := mikrotik.Bootstrap(ctx(t), f.Login())
	if err != nil {
		t.Fatal(err)
	}
	f.Rename("/interface/wifi", "/interface/wireless")
	f.AddRow("/interface/wireless/security-profiles", map[string]string{"name": "default", "wpa2-pre-shared-key": "old pass"})
	f.Set("/interface/wireless", "wifi1", "security-profile", "default")
	f.Set("/interface/wireless", "wifi1", "ssid", "Old")
	f.Set("/interface/wireless", "wifi1", "band", "2ghz-b/g/n")
	f.Set("/interface/wireless", "wifi1", "frequency", "2412")
	f.Clear("/interface/wireless/registration-table")
	f.AddRow("/interface/wireless/registration-table", map[string]string{"interface": "wifi1", "mac-address": "AA:BB:CC:00:00:09", "signal-strength": "-61@HT20-7", "uptime": "00:01:02"})
	c := mikrotik.NewClient(a.Base, a.User, a.Pass, a.Pin)
	defer c.Close()
	st, err := c.Read(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	if st.Package != "wireless" || !st.ReadOnly || st.Radios[0].SSID != "Old" || st.Radios[0].Passphrase != "old pass" ||
		st.Radios[0].Band != "2.4" || st.Radios[0].InUse != 2412 {
		t.Errorf("read: %+v", st)
	}
	if len(st.Stations) != 1 || st.Stations[0].Signal != -61 || st.Stations[0].Uptime != 62 {
		t.Errorf("devices: %+v", st.Stations)
	}
	if err := c.Apply(ctx(t), st.Package, st.Radios[0].ID, []mikrotik.Setting{{Key: mikrotik.KeySSID, Value: "x"}}); err == nil {
		t.Error("changed on the old package")
	}
}

func TestSmallReadings(t *testing.T) {
	for in, want := range map[string]int64{"1w2d3h4m5s": 7*86400 + 2*86400 + 3*3600 + 4*60 + 5, "5m": 300, "250ms": 0, "1s250ms": 1,
		"1.5s": 1, "01:02:03": 3723, "": 0, "x": 0, "3h": 10800} {
		if got := mikrotik.Duration(in); got != want {
			t.Errorf("Duration(%q) = %d, want %d", in, got, want)
		}
	}
	for mhz, ch := range map[int]int{2412: 1, 2472: 13, 2484: 14, 5180: 36, 5825: 165, 5955: 1, 6115: 33, 100: 0} {
		if got := mikrotik.Channel(mhz); got != ch {
			t.Errorf("Channel(%d) = %d, want %d", mhz, got, ch)
		}
	}
	if !mikrotik.Radar(5260) || mikrotik.Radar(5180) || mikrotik.Radar(5745) {
		t.Error("radar")
	}
	if n := len(mikrotik.Channels("2.4")); n != 13 {
		t.Errorf("2.4: %d", n)
	}
	if a, b, c := mikrotik.Version("7.16.2 (stable)"); a != 7 || b != 16 || c != 2 {
		t.Errorf("version %d %d %d", a, b, c)
	}
	for in, ok := range map[string]bool{"192.168.88.2": true, "192.168.88.2:8443": true, "https://10.0.0.5/": true, "[fd00::5]:443": true,
		"fd00::5": true, "cap.lan": false, "0.0.0.0": false, "127.0.0.1": false, "224.0.0.1": false, "192.168.88.2:0": false, "": false} {
		_, _, err := mikrotik.ParseAddr(in)
		if (err == nil) != ok {
			t.Errorf("ParseAddr(%q): %v", in, err)
		}
	}
	if a, p, _ := mikrotik.ParseAddr("192.168.88.2:8443"); a != netip.MustParseAddr("192.168.88.2") || p != 8443 {
		t.Errorf("%s %d", a, p)
	}
}

/* What the operator's AP held after two tries: an unsigned panel-https,
 * and older signed ones. Setup makes new names and switches HTTPS on with
 * them, then removes the panel's old ones by their ids -- which RouterOS
 * took as no id while the star went as %2A (1.210.5) -- and leaves
 * someone else's alone. */
func TestSetUpClearsThePanelsOldCertificates(t *testing.T) {
	f := mikrotiktest.New(t)
	f.AddRow("/certificate", map[string]string{"name": mikrotik.CertName, "common-name": "panel-old", "key-usage": "tls-server"})
	f.AddRow("/certificate", map[string]string{"name": mikrotik.CAName + "-old", "common-name": "panel-old-ca", "key-usage": "key-cert-sign,crl-sign", "fingerprint": "ab"})
	f.AddRow("/certificate", map[string]string{"name": mikrotik.CertName + "-old", "common-name": "panel-old2", "key-usage": "tls-server", "fingerprint": "cd"})
	f.AddRow("/certificate", map[string]string{"name": "someone-elses", "common-name": "x", "key-usage": "tls-server", "fingerprint": "ef"})
	a, err := mikrotik.Bootstrap(ctx(t), f.Login())
	if err != nil {
		t.Fatal(err)
	}
	if a.Pin != f.Served() {
		t.Errorf("pinned %s, served %s", a.Pin, f.Served())
	}
	if f.Row("/certificate", mikrotik.CertName) != nil || f.Row("/certificate", "someone-elses") == nil ||
		f.Row("/certificate", mikrotik.CAName+"-old") != nil || f.Row("/certificate", mikrotik.CertName+"-old") != nil ||
		len(f.Like("/certificate", mikrotik.CertName+"-")) != 1 || len(f.Like("/certificate", mikrotik.CAName+"-")) != 1 {
		t.Errorf("the certificates after:\n%s", f.Dump("/certificate"))
	}
	// Every change to a row went by its id with the star as it is.
	for _, c := range f.CallsFor("admin") {
		if strings.Contains(c, "%2A") {
			t.Errorf("an escaped id: %s", c)
		}
	}
}
