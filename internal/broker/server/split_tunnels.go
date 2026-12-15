package server

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"panel/internal/nftsplit"
)

/* Several tunnels dialing out, each with its own devices (1.211.0).
 *
 * The operator: "I want to be able to add multiple vpns." Each tunnel
 * keeps what split tunnelling always was -- a list of devices, marked in
 * an nftables table of its own, and a rule sending that mark to a routing
 * table whose default is the tunnel -- in a slot of its own
 * (nftsplit.Slot): the first tunnel's slot 0 is what it always was, so
 * nothing about it moves; wg1 has slot 1, mark 0x5d18, table 23896.
 *
 * What the tunnels share is decided here:
 *
 *   - a device is on one tunnel at a time: choosing it for one takes it
 *     off any other (vpn.split.set says which, as "moved");
 *   - this appliance, the same;
 *   - every tunnel's far end is kept off every tunnel -- in each marking
 *     table's output chain and each routing table -- or this appliance,
 *     sent over one tunnel, would send another tunnel's own packets into
 *     it;
 *   - reverse-path filtering is loose while any tunnel carries devices,
 *     and strict again only when none does. */

// SplitTunnel is a tunnel after the first, for SplitConfig.Extra.
type SplitTunnel struct {
	Iface      string
	WGConfPath string
}

// splitTunnels is every tunnel's split tunnelling, and what they share.
type splitTunnels struct {
	mu      sync.Mutex
	tunnels []SplitConfig // the first, then Extra, each with its slot
	live    map[string]bool
}

/* newSplitTunnels makes each tunnel's own SplitConfig from cfg: the first is
 * cfg itself; the others take their interface, file and slot, and keep
 * their saved choice in a directory of their own under StateDir. */
func newSplitTunnels(cfg SplitConfig) *splitTunnels {
	set := &splitTunnels{live: map[string]bool{}}
	first := cfg
	first.slot = 0
	first.set = set
	set.tunnels = append(set.tunnels, first)
	for i, x := range cfg.Extra {
		if i+1 >= nftsplit.MaxSlots || x.Iface == "" {
			break
		}
		t := cfg
		t.TunnelIface = x.Iface
		t.WGConfPath = x.WGConfPath
		t.StateDir = filepath.Join(cfg.StateDir, x.Iface)
		t.slot = nftsplit.Slot(i + 1)
		t.set = set
		t.Extra = nil
		iface := x.Iface
		t.Apply = nil
		if cfg.ApplyFor != nil {
			t.Apply = func(ctx context.Context, body string) error { return cfg.ApplyFor(ctx, iface, body) }
		}
		set.tunnels = append(set.tunnels, t)
	}
	return set
}

// pick is the tunnel a request names, the first when it names none.
func (s *splitTunnels) pick(name string) (SplitConfig, bool) {
	if name == "" {
		return s.tunnels[0], true
	}
	for _, t := range s.tunnels {
		if t.TunnelIface == name {
			return t, true
		}
	}
	return SplitConfig{}, false
}

/* endpoints is every tunnel's far ends together, kept off whichever
 * tunnel this appliance is sent over. */
func (s *splitTunnels) endpoints() []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range s.tunnels {
		for _, ep := range t.Endpoints() {
			if !seen[ep] {
				seen[ep] = true
				out = append(out, ep)
			}
		}
	}
	sort.Strings(out)
	return out
}

/* relax records whether iface's split is applied, and sets reverse-path
 * filtering for all of them: loose while any is, strict when none is. */
func (s *splitTunnels) relax(iface string, on bool) error {
	s.mu.Lock()
	s.live[iface] = on
	var active []string
	for _, t := range s.tunnels {
		if s.live[t.TunnelIface] {
			active = append(active, t.TunnelIface)
		}
	}
	s.mu.Unlock()
	if len(active) == 0 {
		return relaxReversePathFilter(iface, false)
	}
	var err error
	for _, a := range active {
		if e := relaxReversePathFilter(a, true); e != nil && err == nil {
			err = e
		}
	}
	if !on {
		// Its own back to strict; `all` stays loose for the others.
		setRPFilter(iface, "1")
	}
	writeRPConf(active)
	return err
}

/* takeFrom makes the other tunnels give up what tunnel `to` now has: its
 * devices, and this appliance when `to` has it. What each gave up, by
 * tunnel, for saying so. Applied and saved for each that changed. */
func (s *splitTunnels) takeFrom(ctx context.Context, to string, m splitModel) (moved []map[string]any, problems []string) {
	if !m.Enabled {
		return nil, nil
	}
	mine := map[string]bool{}
	for _, a := range m.Addresses {
		mine[strings.TrimSpace(a)] = true
	}
	for _, t := range s.tunnels {
		if t.TunnelIface == to {
			continue
		}
		o := loadSplit(t.StateDir)
		var kept, gone []string
		for _, a := range o.Addresses {
			if mine[strings.TrimSpace(a)] {
				gone = append(gone, a)
			} else {
				kept = append(kept, a)
			}
		}
		router := m.Router && o.Router
		if len(gone) == 0 && !router {
			continue
		}
		o.Addresses = kept
		if router {
			o.Router = false
		}
		/* Applied only while the VPN is on: off, the choice waits, and
		 * enabling applies what is saved. The tunnel's routing is not
		 * handed back to wg-quick: a tunnel that has lost its last device
		 * carries nothing, rather than suddenly everything. */
		if t.Gate.Enabled("vpn") {
			if err := applySplit(ctx, t, o); err != nil {
				problems = append(problems, t.TunnelIface+": "+err.Error())
				continue
			}
		}
		if err := saveSplit(t.StateDir, o); err != nil {
			problems = append(problems, t.TunnelIface+": "+err.Error())
			continue
		}
		moved = append(moved, map[string]any{"tunnel": t.TunnelIface, "addresses": gone, "router": router})
	}
	return moved, problems
}

/* others is what the other tunnels carry, for the page's list: which
 * device is on which tunnel. */
func (s *splitTunnels) others(except string) map[string]any {
	out := map[string]any{}
	for _, t := range s.tunnels {
		if t.TunnelIface == except {
			continue
		}
		o := loadSplit(t.StateDir)
		if !o.Enabled || (len(o.Addresses) == 0 && !o.Router) {
			continue
		}
		out[t.TunnelIface] = map[string]any{"addresses": o.Addresses, "router": o.Router}
	}
	return out
}
