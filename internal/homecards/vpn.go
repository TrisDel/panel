package homecards

import (
	"sort"
	"time"

	"panel/internal/cards"
)

/* VPNActive is how recently a peer must have been heard from to count as
 * active: one rekey plus slack, the same window the VPN page uses.
 * "Connected" is not a thing WireGuard knows -- there is no session, and a
 * peer that has gone away is as silent as one with nothing to say. */
const VPNActive = 3 * time.Minute

/* VPN is the vpn module's card: "2 of 3 devices active now", which way the
 * tunnel runs, and whether it is up. model and state are the broker's
 * answers (vpn.conf.model's "model", vpn.state), as the VPN page reads
 * them; problem is set when they could not be had. */
func VPN(model, state map[string]any, problem string, now time.Time) cards.Card {
	c := cards.Card{Type: cards.TypeNumber, Level: cards.LevelGood}
	n := &cards.Number{}
	c.Number = n
	if problem != "" || model == nil {
		/* No tunnel is the ordinary state, not a fault -- and not something
		 * for the status line to report. */
		n.Caption = "no tunnel set up"
		if problem != "" {
			n.Caption = "not reporting"
		}
		n.Figures = []cards.Figure{{Label: "Direction", Value: "-"}, {Label: "Tunnel", Value: "-"}}
		return c
	}
	up, _ := state["up"].(bool)
	live := map[string]string{}
	if iface, ok := state["interface"].(map[string]any); ok {
		for _, p := range asList(iface["peers"]) {
			k, _ := p["public_key"].(string)
			h, _ := p["last_handshake"].(string)
			live[k] = h
		}
	}
	peers := asList(model["peers"])
	active := 0
	for _, p := range peers {
		k, _ := p["public_key"].(string)
		if at, err := time.Parse(time.RFC3339, live[k]); err == nil && now.Sub(at) < VPNActive {
			active++
		}
	}
	n.Value = cards.F(float64(active))
	n.Unit = " of " + cards.Count(int64(len(peers)))
	n.Caption = "devices active now"
	if len(peers) == 1 {
		n.Caption = "device active now"
	}
	// Serving and dialling out are different things, and the card should
	// not make somebody open the page to find out which.
	dir := "outbound"
	if lp, ok := model["listen_port"].(float64); ok && lp > 0 {
		dir = "inbound"
	}
	tunnel := "down"
	c.Pill = &cards.Pill{Text: "Down"}
	if up {
		tunnel = "up"
		c.Pill = &cards.Pill{Text: "Up", Good: true}
	}
	n.Figures = []cards.Figure{{Label: "Direction", Value: dir}, {Label: "Tunnel", Value: tunnel}}
	/* A tunnel configured and not running is worth the status line saying
	 * so: somebody relying on it to get home would otherwise find out by
	 * failing to get home. */
	if !up {
		c.Level, c.Msg = cards.LevelBad, "the VPN tunnel is not running"
	}
	return c
}

