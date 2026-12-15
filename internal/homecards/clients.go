package homecards

import (
	"sort"
	"strings"
	"sync"
	"time"

	"panel/internal/cards"
)

/* The core's cards about the devices on the network (1.99.0): Clients,
 * which joins the net module's neighbour table ("here now") with the
 * panel's own record ("ever seen"), and Busiest devices, the net module's
 * per-device counters as rates. Moved from the page (web/devices.js's
 * busiestRows) so another device's Home and the phone can draw them. */

// Client is one entry of the net module's GET /clients.
type Client struct {
	MAC       string    `json:"mac"`
	Name      string    `json:"name"`
	Addresses []Address `json:"addresses"`
	BytesIn   *float64  `json:"bytes_in"`
	BytesOut  *float64  `json:"bytes_out"`
	Device    *Device   `json:"device"`
}

// Address is one of a client's addresses.
type Address struct {
	Addr   string `json:"addr"`
	Family string `json:"family"`
}

// Device is what the panel guesses a device is (internal/devid).
type Device struct {
	Kind       string `json:"kind"`
	KindBasis  string `json:"kind_basis"`
	Maker      string `json:"maker"`
	PrivateMAC bool   `json:"private_mac"`
}

// Seen is one device from the panel's own record.
type Seen struct {
	MAC       string
	FirstSeen time.Time
	LastSeen  time.Time
}

/* DeviceLabel is the line for what a device probably is: "Linux machine ·
 * Raspberry Pi Trading", and where the guess came from. The same as
 * web/devices.js's deviceLabel, which the Network and DHCP pages copy; the
 * cases in clients_test.go are devices-check.mjs's. */
func DeviceLabel(d *Device) (text, why string) {
	if d == nil {
		return "", ""
	}
	var parts []string
	if d.Kind != "" {
		parts = append(parts, d.Kind)
	}
	// Not the maker twice (1.91.9): "Raspberry Pi · Raspberry Pi Trading".
	makerWord := ""
	if d.Maker != "" {
		makerWord = strings.ToLower(strings.Split(d.Maker, " ")[0])
	}
	named := makerWord != "" && d.Kind != "" && strings.Contains(strings.ToLower(d.Kind), makerWord)
	if d.Maker != "" && !named {
		parts = append(parts, d.Maker)
	} else if d.PrivateMAC {
		parts = append(parts, "private address")
	}
	var whys []string
	if d.Kind != "" {
		whys = append(whys, "Guessed from "+d.KindBasis+".")
	}
	if d.Maker != "" {
		whys = append(whys, "Maker from its hardware address.")
	}
	if d.PrivateMAC {
		whys = append(whys, "It uses a random hardware address, which names no maker.")
	}
	return strings.Join(parts, " · "), strings.Join(whys, " ")
}

/* PickAddress is the one address a row shows: IPv4 first, and a real one
 * rather than a 169.254 one a device gave itself once and kept beside its
 * lease (1.91.10) -- which is still shown when it is all there is. */
func PickAddress(addrs []Address) string {
	var v4 []Address
	for _, a := range addrs {
		if a.Family == "inet" {
			v4 = append(v4, a)
		}
	}
	for _, a := range v4 {
		if !strings.HasPrefix(a.Addr, "169.254.") {
			return a.Addr
		}
	}
	if len(v4) > 0 {
		return v4[0].Addr
	}
	if len(addrs) > 0 {
		return addrs[0].Addr
	}
	return ""
}

// Busy remembers each device's counters, since a rate is the difference
// of two readings.
type Busy struct {
	mu   sync.Mutex
	prev map[string][3]float64 // in, out, at
}

// BusyRow is one device, as the list shows it.
type BusyRow struct {
	Name, IP, Kind, KindWhy string
	Down, Up                *float64
	Total                   float64
}

