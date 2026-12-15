/* Package qos renders sharing the line fairly (1.149.0; design/appliances.md,
 * decision 228): CAKE, the kernel's smart queue, on the router's way out to
 * the internet and -- through an IFB, a stand-in interface the WAN's
 * incoming traffic is redirected to -- on its way in, so that a device has
 * the whole line while nobody else wants it, and an equal share of it the
 * moment others do.
 *
 * # FAIR PER DEVICE
 *
 * CAKE's dual-srchost (going out) and dual-dsthost (coming in) share first
 * between the LAN's devices and then between each device's connections;
 * `nat` has it look through the router's address translation for the
 * device's own address. Shaped a little under the line's speed (Shaped):
 * the queue then forms here, where CAKE can order it, and not in the ISP's
 * modem, where it cannot.
 *
 * Only the internet is shaped: the LAN's own traffic -- shares, the panel
 * -- never passes the WAN, and a CAKE on the LAN port would have held a
 * NAS to the internet's speed.
 *
 * # PRIORITY
 *
 * By DSCP, which CAKE's diffserv4 sorts into four tins: High is AF41 (the
 * Video tin, first, up to half the line -- above that it waits its turn
 * like the rest, so a High device cannot starve the others), Low is CS1
 * (Bulk: whatever is left, and at least a sixteenth), Normal is the Best
 * Effort tin.
 *
 * The device is known going out by its hardware address, and its choice
 * kept in the connection's mark (ct mark's low byte: 0x80 and the DSCP);
 * coming in, act_ctinfo puts that DSCP on each packet before CAKE sees it.
 * Normal's DSCP coming in is 0: what servers and the ISP set is washed out,
 * so a download marked "Voice" on the internet does not jump the queue.
 * Going out, a Normal device's own marks stay -- a video call's.
 */
package qos

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// TableName is the panel's nftables table for it.
const TableName = "panel_qos"

// IFB is the stand-in interface the WAN's incoming traffic goes through.
const IFB = "panelifb"

// The levels.
const (
	High   = "high"
	Normal = "normal"
	Low    = "low"
)

// The DSCP each level is given, and the connection mark that carries it.
const (
	dscpHigh = 34 // AF41
	dscpLow  = 8  // CS1
	markOK   = 0x80
)

// ShapedPercent is how much of the line's speed is shaped to.
const ShapedPercent = 90

// MaxBoost is the longest a boost may run.
const MaxBoost = 24 * time.Hour

// Device is one device's priority.
type Device struct {
	Level string `json:"level"`
	// Until, when set, is when a boost ends; Was is the level it goes back to.
	Until *time.Time `json:"until,omitempty"`
	Was   string     `json:"was,omitempty"`
	By    string     `json:"by,omitempty"`
	At    time.Time  `json:"at"`
}

// Model is what was chosen.
type Model struct {
	Enabled bool `json:"enabled"`
	// The line's speeds, kbit/s: measured, or typed.
	DownKbit int `json:"down_kbit"`
	UpKbit   int `json:"up_kbit"`
	// Measured is when the speeds were last measured; zero when typed.
	Measured time.Time `json:"measured,omitzero"`
	// Devices are the devices not Normal, by hardware address.
	Devices map[string]Device `json:"devices,omitempty"`
	/* UploadsOnly leaves downloads unshaped (1.200.0): for a line faster
	 * than the box can queue fairly -- the operator's R5S, CAKE on one
	 * A55 core, made a 909 Mb/s line 200. Uploads keep CAKE and priority. */
	UploadsOnly bool `json:"uploads_only,omitempty"`
	// Trial is what the line did with sharing on, at the last measuring.
	Trial *Trial `json:"trial,omitempty"`
}

/* Trial is the line measured again with sharing on (1.200.0): whether
 * this box reaches the shaped speeds, and how hard its busiest core
 * worked. */
type Trial struct {
	At       time.Time `json:"at"`
	DownKbit int       `json:"down_kbit"`
	UpKbit   int       `json:"up_kbit"`
	// DownCore and UpCore are the busiest core's use, percent, in each direction.
	DownCore int `json:"down_core"`
	UpCore   int `json:"up_core"`
	// Advice is "fine", "uploads" (share uploads only) or "off".
	Advice string `json:"advice"`
}

