package homecards

import (
	"testing"
	"time"

	"panel/internal/cards"
)

/* The Clients and Busiest devices cards, on real payloads. The cases are
 * devices-check.mjs's, which ran the page's busiestRows until 1.99.0; the
 * label cases are the ones the Network and DHCP pages' copies are held to,
 * with web/devices.js's answers. */

func f(v float64) *float64 { return &v }

var pi = Client{
	MAC: "dc:a6:32:12:34:56",
	Addresses: []Address{
		{Addr: "169.254.12.107", Family: "inet"},
		{Addr: "192.168.50.165", Family: "inet"},
	},
	BytesIn: f(0), BytesOut: f(0),
	Device: &Device{Maker: "Raspberry Pi Trading", Kind: "Linux machine", KindBasis: "how it asks for an address"},
}

func TestTheBusiestDevices(t *testing.T) {
	rows := (&Busy{}).Rows([]Client{pi}, 100)
	if len(rows) != 1 || rows[0].IP != "192.168.50.165" {
		t.Errorf("the lease is not shown, not the self-assigned address: %+v", rows)
	}
	if rows[0].Kind != "Linux machine · Raspberry Pi Trading" || rows[0].KindWhy == "" {
		t.Errorf("an unnamed device does not carry what it probably is: %+v", rows[0])
	}
	if got := PickAddress([]Address{{Addr: "169.254.1.2", Family: "inet"}}); got != "169.254.1.2" {
		t.Errorf("a link-local address is not shown when it is all there is: %q", got)
	}
	if got := PickAddress([]Address{{Addr: "fe80::1", Family: "inet6"}}); got != "fe80::1" {
		t.Errorf("an IPv6-only device: %q", got)
	}
	if got := PickAddress(nil); got != "" {
		t.Errorf("no addresses: %q", got)
	}
	if rows := (&Busy{}).Rows([]Client{{MAC: "02:00:00:00:00:01"}}, 100); len(rows) != 0 {
		t.Error("a device with no accounting is not left out")
	}
	b := &Busy{}
	a := pi
	a.BytesIn, a.BytesOut = f(1000), f(0)
	b.Rows([]Client{a}, 100)
	a.BytesIn, a.BytesOut = f(3000), f(500)
	rows = b.Rows([]Client{a}, 102)
	if rows[0].Down == nil || *rows[0].Down != 1000 || *rows[0].Up != 250 {
		t.Errorf("rates are not bytes per second between readings: %+v", rows[0])
	}
	// A counter that went down was reset: no rate, not a negative one.
	a.BytesIn = f(10)
	if rows = b.Rows([]Client{a}, 104); rows[0].Down != nil {
		t.Errorf("a reset counter gave a rate: %v", *rows[0].Down)
	}

	card := Busiest([]Client{a}, rows)
	if err := card.Validate(); err != nil {
		t.Fatal(err)
	}
	r := card.List.Rows[0]
	if r.Name != "Linux machine · Raspberry Pi Trading" || r.Detail != "192.168.50.165" || r.Hint == "" {
		t.Errorf("the row: %+v", r)
	}
	if !r.Cols[0].Idle || r.Cols[0].Text != "–" {
		t.Errorf("an unknown rate is not quiet: %+v", r.Cols[0])
	}
	if c := Busiest([]Client{{MAC: "x"}}, nil); c.List.Empty != "per-device accounting is not running" {
		t.Errorf("empty: %q", c.List.Empty)
	}
	if c := Busiest(nil, nil); c.List.Empty != "no devices seen yet" {
		t.Errorf("empty: %q", c.List.Empty)
	}
}

