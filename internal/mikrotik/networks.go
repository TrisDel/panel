package mikrotik

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

/* Wi-Fi for guests, and devices moved to Isolated or Guest by their
 * hardware address (1.223.0; the operator, 2 December 2026: "With the
 * mikrotik now connected to the 2nd lan port of the r5s, isolation and
 * guest should work good right?" -- they did not: the AP's one network
 * was untagged, so everything landed on Home).
 *
 * The router carries Isolated and Guest as VLANs of its LAN (netzones), so
 * the AP has to tag them on its cable:
 *
 *   - its bridge filters VLANs, with Isolated's and Guest's tags carried
 *     on its cable ports and its Wi-Fi interfaces. Everything untagged --
 *     Home, and the AP's own address the panel reaches it on -- stays as
 *     it was (VLAN 1, untagged).
 *   - Wi-Fi for guests is a second network on each radio, its devices
 *     put on Guest's tag (datapath vlan-id) and kept from each other
 *     (client isolation).
 *   - a device sorted as a thing or a visitor's gets an access-list entry
 *     with its network's tag (vlan-id, RouterOS 7.13+), and is
 *     disconnected once so it comes back on that network, under the same
 *     Wi-Fi name.
 *
 * RouterOS's wifi driver (wifi-qcom, the wAP ax's) does the tagging
 * towards the device itself; the interfaces with a datapath vlan-id are
 * added to the bridge's VLAN table by RouterOS, the others the panel adds.
 *
 * Everything the panel makes is marked by its comment, and nothing else
 * is touched. SyncNetworks makes the AP match what is wanted, so running
 * it again changes nothing.
 *
 * Turning VLAN filtering on is the one step that could leave the panel
 * unable to reach the AP. So, before it, the AP is given a scheduled task
 * that turns filtering off again after a while; the panel removes it once
 * it has read the AP back (Disarm). */

const (
	// CommentGuest marks the panel's guest networks; CommentMove its access-list entries; CommentVLAN its bridge VLANs.
	CommentGuest = "panel guest"
	CommentMove  = "panel move"
	CommentVLAN  = "panel"
	// UndoTask is the scheduled task that turns VLAN filtering off if the panel is not back.
	UndoTask = "panel-undo"
	// guestSuffix names a radio's guest network: "wifi1-guest".
	guestSuffix = "-guest"
)

// Networks is what the AP is to carry.
type Networks struct {
	// Tags are the router's networks' VLANs the AP carries on its cable (Isolated's, Guest's).
	Tags []int
	// Guest is Wi-Fi for guests, nil for none.
	Guest *Guest
	// Moves are devices by hardware address (any case) and the VLAN each goes on.
	Moves map[string]int
}

// Guest is Wi-Fi for guests: its name, its password and the VLAN its devices go on.
type Guest struct {
	SSID       string
	Passphrase string
	VLAN       int
}

// needs: any of it needs the bridge to filter VLANs.
func (n Networks) needs() bool { return n.Guest != nil || len(n.Moves) > 0 }

// Check refuses what could not be sent.
func (n Networks) Check() error {
	for _, t := range n.Tags {
		if t < 2 || t > 4094 {
			return fmt.Errorf("VLAN %d is not one the panel carries", t)
		}
	}
	if g := n.Guest; g != nil {
		if err := (Setting{Key: KeySSID, Value: g.SSID}).Check(); err != nil {
			return err
		}
		if err := (Setting{Key: KeyPassphrase, Value: g.Passphrase}).Check(); err != nil {
			return err
		}
		if !n.carries(g.VLAN) {
			return fmt.Errorf("guests' VLAN %d is not carried", g.VLAN)
		}
	}
	for mac, v := range n.Moves {
		if !macRE(mac) {
			return fmt.Errorf("%q is not a hardware address", mac)
		}
		if !n.carries(v) {
			return fmt.Errorf("VLAN %d is not carried", v)
		}
	}
	return nil
}

func (n Networks) carries(v int) bool {
	for _, t := range n.Tags {
		if t == v {
			return true
		}
	}
	return false
}