// KeepsUpPercent is how much of a shaped speed counts as reached.
const KeepsUpPercent = 85

/* Advise says what the trial means: "fine" when both directions reach
 * KeepsUpPercent of the speed shaped to, "uploads" when only uploads do,
 * "off" when uploads don't either. */
func Advise(m Model, downKbit, upKbit int) string {
	downOK := downKbit*100 >= Shaped(m.DownKbit)*KeepsUpPercent
	upOK := upKbit*100 >= Shaped(m.UpKbit)*KeepsUpPercent
	switch {
	case downOK && upOK:
		return "fine"
	case upOK:
		return "uploads"
	}
	return "off"
}

var macRE = regexp.MustCompile(`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`)
var ifaceRE = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{0,14}$`)

// ValidMAC says whether s is a hardware address as the panel writes them.
func ValidMAC(s string) bool { return macRE.MatchString(s) }

// Shaped is the speed shaped to, kbit/s.
func Shaped(kbit int) int { return kbit * ShapedPercent / 100 }

// LevelOf is a device's level now: a boost that has ended has its old level.
func (m Model) LevelOf(mac string, now time.Time) string {
	d, ok := m.Devices[mac]
	if !ok {
		return Normal
	}
	if d.Until != nil && !now.Before(*d.Until) {
		if d.Was == "" {
			return Normal
		}
		return d.Was
	}
	return d.Level
}

// Expire takes ended boosts back to their old level; says whether any did.
func (m *Model) Expire(now time.Time) bool {
	changed := false
	for mac, d := range m.Devices {
		if d.Until == nil || now.Before(*d.Until) {
			continue
		}
		changed = true
		if d.Was == "" || d.Was == Normal {
			delete(m.Devices, mac)
			continue
		}
		m.Devices[mac] = Device{Level: d.Was, By: d.By, At: d.At}
	}
	return changed
}

// Check says what is wrong with switching sharing on, or "".
func (m Model) Check() string {
	if m.DownKbit < 1000 || m.UpKbit < 100 {
		return "the line's speeds are needed first: measure them, or type them in"
	}
	if m.DownKbit > 100_000_000 || m.UpKbit > 100_000_000 {
		return "those speeds are more than a hundred gigabits"
	}
	return ""
}

// Plan is what puts it in place: the nftables table, and the commands, in order.
type Plan struct {
	Nft string
	// Run are commands that must succeed; Try, ones whose failure is
	// expected (removing what may not be there).
	Try [][]string
	Run [][]string
	// UploadsOnly: no queue coming in, so none is looked for.
	UploadsOnly bool
}

/* On is the plan for sharing on: wan is the internet's port, lan the
 * home network's. */
func On(m Model, wan, lan string, now time.Time) (Plan, error) {
	if !ifaceRE.MatchString(wan) || !ifaceRE.MatchString(lan) {
		return Plan{}, fmt.Errorf("the ports are not known: internet %q, home network %q", wan, lan)
	}
	if p := m.Check(); p != "" {
		return Plan{}, fmt.Errorf("%s", p)
	}
	var high, low []string
	for mac := range m.Devices {
		if !ValidMAC(mac) {
			continue
		}
		switch m.LevelOf(mac, now) {
		case High:
			high = append(high, mac)
		case Low:
			low = append(low, mac)
		}
	}
	sort.Strings(high)
	sort.Strings(low)
	set := func(name string, macs []string) string {
		if len(macs) == 0 {
			return fmt.Sprintf("\tset %s {\n\t\ttype ether_addr\n\t}\n", name)
		}
		return fmt.Sprintf("\tset %s {\n\t\ttype ether_addr\n\t\telements = { %s }\n\t}\n", name, strings.Join(macs, ", "))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "table inet %s {\n", TableName)
	b.WriteString(set("high", high))
	b.WriteString(set("low", low))
	b.WriteString("\tchain forward {\n\t\ttype filter hook forward priority mangle; policy accept;\n")
	// Going out: every device Normal, then its own level over it.
	fmt.Fprintf(&b, "\t\tiifname %q ct mark set ct mark & 0xffffff00 | 0x%x\n", lan, markOK)
	fmt.Fprintf(&b, "\t\tiifname %q ether saddr @high ct mark set ct mark & 0xffffff00 | 0x%x\n", lan, markOK|dscpHigh)
	fmt.Fprintf(&b, "\t\tiifname %q ether saddr @low ct mark set ct mark & 0xffffff00 | 0x%x\n", lan, markOK|dscpLow)
	/* Coming in from the internet, every packet's mark washed first
	 * (1.227.0), and High's and Low's put back on below: what reaches the
	 * home -- and the access points' Wi-Fi queues, which follow it
	 * (mikrotik.SyncQoS) -- says the panel's priority and nothing a server
	 * or the ISP set. With a queue coming in, act_ctinfo already did this
	 * for the panel's own connections; uploads-only has none, and a
	 * connection opened from outside never had a mark. */
	fmt.Fprintf(&b, "\t\tiifname %q ip dscp != cs0 ip dscp set cs0\n", wan)
	fmt.Fprintf(&b, "\t\tiifname %q ip6 dscp != cs0 ip6 dscp set cs0\n", wan)
	for _, l := range []struct {
		mark int
		dscp string
	}{{markOK | dscpHigh, "af41"}, {markOK | dscpLow, "cs1"}} {
		fmt.Fprintf(&b, "\t\tct mark & 0xff == 0x%x ip dscp set %s\n", l.mark, l.dscp)
		fmt.Fprintf(&b, "\t\tct mark & 0xff == 0x%x ip6 dscp set %s\n", l.mark, l.dscp)
	}
	b.WriteString("\t}\n}\n")

	up, down := fmt.Sprintf("%dkbit", Shaped(m.UpKbit)), fmt.Sprintf("%dkbit", Shaped(m.DownKbit))
	/* no-split-gso (1.200.0): below a gigabit CAKE splits each batch the
	 * network card hands over back into packets, which multiplies its work
	 * on a fast download; at these speeds the delay it saves is under a
	 * millisecond. The operator's R5S was faster without it. */
	if m.UploadsOnly {
		return Plan{
			Nft: b.String(),
			Try: [][]string{
				{"tc", "qdisc", "del", "dev", wan, "ingress"},
				{"ip", "link", "del", IFB},
			},
			Run: [][]string{
				{"tc", "qdisc", "replace", "dev", wan, "root", "cake", "bandwidth", up, "diffserv4", "dual-srchost", "nat", "no-split-gso"},
			},
			UploadsOnly: true,
		}, nil
	}
	return Plan{
		Nft: b.String(),
		Try: [][]string{
			{"ip", "link", "add", IFB, "type", "ifb"},
			{"tc", "filter", "del", "dev", wan, "parent", "ffff:"},
		},
		Run: [][]string{
			{"ip", "link", "set", IFB, "up"},
			// Going out: fair between the devices, as the router's NAT hides them.
			{"tc", "qdisc", "replace", "dev", wan, "root", "cake", "bandwidth", up, "diffserv4", "dual-srchost", "nat", "no-split-gso"},
			// Coming in: through the IFB, each packet given its device's DSCP first.
			{"tc", "qdisc", "replace", "dev", wan, "handle", "ffff:", "ingress"},
			{"tc", "filter", "add", "dev", wan, "parent", "ffff:", "protocol", "all", "matchall",
				"action", "ctinfo", "dscp", "0x3f", "0x80",
				"action", "mirred", "egress", "redirect", "dev", IFB},
			{"tc", "qdisc", "replace", "dev", IFB, "root", "cake", "bandwidth", down, "diffserv4", "dual-dsthost", "nat", "ingress", "no-split-gso"},
		},
	}, nil
}

// Off is the plan for sharing off: everything On put in place, taken away.
func Off(wan string) Plan {
	p := Plan{Try: [][]string{{"ip", "link", "del", IFB}}}
	if ifaceRE.MatchString(wan) {
		p.Try = append([][]string{
			{"tc", "qdisc", "del", "dev", wan, "root"},
			{"tc", "qdisc", "del", "dev", wan, "ingress"},
		}, p.Try...)
	}
	return p
}

/* Signature is what was put in place, for the reconciler to tell whether
 * it is still there and still what is wanted. */
func (p Plan) Signature() string {
	var parts []string
	for _, c := range p.Run {
		parts = append(parts, strings.Join(c, " "))
	}
	return p.Nft + "\n" + strings.Join(parts, "\n")
}