// Rows turns a /clients answer into rows, busiest first.
func (b *Busy) Rows(list []Client, at float64) []BusyRow {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.prev == nil {
		b.prev = map[string][3]float64{}
	}
	var rows []BusyRow
	/* Only the devices in this reading are remembered: one that left is
	 * forgotten rather than kept for the life of the process, and one that
	 * comes back starts again from no rate. */
	next := map[string][3]float64{}
	defer func() { b.prev = next }()
	for _, c := range list {
		mac := strings.ToLower(c.MAC)
		/* No accounting means no byte fields at all, which is different
		 * from a device that has moved nothing: the first cannot be shown
		 * and the second is a zero. */
		if mac == "" || c.BytesIn == nil || c.BytesOut == nil {
			continue
		}
		in, out := *c.BytesIn, *c.BytesOut
		was, had := b.prev[mac]
		next[mac] = [3]float64{in, out, at}
		var down, up *float64
		/* A counter that went DOWN was reset -- the accounting table is
		 * rebuilt when the module restarts -- and subtracting would draw an
		 * enormous bogus figure exactly when somebody is looking at it.
		 * Bytes per second: Rate multiplies by 8. */
		if had && at > was[2] && in >= was[0] && out >= was[1] {
			dt := at - was[2]
			down, up = cards.F((in-was[0])/dt), cards.F((out-was[1])/dt)
		}
		text, why := DeviceLabel(c.Device)
		rows = append(rows, BusyRow{Name: c.Name, IP: PickAddress(c.Addresses), Kind: text, KindWhy: why,
			Down: down, Up: up, Total: in + out})
	}
	/* By what they are doing NOW, then by what they have moved -- so the
	 * list is ordered usefully on the first reading, before any rate. */
	rate := func(r BusyRow) float64 {
		v := 0.0
		if r.Down != nil {
			v += *r.Down
		}
		if r.Up != nil {
			v += *r.Up
		}
		return v
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if a, b := rate(rows[i]), rate(rows[j]); a != b {
			return a > b
		}
		return rows[i].Total > rows[j].Total
	})
	return rows
}

/* Busiest is the Busiest devices card: five rows, enough to name the thing
 * saturating the connection and short enough not to become a device list,
 * which is a different page. */
func Busiest(list []Client, rows []BusyRow) cards.Card {
	c := cards.Card{Type: cards.TypeList, Level: cards.LevelGood, List: &cards.List{
		Columns: []string{"Device", "Down", "Up", "Total"}, Rows: []cards.Row{}}}
	if len(rows) == 0 {
		c.List.Empty = "no devices seen yet"
		if len(list) > 0 {
			c.List.Empty = "per-device accounting is not running"
		}
		return c
	}
	if len(rows) > 5 {
		rows = rows[:5]
	}
	rateCol := func(v *float64, class string) cards.Col {
		/* A device moving nothing is QUIET, so the eye goes to the row with
		 * traffic before it has read a digit; an unknown rate is not
		 * traffic either. */
		if v == nil {
			return cards.Col{Text: "–", Class: class, Idle: true}
		}
		return cards.Col{Text: cards.Rate(*v), Class: class, Idle: *v == 0}
	}
	for _, r := range rows {
		title := r.Name
		if title == "" {
			title = r.Kind
		}
		if title == "" {
			title = r.IP
		}
		if title == "" {
			title = "unknown"
		}
		row := cards.Row{Name: title, Cols: []cards.Col{
			rateCol(r.Down, "down"), rateCol(r.Up, "up"),
			{Text: cards.Bytes(r.Total), Class: "total"},
		}}
		// The hover says where a guess came from.
		if r.Name == "" && r.Kind != "" {
			row.Hint = r.KindWhy
		}
		if r.IP != "" && title != r.IP {
			row.Detail = r.IP
		}
		c.List.Rows = append(c.List.Rows, row)
	}
	return c
}

/* Clients is the Clients card: how many are here now, of those seen in the
 * last seven days, and how many joined in the last hour. Offline is the
 * difference between the neighbour table (which forgets) and the panel's
 * record (which has no idea what is awake): neither alone can say it. */