func TestTheDeviceLabelIsThePages(t *testing.T) {
	for _, c := range []struct {
		d         *Device
		text, why string
	}{
		{&Device{Kind: "Raspberry Pi", KindBasis: "x", Maker: "Raspberry Pi Trading"},
			"Raspberry Pi", "Guessed from x. Maker from its hardware address."},
		{&Device{Kind: "Linux machine", KindBasis: "y", Maker: "Raspberry Pi Trading"},
			"Linux machine · Raspberry Pi Trading", "Guessed from y. Maker from its hardware address."},
		{&Device{Kind: "QEMU/KVM virtual interface", KindBasis: "z", PrivateMAC: true},
			"QEMU/KVM virtual interface · private address",
			"Guessed from z. It uses a random hardware address, which names no maker."},
		{&Device{PrivateMAC: true}, "private address", "It uses a random hardware address, which names no maker."},
		{&Device{Maker: "Samsung"}, "Samsung", "Maker from its hardware address."},
		{nil, "", ""},
	} {
		text, why := DeviceLabel(c.d)
		if text != c.text || why != c.why {
			t.Errorf("%+v: got %q / %q", c.d, text, why)
		}
	}
}

func TestTheClientsCard(t *testing.T) {
	now := time.Now()
	here := []Client{{MAC: "AA:00:00:00:00:01"}, {MAC: "aa:00:00:00:00:02"}}
	seen := []Seen{
		{MAC: "aa:00:00:00:00:01", FirstSeen: now.Add(-30 * time.Minute), LastSeen: now},
		{MAC: "aa:00:00:00:00:03", FirstSeen: now.Add(-48 * time.Hour), LastSeen: now.Add(-24 * time.Hour)},
		{MAC: "aa:00:00:00:00:04", FirstSeen: now.Add(-30 * 24 * time.Hour), LastSeen: now.Add(-20 * 24 * time.Hour)},
	}
	c := Clients(here, seen, now)
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	ring := c.Gauge.Ring
	// Online 2 (one not recorded yet), known 4, offline 2; this week: .01
	// (here), .03 (a day ago), .02 (here, not recorded) = 3; joined: .01.
	if ring.Center != "2" || ring.Keys[1].Value != "2" || ring.Keys[2].Value != "3" ||
		c.Gauge.Figures[0].Value != "1" || c.Gauge.Figures[1].Value != "4" || ring.Pct != 50 {
		t.Errorf("%+v %+v", ring, c.Gauge.Figures)
	}
}

func TestACardThatStopsReportingKeepsWhatItShowedAndSaysSo(t *testing.T) {
	one, _ := NotReporting(cards.TypeGauge, "cannot read the network", nil, 1)
	two, _ := NotReporting(cards.TypeGauge, "cannot read the network", nil, 2)
	if one.Level != cards.LevelGood || two.Level != cards.LevelBad || two.Msg == "" {
		t.Error("one failure is a transient; two are a problem")
	}
	last := cards.Card{Type: cards.TypeNumber, Level: cards.LevelGood, Number: &cards.Number{Value: cards.F(3)}}
	c, ok := NotReporting(cards.TypeNumber, "x", &last, 2)
	if !ok || c.Number.Value == nil || *c.Number.Value != 3 || c.Note != "not reporting" || c.Validate() != nil {
		t.Errorf("%+v", c)
	}
	for _, typ := range []string{cards.TypeNumber, cards.TypeGauge, cards.TypeList, cards.TypeStatus} {
		if c, ok := NotReporting(typ, "x", nil, 2); !ok || c.Validate() != nil {
			t.Errorf("%s: %v", typ, c.Validate())
		}
	}
	if _, ok := NotReporting(cards.TypeChart, "x", nil, 2); ok {
		t.Error("an empty chart")
	}
}

func TestBusyForgetsDevicesThatLeft(t *testing.T) {
	b := &Busy{}
	a := Client{MAC: "02:00:00:00:00:01", BytesIn: cards.F(1), BytesOut: cards.F(1)}
	c := Client{MAC: "02:00:00:00:00:02", BytesIn: cards.F(1), BytesOut: cards.F(1)}
	b.Rows([]Client{a, c}, 100)
	b.Rows([]Client{a}, 102)
	if len(b.prev) != 1 {
		t.Errorf("remembered %d devices", len(b.prev))
	}
}