func asList(v any) []map[string]any {
	raw, _ := v.([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, x := range raw {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

/* VPNGone is how long a device on the tunnel must have been silent to be
 * said to have left it (1.100.0). Longer than VPNActive on purpose: a
 * phone with little to say re-handshakes every two minutes or so, and
 * drifts either side of three; one threshold would have it arrive and
 * leave all day. */
const VPNGone = 5 * time.Minute

// VPNPeer is a configured device, as last heard from.
type VPNPeer struct {
	Name string
	// Age since it was last heard from; negative for never.
	Age time.Duration
}

/* VPNPeers is the tunnel now: whether it is up, and each configured
 * device with how long ago it was heard from. */
func VPNPeers(model, state map[string]any, now time.Time) (up bool, peers map[string]VPNPeer) {
	peers = map[string]VPNPeer{}
	up, _ = state["up"].(bool)
	live := map[string]string{}
	if iface, ok := state["interface"].(map[string]any); ok {
		for _, p := range asList(iface["peers"]) {
			k, _ := p["public_key"].(string)
			h, _ := p["last_handshake"].(string)
			live[k] = h
		}
	}
	for _, p := range asList(model["peers"]) {
		k, _ := p["public_key"].(string)
		if k == "" {
			continue
		}
		name, _ := p["name"].(string)
		if name == "" {
			name = "a device"
			if len(k) >= 8 {
				name = "the device with key " + k[:8] + "…"
			}
		}
		age := time.Duration(-1)
		if at, err := time.Parse(time.RFC3339, live[k]); err == nil {
			age = now.Sub(at)
		}
		peers[k] = VPNPeer{Name: name, Age: age}
	}
	return up, peers
}

/* VPNOn is who is on the tunnel, given who was: a device joins when heard
 * from within VPNActive, and leaves when silent for VPNGone -- or when it
 * is no longer configured, or the tunnel is down. */
func VPNOn(was map[string]string, up bool, peers map[string]VPNPeer) map[string]string {
	now := map[string]string{}
	if !up {
		return now
	}
	for k, p := range peers {
		heard := p.Age >= 0
		switch {
		case heard && p.Age < VPNActive:
			now[k] = p.Name
		case was[k] != "" && heard && p.Age < VPNGone:
			now[k] = p.Name
		}
	}
	return now
}

// VPNMoment is one line of what changed on the tunnel.
type VPNMoment struct{ Level, Text string }

/* VPNChanges is what differs between two readings, as lines: the tunnel
 * going down or coming up, and each device connecting or dropping off.
 * Dropping off is ordinary -- a phone asleep says nothing for three
 * minutes -- so it is not a warning. */
func VPNChanges(wasUp bool, was map[string]string, up bool, now map[string]string) []VPNMoment {
	var out []VPNMoment
	if wasUp != up {
		if up {
			out = append(out, VPNMoment{"good", "The VPN tunnel is up"})
		} else {
			out = append(out, VPNMoment{"bad", "The VPN tunnel went down"})
		}
	}
	keys := make([]string, 0, len(now)+len(was))
	for k := range now {
		keys = append(keys, k)
	}
	for k := range was {
		if _, ok := now[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		n, isNow := now[k]
		o, wasThere := was[k]
		switch {
		case isNow && !wasThere:
			out = append(out, VPNMoment{"good", n + " connected over the VPN"})
		case wasThere && !isNow:
			out = append(out, VPNMoment{"good", o + " is no longer on the VPN"})
		}
	}
	return out
}

// VPNTunnel is one tunnel, as vpn.tunnels and the module give it (1.211.0).
type VPNTunnel struct {
	Tunnel  string `json:"tunnel"`
	First   bool   `json:"first"`
	Label   string `json:"label"`
	Up      bool   `json:"up"`
	Devices int    `json:"devices"`
	DialsIn bool   `json:"dials_in"`
	Peers   int    `json:"peers"`
}

/* VPNTunnels is the card when there is more than one tunnel (1.211.0):
 * how many are up, and the devices they carry between them. One down is
 * the status line's, as one tunnel down always was. */
func VPNTunnels(ts []VPNTunnel) cards.Card {
	c := cards.Card{Type: cards.TypeNumber, Level: cards.LevelGood}
	n := &cards.Number{}
	c.Number = n
	up, devices := 0, 0
	var down []string
	for _, t := range ts {
		devices += t.Devices
		if t.Up {
			up++
		} else {
			down = append(down, t.Label)
		}
	}
	n.Value = cards.F(float64(up))
	n.Unit = " of " + cards.Count(int64(len(ts)))
	n.Caption = "tunnels up"
	dev := cards.Count(int64(devices))
	n.Figures = []cards.Figure{{Label: "Devices over them", Value: dev}, {Label: "Tunnels", Value: cards.Count(int64(len(ts)))}}
	c.Pill = &cards.Pill{Text: "Up", Good: true}
	if len(down) > 0 {
		c.Pill = &cards.Pill{Text: "Down"}
		c.Level = cards.LevelBad
		if len(down) == 1 {
			c.Msg = "the VPN tunnel " + down[0] + " is not running"
		} else {
			c.Msg = cards.Count(int64(len(down))) + " VPN tunnels are not running"
		}
	}
	return c
}

/* VPNTunnelChanges is a tunnel after the first coming up or going down,
 * by name, as lines (1.211.0); the first's are VPNChanges'. */
func VPNTunnelChanges(was, now map[string]bool, labels map[string]string) []VPNMoment {
	keys := make([]string, 0, len(now))
	for k := range now {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []VPNMoment
	for _, k := range keys {
		w, seen := was[k]
		if !seen || w == now[k] {
			continue
		}
		if now[k] {
			out = append(out, VPNMoment{"good", "The VPN tunnel " + labels[k] + " is up"})
		} else {
			out = append(out, VPNMoment{"bad", "The VPN tunnel " + labels[k] + " went down"})
		}
	}
	return out
}