func macRE(s string) bool {
	if len(s) != 17 {
		return false
	}
	for i, r := range s {
		if i%3 == 2 {
			if r != ':' {
				return false
			}
		} else if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}

// Synced is what SyncNetworks did.
type Synced struct {
	// Changed says each change in a few words; empty when the AP was as wanted.
	Changed []string `json:"changed"`
	// Armed: the undo task was left on the AP, for Disarm once it answers.
	Armed bool `json:"armed,omitempty"`
	// Disconnected is how many devices were sent to reconnect.
	Disconnected int `json:"disconnected,omitempty"`
}

/* SyncNetworks makes the AP carry want. safety is how long the AP waits
 * before turning VLAN filtering off by itself, when the panel turns it on
 * (0: no undo task). */
func (c *Client) SyncNetworks(ctx context.Context, pkg string, want Networks, safety time.Duration) (Synced, error) {
	var out Synced
	if pkg != "wifi" && pkg != "wifiwave2" {
		return out, errors.New("the panel does not change this access point's Wi-Fi: it runs RouterOS's older wireless package")
	}
	if err := want.Check(); err != nil {
		return out, err
	}
	base := Base(pkg)
	ifs, err := c.Items(ctx, base)
	if err != nil {
		return out, err
	}
	var masters, guests []Item
	names := map[string]bool{}
	for _, it := range ifs {
		names[it["name"]] = true
		switch {
		case it["comment"] == CommentGuest:
			guests = append(guests, it)
		case it["master-interface"] == "" && !strings.HasPrefix(it["configuration.mode"], "station"):
			masters = append(masters, it)
		}
	}
	bridge, uplinks, err := c.bridgeOf(ctx, base, masters, names)
	if err != nil {
		if !want.needs() && len(guests) == 0 {
			return out, nil // nothing to carry, nothing to take away
		}
		return out, err
	}
	did := func(f string, a ...any) { out.Changed = append(out.Changed, fmt.Sprintf(f, a...)) }

	// The bridge's VLANs: each tag on the cable ports and the radios.
	if err := c.syncVLANs(ctx, bridge["name"], uplinks, masters, want, did); err != nil {
		return out, err
	}
	// The guest networks, one on each radio.
	if err := c.syncGuests(ctx, base, bridge["name"], masters, guests, want.Guest, did); err != nil {
		return out, err
	}
	// The devices moved.
	kick, err := c.syncMoves(ctx, base, want.Moves, did)
	if err != nil {
		return out, err
	}
	// Filtering last: everything it needs is there by now.
	filtering := bridge.Bool("vlan-filtering")
	switch {
	case want.needs() && !filtering:
		if safety > 0 {
			if err := c.Arm(ctx, bridge["name"], safety); err != nil {
				return out, fmt.Errorf("the access point's undo could not be set: %w", err)
			}
			out.Armed = true
		}
		err := c.Do(ctx, http.MethodPatch, "/interface/bridge/"+itemID(bridge[".id"]), map[string]string{"vlan-filtering": "yes"}, nil)
		if err != nil && !out.Armed {
			return out, err
		}
		/* The bridge restarting can cut this very answer off: whether it
		 * took is for reading it back to say (Disarm's caller). */
		did("VLANs on %s", bridge["name"])
	case !want.needs() && filtering:
		if c.othersFilter(ctx, bridge["name"]) {
			break
		}
		if err := c.Do(ctx, http.MethodPatch, "/interface/bridge/"+itemID(bridge[".id"]), map[string]string{"vlan-filtering": "no"}, nil); err != nil {
			return out, err
		}
		did("no VLANs on %s", bridge["name"])
	}
	out.Disconnected = c.disconnect(ctx, base, kick)
	return out, nil
}

/* bridgeOf is the bridge the radios are on, and its cable ports: the
 * ports that are not Wi-Fi and not made by RouterOS itself. */
func (c *Client) bridgeOf(ctx context.Context, base string, masters []Item, wifi map[string]bool) (Item, []string, error) {
	ports, err := c.Items(ctx, "/interface/bridge/port")
	if err != nil {
		return nil, nil, err
	}
	bridges, err := c.Items(ctx, "/interface/bridge")
	if err != nil {
		return nil, nil, err
	}
	name := ""
	for _, m := range masters {
		for _, p := range ports {
			if p["interface"] == m["name"] {
				name = p["bridge"]
			}
		}
		if name == "" {
			name = m["datapath.bridge"]
		}
		if name == "" && m["datapath"] != "" {
			if dps, err := c.Items(ctx, base+"/datapath"); err == nil {
				for _, d := range dps {
					if d["name"] == m["datapath"] {
						name = d["bridge"]
					}
				}
			}
		}
		if name != "" {
			break
		}
	}
	if name == "" && len(bridges) == 1 {
		name = bridges[0]["name"]
	}
	var bridge Item
	for _, b := range bridges {
		if b["name"] == name {
			bridge = b
		}
	}
	if bridge == nil {
		return nil, nil, errors.New("the access point's Wi-Fi is not on a bridge, so the panel cannot carry other networks on it")
	}
	var uplinks []string
	for _, p := range ports {
		if p["bridge"] == name && !p.Bool("dynamic") && !wifi[p["interface"]] && !p.Bool("disabled") {
			uplinks = append(uplinks, p["interface"])
		}
	}
	if len(uplinks) == 0 {
		return nil, nil, errors.New("the access point's bridge has no cable port to carry other networks on")
	}
	sort.Strings(uplinks)
	return bridge, uplinks, nil
}

// sameSet: two RouterOS lists ("ether1,wifi1") with the same members.
func sameSet(a, b string) bool {
	split := func(s string) []string {
		var out []string
		for _, x := range strings.Split(s, ",") {
			if x = strings.TrimSpace(x); x != "" {
				out = append(out, x)
			}
		}
		sort.Strings(out)
		return out
	}
	return strings.Join(split(a), ",") == strings.Join(split(b), ",")
}

func (c *Client) syncVLANs(ctx context.Context, bridge string, uplinks []string, masters []Item, want Networks, did func(string, ...any)) error {
	vlans, err := c.Items(ctx, "/interface/bridge/vlan")
	if err != nil {
		return err
	}
	tagged := append([]string{}, uplinks...)
	for _, m := range masters {
		tagged = append(tagged, m["name"])
	}
	list := strings.Join(tagged, ",")
	have := map[string]Item{}
	for _, v := range vlans {
		if v["comment"] == CommentVLAN && v["bridge"] == bridge {
			have[v["vlan-ids"]] = v
		}
	}
	for _, t := range want.Tags {
		if !want.needs() {
			break
		}
		key := strconv.Itoa(t)
		v, ok := have[key]
		delete(have, key)
		switch {
		case !ok:
			if err := c.Do(ctx, http.MethodPut, "/interface/bridge/vlan", map[string]string{"bridge": bridge, "vlan-ids": key,
				"tagged": list, "comment": CommentVLAN}, nil); err != nil {
				return err
			}
			did("VLAN %d carried", t)
		case !sameSet(v["tagged"], list):
			if err := c.Do(ctx, http.MethodPatch, "/interface/bridge/vlan/"+itemID(v[".id"]), map[string]string{"tagged": list}, nil); err != nil {
				return err
			}
			did("VLAN %d's ports", t)
		}
	}
	for k, v := range have {
		if err := c.Do(ctx, http.MethodPost, "/interface/bridge/vlan/remove", map[string]string{"numbers": v[".id"]}, nil); err != nil {
			return err
		}
		did("VLAN %s no longer carried", k)
	}
	return nil
}

// yes is RouterOS's true, as either spelling.
func yes(s string) bool { return s == "true" || s == "yes" }

func (c *Client) syncGuests(ctx context.Context, base, bridge string, masters, guests []Item, g *Guest, did func(string, ...any)) error {
	byMaster := map[string]Item{}
	for _, it := range guests {
		if _, dup := byMaster[it["master-interface"]]; dup || g == nil {
			if err := c.Do(ctx, http.MethodPost, base+"/remove", map[string]string{"numbers": it[".id"]}, nil); err != nil {
				return err
			}
			did("%s removed", it["name"])
			continue
		}
		byMaster[it["master-interface"]] = it
	}
	if g == nil {
		return nil
	}
	for _, m := range masters {
		vals := map[string]string{
			"configuration.ssid": g.SSID, "configuration.mode": "ap",
			"security.passphrase": g.Passphrase, "security.authentication-types": "wpa2-psk,wpa3-psk",
			"datapath.bridge": bridge, "datapath.vlan-id": strconv.Itoa(g.VLAN), "datapath.client-isolation": "yes",
			"disabled": "no",
		}
		it, ok := byMaster[m["name"]]
		delete(byMaster, m["name"])
		if !ok {
			vals["name"], vals["master-interface"], vals["comment"] = m["name"]+guestSuffix, m["name"], CommentGuest
			if err := c.Do(ctx, http.MethodPut, base, vals, nil); err != nil {
				return err
			}
			did("guest Wi-Fi on %s", m["name"])
			continue
		}
		diff := map[string]string{}
		for k, v := range vals {
			got := it[k]
			if k == "disabled" || k == "datapath.client-isolation" {
				if yes(got) == yes(v) {
					continue
				}
			} else if got == v || k == "security.authentication-types" && sameSet(got, v) {
				continue
			}
			diff[k] = v
		}
		if len(diff) > 0 {
			if err := c.Do(ctx, http.MethodPatch, base+"/"+itemID(it[".id"]), diff, nil); err != nil {
				return err
			}
			did("guest Wi-Fi on %s changed", m["name"])
		}
	}
	// A guest network whose radio is gone.
	for _, it := range byMaster {
		if err := c.Do(ctx, http.MethodPost, base+"/remove", map[string]string{"numbers": it[".id"]}, nil); err != nil {
			return err
		}
		did("%s removed", it["name"])
	}
	return nil
}

/* syncMoves makes the access list's entries the panel keeps match moves,
 * and says whose changed: those to disconnect. The panel's entries go
 * before anyone else's, so its tag is the one a device gets. */
func (c *Client) syncMoves(ctx context.Context, base string, moves map[string]int, did func(string, ...any)) ([]string, error) {
	list, err := c.Items(ctx, base+"/access-list")
	if err != nil {
		return nil, err
	}
	want := map[string]int{}
	for m, v := range moves {
		want[strings.ToUpper(m)] = v
	}
	first := ""
	have := map[string]Item{}
	for _, it := range list {
		if it["comment"] == CommentMove {
			have[strings.ToUpper(it["mac-address"])] = it
		} else if first == "" {
			first = it[".id"]
		}
	}
	var kick []string
	macs := make([]string, 0, len(want))
	for m := range want {
		macs = append(macs, m)
	}
	sort.Strings(macs)
	for _, m := range macs {
		v := strconv.Itoa(want[m])
		it, ok := have[m]
		delete(have, m)
		switch {
		case !ok:
			vals := map[string]string{"mac-address": m, "action": "accept", "vlan-id": v, "comment": CommentMove}
			if first != "" {
				vals["place-before"] = first
			}
			if err := c.Do(ctx, http.MethodPut, base+"/access-list", vals, nil); err != nil {
				return kick, err
			}
		case it["vlan-id"] != v || it["action"] != "accept" || yes(it["disabled"]):
			if err := c.Do(ctx, http.MethodPatch, base+"/access-list/"+itemID(it[".id"]),
				map[string]string{"vlan-id": v, "action": "accept", "disabled": "no"}, nil); err != nil {
				return kick, err
			}
		default:
			continue
		}
		kick = append(kick, m)
		did("%s to VLAN %s", m, v)
	}
	for m, it := range have {
		if err := c.Do(ctx, http.MethodPost, base+"/access-list/remove", map[string]string{"numbers": it[".id"]}, nil); err != nil {
			return kick, err
		}
		kick = append(kick, m)
		did("%s back to the main network", m)
	}
	return kick, nil
}

// disconnect sends the devices named off, to reconnect on their network; how many were on.
func (c *Client) disconnect(ctx context.Context, base string, macs []string) int {
	if len(macs) == 0 {
		return 0
	}
	regs, err := c.Items(ctx, base+"/registration-table")
	if err != nil {
		return 0
	}
	n := 0
	for _, r := range regs {
		for _, m := range macs {
			if strings.EqualFold(r["mac-address"], m) {
				if c.Do(ctx, http.MethodPost, base+"/registration-table/remove", map[string]string{"numbers": r[".id"]}, nil) == nil {
					n++
				}
			}
		}
	}
	return n
}

// othersFilter: someone else's VLANs are on the bridge, so filtering stays as they left it.
func (c *Client) othersFilter(ctx context.Context, bridge string) bool {
	vlans, err := c.Items(ctx, "/interface/bridge/vlan")
	if err != nil {
		return true
	}
	for _, v := range vlans {
		if v["bridge"] == bridge && v["comment"] != CommentVLAN && !v.Bool("dynamic") {
			return true
		}
	}
	return false
}

/* Arm leaves on the AP a task that turns the bridge's VLAN filtering off
 * after the wait, once, and removes itself: by the AP's own clock, so it
 * runs whether or not the panel can reach it. */
func (c *Client) Arm(ctx context.Context, bridge string, wait time.Duration) error {
	clock, err := c.One(ctx, "/system/clock")
	if err != nil {
		return err
	}
	date, tm, err := afterClock(clock["date"], clock["time"], wait)
	if err != nil {
		return err
	}
	if err := c.Disarm(ctx); err != nil {
		return err
	}
	script := fmt.Sprintf(`/interface bridge set [find name=%q] vlan-filtering=no; /system scheduler remove [find name=%q]`, bridge, UndoTask)
	return c.Do(ctx, http.MethodPut, "/system/scheduler", map[string]string{"name": UndoTask, "start-date": date, "start-time": tm,
		"interval": "0s", "on-event": script, "comment": "the panel's undo: removed once the panel is back"}, nil)
}

// Disarm removes the undo task, if there is one.
func (c *Client) Disarm(ctx context.Context) error {
	tasks, err := c.Items(ctx, "/system/scheduler")
	if err != nil {
		return err
	}
	for _, t := range tasks {
		if t["name"] == UndoTask {
			if err := c.Do(ctx, http.MethodPost, "/system/scheduler/remove", map[string]string{"numbers": t[".id"]}, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

var months = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}

/* afterClock is the AP's clock ("2026-12-02" from RouterOS 7.10, before
 * that "dec/02/2026"; "14:03:05") plus wait, written as it writes them. */
func afterClock(date, tm string, wait time.Duration) (string, string, error) {
	var t time.Time
	var err error
	old := strings.Contains(date, "/")
	if old {
		parts := strings.Split(strings.ToLower(date), "/")
		if len(parts) != 3 {
			return "", "", fmt.Errorf("the access point's date %q could not be read", date)
		}
		m := 0
		for i, x := range months {
			if x == parts[0] {
				m = i + 1
			}
		}
		t, err = time.Parse("2006-1-02 15:04:05", parts[2]+"-"+strconv.Itoa(m)+"-"+parts[1]+" "+tm)
	} else {
		t, err = time.Parse("2006-01-02 15:04:05", date+" "+tm)
	}
	if err != nil {
		return "", "", fmt.Errorf("the access point's clock %q %q could not be read", date, tm)
	}
	t = t.Add(wait)
	if old {
		return fmt.Sprintf("%s/%02d/%d", months[t.Month()-1], t.Day(), t.Year()), t.Format("15:04:05"), nil
	}
	return t.Format("2006-01-02"), t.Format("15:04:05"), nil
}
