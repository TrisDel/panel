package hostapdconf

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// A Raspberry Pi 4's radio (brcmfmac), as `iw list` says it, cut down.
const piPhy = `Wiphy phy0
	wiphy index: 0
	max # scan SSIDs: 10
	Supported Ciphers:
		* WEP40 (00-0f-ac:1)
		* CCMP-128 (00-0f-ac:4)
	Available Antennas: TX 0 RX 0
	Supported interface modes:
		 * IBSS
		 * managed
		 * AP
		 * P2P-client
		 * P2P-GO
		 * P2P-device
	Band 1:
		Capabilities: 0x1062
			HT20/HT40
		Frequencies:
			* 2412.0 MHz [1] (20.0 dBm)
			* 2437 MHz [6] (20.0 dBm)
			* 2462 MHz [11] (20.0 dBm)
			* 2467 MHz [12] (20.0 dBm) (no IR)
			* 2484 MHz [14] (disabled)
	Band 2:
		Capabilities: 0x1062
		VHT Capabilities (0x00001020):
		Frequencies:
			* 5180 MHz [36] (20.0 dBm)
			* 5200 MHz [40] (20.0 dBm)
			* 5260 MHz [52] (20.0 dBm) (no IR, radar detection)
			* 5745 MHz [149] (20.0 dBm) (no IR)
	valid interface combinations:
		 * #{ managed } <= 1, #{ P2P-device } <= 1, #{ P2P-client, P2P-GO } <= 1,
		   total <= 3, #channels <= 2
	Supported commands:
		 * new_interface
`

func TestTheRadioIsRead(t *testing.T) {
	rs := ParsePhys(piPhy)
	if len(rs) != 1 || rs[0].Phy != "phy0" || !rs[0].AP {
		t.Fatalf("%+v", rs)
	}
	r := &rs[0]
	if got := r.Channels("2.4"); len(got) != 3 || got[0] != 1 || got[2] != 11 {
		t.Errorf("2.4 GHz: %v", got)
	}
	if got := r.Channels("5"); len(got) != 2 || got[0] != 36 || got[1] != 40 {
		t.Errorf("5 GHz: %v (radar and no-IR left out)", got)
	}
	noAP := ParsePhys(strings.Replace(piPhy, "\t\t * AP\n", "", 1))
	if noAP[0].AP {
		t.Error("an access point where the radio has none")
	}
	if got := (*Radio)(nil).Channels("5"); len(got) != 4 {
		t.Errorf("no radio known: %v", got)
	}
}

func good() Settings {
	return Settings{Iface: "wlan0", SSID: "Thuis", Passphrase: "correct horse", Band: "2.4", Country: "NL"}
}

func TestSettingsAreChecked(t *testing.T) {
	r := &ParsePhys(piPhy)[0]
	if p := good().Check(r); len(p) != 0 {
		t.Errorf("good: %v", p)
	}
	if s := good(); func() bool { s.SSID = strings.Repeat("a", 32); return len(s.Check(r)) != 0 }() {
		t.Error("32 bytes refused")
	}
	for name, c := range map[string]struct {
		edit func(*Settings)
		want string
	}{
		"no name":        {func(s *Settings) { s.SSID = "" }, "give the network a name"},
		"a long name":    {func(s *Settings) { s.SSID = strings.Repeat("é", 17) }, "at most 32 bytes"},
		"33 bytes":       {func(s *Settings) { s.SSID = strings.Repeat("a", 33) }, "at most 32 bytes"},
		"a newline":      {func(s *Settings) { s.SSID = "Thuis\nwpa=0" }, "cannot be typed"},
		"short password": {func(s *Settings) { s.Passphrase = "1234567" }, "at least 8"},
		"long password":  {func(s *Settings) { s.Passphrase = strings.Repeat("a", 64) }, "at most 63"},
		"password line":  {func(s *Settings) { s.Passphrase = "abcdefgh\nwpa=0" }, "English keyboard"},
		"password é":     {func(s *Settings) { s.Passphrase = "wachtwoordé" }, "English keyboard"},
		"no country":     {func(s *Settings) { s.Country = "" }, "choose the country"},
		"world":          {func(s *Settings) { s.Country = "00" }, "choose the country"},
		"lower":          {func(s *Settings) { s.Country = "nl" }, "choose the country"},
		"a band":         {func(s *Settings) { s.Band = "6" }, "2.4 GHz or 5 GHz"},
		"radar channel":  {func(s *Settings) { s.Band, s.Channel = "5", 52 }, "channel 52 is not one"},
		"no IR channel":  {func(s *Settings) { s.Channel = 12 }, "channel 12 is not one"},
		"no port":        {func(s *Settings) { s.Iface = "wlan0; reboot" }, "not named"},
	} {
		s := good()
		c.edit(&s)
		if p := strings.Join(s.Check(r), "; "); !strings.Contains(p, c.want) {
			t.Errorf("%s: %q, wanted %q", name, p, c.want)
		}
	}
	// A band the radio has no usable channel on.
	only24 := &Radio{AP: true, Bands: map[string][]Channel{"2.4": {{Number: 6, MHz: 2437}}, "5": {{Number: 52, MHz: 5260, Radar: true}}}}
	s := good()
	s.Band = "5"
	if p := strings.Join(s.Check(only24), "; "); !strings.Contains(p, "no 5 GHz channel") {
		t.Errorf("no 5 GHz: %q", p)
	}
}