func Clients(present []Client, seen []Seen, now time.Time) cards.Card {
	weekAgo, hourAgo := now.Add(-7*24*time.Hour), now.Add(-time.Hour)
	c := SeenCounts{LastOf: map[string]time.Time{}}
	for _, d := range seen {
		m := strings.ToLower(d.MAC)
		if _, dup := c.LastOf[m]; dup {
			continue
		}
		c.Recorded++
		c.LastOf[m] = d.LastSeen
		if !d.LastSeen.Before(weekAgo) {
			c.Week++
		}
		if !d.FirstSeen.IsZero() && !d.FirstSeen.Before(hourAgo) {
			c.Joined++
		}
	}
	return ClientsCounted(present, c, now)
}

/* SeenCounts is what the Clients card needs of the record of devices
 * (1.189.0): how many it holds, how many of them were seen this week and
 * first seen this hour, and when each device online now was last seen, if
 * it is in it. The store counts them (Store.DevicesSeenCounts) rather than
 * the card reading every row there has ever been, every two seconds. */
type SeenCounts struct {
	Recorded, Week, Joined int
	LastOf                 map[string]time.Time // lower-case MAC -> last seen, for those asked about
}

// ClientsCounted is the Clients card from the record's counts.
func ClientsCounted(present []Client, c SeenCounts, now time.Time) cards.Card {
	here := map[string]bool{}
	for _, cl := range present {
		if m := strings.ToLower(cl.MAC); m != "" {
			here[m] = true
		}
	}
	weekAgo := now.Add(-7 * 24 * time.Hour)
	/* A device the sweep can see and the record has not caught up with is
	 * still here this week, and known; left out, the figures would read
	 * lower than "online" on a fresh install. One the record has but last
	 * saw before the week is here now, so this week too. */
	unrecorded, stale := 0, 0
	for m := range here {
		last, ok := c.LastOf[m]
		switch {
		case !ok:
			unrecorded++
		case last.Before(weekAgo):
			stale++
		}
	}
	online, known := len(here), c.Recorded+unrecorded
	offline := known - online
	if offline < 0 {
		offline = 0
	}
	week, joined := c.Week+stale+unrecorded, c.Joined
	pct := 0.0
	if known > 0 {
		pct = float64(online) / float64(known) * 100
	}
	n := func(v int) string { return cards.Count(int64(v)) }
	return cards.Card{Type: cards.TypeGauge, Level: cards.LevelGood, Note: n(known) + " known",
		Gauge: &cards.Gauge{
			Ring: &cards.Ring{Pct: pct, Center: n(online), Label: "online", Keys: []cards.Key{
				{Swatch: "on", Label: "Online", Value: n(online)},
				{Swatch: "off", Label: "Offline", Value: n(offline)},
				/* No swatch on purpose: online and offline are slices of the
				 * ring, and this is the total they are drawn from. */
				{Swatch: "none", Label: "Seen in the last 7 days", Value: n(week)},
			}},
			Figures: []cards.Figure{
				{Label: "Joined in the last hour", Value: n(joined)},
				{Label: "Known devices", Value: n(known)},
			},
		}}
}

/* NotReporting is a card whose source did not answer (1.99.0). What it
 * last showed stays, marked "not reporting", so the card does not go blank
 * on one slow answer -- and does not go on looking current either. One
 * failure is a transient (/clients spawns three processes on a busy
 * router), so the status line hears of it only from the second in a row,
 * as msg. With nothing shown yet, an empty card of the type; a chart has
 * no empty shape worth drawing, so none (ok false). */
func NotReporting(typ, msg string, last *cards.Card, fails int) (cards.Card, bool) {
	var c cards.Card
	if last != nil && last.Type == typ {
		c = *last
	} else {
		c = cards.Card{Type: typ, Level: cards.LevelGood}
		switch typ {
		case cards.TypeNumber:
			c.Number = &cards.Number{Caption: "not reporting"}
		case cards.TypeGauge:
			c.Gauge = &cards.Gauge{}
		case cards.TypeList:
			c.List = &cards.List{Rows: []cards.Row{}, Empty: "not reporting"}
		case cards.TypeStatus:
			c.Status = &cards.Status{Text: "not reporting"}
		default:
			return cards.Card{}, false
		}
	}
	c.Note = "not reporting"
	if fails >= 2 {
		c.Level, c.Msg = cards.LevelBad, msg
	}
	return c, true
}
