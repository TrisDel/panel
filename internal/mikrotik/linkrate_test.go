package mikrotik

import "testing"

/* A device's link from its rate (1.221.0): the operator's wAP ax's own
 * registration table, 2 December 2026, and the older package's form. */
func TestALinkIsReadFromItsRate(t *testing.T) {
	for _, c := range []struct {
		rate, mode     string
		max            int
		kbit           int64
		width, streams int
	}{
		{"516.2Mbps", "5ghz-ax", 40, 516200, 40, 2}, // his MacBookPro, on a 40 MHz channel
		{"412.9Mbps", "5ghz-ax", 40, 412900, 40, 2}, // his iPhone
		{"206.5Mbps", "5ghz-ax", 40, 206500, 0, 0},  // 40 MHz × 1 or 20 MHz × 2: not said
		{"195.0Mbps", "5ghz-ax", 20, 195000, 20, 2}, // the long guard interval, on 20 MHz
		{"400.0Mbps", "5ghz-ac", 40, 400000, 40, 2}, // Living-Room, Wi-Fi 5
		{"1200.9Mbps", "5ghz-ax", 80, 1200900, 80, 2},
		{"1200.9Mbps", "5ghz-ax", 160, 1200900, 0, 0}, // 80 × 2 or 160 × 1
		{"144.0Mbps", "2ghz-n", 0, 144000, 20, 2},
		{"229.4Mbps", "5ghz-ax", 20, 229400, 20, 2}, // on a 20 MHz channel: said
		{"6.0Mbps", "5ghz-ax", 40, 6000, 0, 0},      // a basic rate: an idle device
		{"1000.0kbps", "2ghz-n", 20, 1000, 0, 0},
		{"286.7Mbps-20MHz/2S/SGI", "", 0, 286700, 20, 2}, // the older package says it
		{"", "5ghz-ax", 0, 0, 0, 0},
	} {
		l := LinkOf(c.rate, c.mode, c.max)
		if l.Kbit != c.kbit || l.Width != c.width || l.Streams != c.streams {
			t.Errorf("%s %s: %+v", c.rate, c.mode, l)
		}
	}
	if Generation("5ghz-ax") != "6" || Generation("5ghz-ac") != "5" || Generation("2ghz-n") != "4" || Generation("2ghz-g") != "" {
		t.Error("generations")
	}
	if RateKbit("1.2Gbps") != 1200000 || RateKbit("54Mbps") != 54000 {
		t.Error("rates")
	}
}

// Each device is given its radio's channel and width now; a second network its master's.
func TestDevicesHaveTheirRadiosChannel(t *testing.T) {
	st := &State{Radios: []Radio{{Name: "wifi2", InUse: 5180, WidthInUse: 80}, {Name: "guest", Master: "wifi2"}},
		Stations: []Station{{Radio: "wifi2", TxRate: "1200.9Mbps", Mode: "5ghz-ax"}, {Radio: "guest"}, {Radio: "wifi9"}}}
	placeStations(st)
	if s := st.Stations; s[0].Channel != 36 || s[0].ChannelWidth != 80 || s[0].Down.Width != 80 || s[0].Down.Streams != 2 ||
		s[1].Channel != 36 || s[2].Channel != 0 {
		t.Errorf("%+v", st.Stations)
	}
}