func TestTheFileIsRendered(t *testing.T) {
	r := &ParsePhys(piPhy)[0]
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	s := good()
	s.SSID = `Huis "van" Robin; ok`
	body, err := Render(s, r, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		Marker + ", 2026-10-07T12:00:00Z\n",
		"\ninterface=wlan0\ndriver=nl80211\n",
		"\nssid2=" + "48756973202276616e2220526f62696e3b206f6b\n",
		"\nutf8_ssid=1\n", "\ncountry_code=NL\nieee80211d=1\nhw_mode=g\nchannel=6\nieee80211n=1\nwmm_enabled=1\n",
		"\nwpa=2\nwpa_key_mgmt=WPA-PSK\n", "\nrsn_pairwise=CCMP\nwpa_passphrase=correct horse\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in\n%s", want, body)
		}
	}
	if strings.Contains(body, "ieee80211ac") || strings.Contains(body, "\nssid=") {
		t.Errorf("2.4 GHz with ac, or the name in the clear:\n%s", body)
	}
	s.Band, s.Channel = "5", 40
	body, _ = Render(s, r, now)
	if !strings.Contains(body, "\nhw_mode=a\nchannel=40\nieee80211n=1\nieee80211ac=1\n") {
		t.Errorf("5 GHz:\n%s", body)
	}
	// No channel chosen: the band's default, or the first the radio has.
	s.Channel = 0
	if body, _ = Render(s, r, now); !strings.Contains(body, "\nchannel=36\n") {
		t.Errorf("5 GHz, chosen by the panel:\n%s", body)
	}
	odd := &Radio{AP: true, Bands: map[string][]Channel{"5": {{Number: 44, MHz: 5220}, {Number: 48, MHz: 5240}}}}
	if got := s.EffectiveChannel(odd); got != 44 {
		t.Errorf("no 36 here: %d", got)
	}
	s.Passphrase = "short"
	if _, err := Render(s, r, now); err == nil {
		t.Error("a bad setting rendered")
	}
}

func TestStations(t *testing.T) {
	out := `Station AA:BB:CC:00:00:01 (on wlan0)
	inactive time:	120 ms
	rx bytes:	1234
	signal:  	-52 [-52, -54] dBm
	signal avg:	-53 dBm
	tx bitrate:	72.2 MBit/s MCS 7 short GI
	rx bitrate:	65.0 MBit/s MCS 6
	connected time:	3600 seconds
Station aa:bb:cc:00:00:02 (on wlan0)
	signal:  	-78 dBm
	connected time:	12 seconds
`
	st := ParseStations(out)
	dbm := func(s Station) any {
		if s.SignalDBm == nil {
			return nil
		}
		return *s.SignalDBm
	}
	if len(st) != 2 || st[0].MAC != "aa:bb:cc:00:00:01" || dbm(st[0]) != -52 || st[0].ConnectedSec != 3600 ||
		st[0].InactiveMs != 120 || st[0].TxMbps != 72.2 || st[0].RxMbps != 65 || dbm(st[1]) != -78 {
		t.Errorf("%+v", st)
	}
	/* A driver that says no signal, or 0 dBm (1.145.3: the Pi 4's read as
	 * "strong (0 dBm)"): nothing. One that says only an average, or the
	 * last acknowledgement's: that. Each station its own. */
	st = ParseStations(`Station aa:bb:cc:00:00:01 (on wlan0)
	signal:  	0 dBm
	connected time:	1514 seconds
Station aa:bb:cc:00:00:02 (on wlan0)
	connected time:	10 seconds
Station aa:bb:cc:00:00:03 (on wlan0)
	signal:  	0 dBm
	signal avg:	-61 dBm
	last ack signal:-70 dBm
Station aa:bb:cc:00:00:04 (on wlan0)
	last ack signal:-70 dBm
Station aa:bb:cc:00:00:05 (on wlan0)
	signal avg:	-64 dBm
	signal:  	-58 [-58] dBm
`)
	got := []any{}
	for _, s := range st {
		got = append(got, dbm(s))
	}
	if fmt.Sprint(got) != "[<nil> <nil> -61 -70 -58]" || st[0].ConnectedSec != 1514 {
		t.Errorf("signals: %v", got)
	}
	// The operator's Raspberry Pi 4 (brcmfmac, as an access point), verbatim: no signal at all, the speeds.
	st = ParseStations("Station ce:26:dd:4b:f1:ee (on wlan0)\n\tinactive time:\t1000 ms\n\trx bytes:\t1909511\n\trx packets:\t8725\n" +
		"\ttx bytes:\t34322538\n\ttx packets:\t27420\n\ttx failed:\t325\n\ttx bitrate:\t86.6 MBit/s\n\trx bitrate:\t86.6 MBit/s\n" +
		"\tauthorized:\tyes\n\tauthenticated:\tyes\n\tassociated:\tyes\n\tWMM/WME:\tyes\n\tTDLS peer:\tno\n\tDTIM period:\t2\n" +
		"\tbeacon interval:100\n\tconnected time:\t866 seconds\n\tcurrent time:\t1791382924905 ms\n")
	if len(st) != 1 || st[0].MAC != "ce:26:dd:4b:f1:ee" || st[0].SignalDBm != nil || st[0].TxMbps != 86.6 || st[0].RxMbps != 86.6 ||
		st[0].ConnectedSec != 866 || st[0].InactiveMs != 1000 {
		t.Errorf("the Pi 4's: %+v", st)
	}
	if len(ParseStations("")) != 0 {
		t.Error("stations from nothing")
	}
}

func TestQRText(t *testing.T) {
	if got := QRText(`Huis;1`, `a:b\c,"d"`); got != `WIFI:T:WPA;S:Huis\;1;P:a\:b\\c\,\"d\";;` {
		t.Errorf("%s", got)
	}
}
