package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/dnsmasqleases"
)

/* Devices not blocked (1.201.0; the operator: "is there an option to
 * enable the adblocking only for certain devices?", and his choice: on for
 * everyone, a device let through). Kept by hardware address beside the
 * DHCP settings; Unbound knows a device by the address it asks from, so
 * each is looked up in the leases (and the reservations) at every look,
 * and a device given a new address is followed. */

// adblockExempt is one device let through, as kept.
type adblockExempt struct {
	MAC string    `json:"mac"`
	By  string    `json:"by,omitempty"`
	At  time.Time `json:"at"`
}

func (r *Resolver) exemptPath() string { return filepath.Join(r.cfg.StateDir, "adblock-exempt.json") }

// Exempt is the devices let through.
func (r *Resolver) Exempt() []adblockExempt {
	var out []adblockExempt
	if b, err := os.ReadFile(r.exemptPath()); err == nil {
		json.Unmarshal(b, &out)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].MAC < out[j].MAC })
	return out
}

// SetExempt lets a device through (on) or blocks it again.
func (r *Resolver) SetExempt(mac string, on bool, by string) error {
	mac = strings.ToLower(mac)
	if !pauseMACRE.MatchString(mac) {
		return fmt.Errorf("that is not a device's hardware address")
	}
	list := r.Exempt()
	keep := list[:0:0]
	for _, e := range list {
		if e.MAC != mac {
			keep = append(keep, e)
		}
	}
	if on {
		keep = append(keep, adblockExempt{MAC: mac, By: by, At: r.cfg.Now().UTC()})
	}
	b, _ := json.Marshal(keep)
	if err := installFile(r.exemptPath(), b, 0o600); err != nil {
		return err
	}
	r.Kick()
	return nil
}

/* exemptAddrs are the addresses the devices let through ask from now: each
 * one's IPv4 leases, and its reservation. */
func (r *Resolver) exemptAddrs() []netip.Addr {
	list := r.Exempt()
	if len(list) == 0 {
		return nil
	}
	want := map[string]bool{}
	for _, e := range list {
		want[e.MAC] = true
	}
	seen := map[netip.Addr]bool{}
	for _, f := range r.cfg.LeaseFiles {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, l := range dnsmasqleases.Parse(string(b)) {
			if a, err := netip.ParseAddr(l.Address); err == nil && a.Is4() && want[strings.ToLower(l.MAC)] {
				seen[a] = true
			}
		}
	}
	if m, err := r.cfg.Model(); err == nil {
		for _, s := range m.StaticLeases {
			if a, err := netip.ParseAddr(s.Address); err == nil && want[strings.ToLower(s.MAC)] {
				seen[a] = true
			}
		}
	}
	out := make([]netip.Addr, 0, len(seen))
	for a := range seen {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Less(out[j]) })
	return out
}

/* RegisterAdblockVerbs adds core.adblock.state and core.adblock.set: the
 * web tier's (CoreOnly), which decides who may. */
func RegisterAdblockVerbs(reg *Registry, r *Resolver) {
	reg.Add(&Verb{
		Name: "core.adblock.state", Module: "core", CoreOnly: true, HighVolume: true,
		Summary:  "Whether blocking can be set per device here, and the devices let through.",
		Validate: osNoArgs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			out := map[string]any{"available": BehindUnbound(), "exempt": r.Exempt()}
			if !BehindUnbound() {
				out["why"] = "blocking per device needs Unbound answering DNS on this router"
			}
			return out, nil
		},
	})
	reg.Add(&Verb{
		Name: "core.adblock.set", Module: "core", CoreOnly: true, Mutates: true,
		Summary: "Let a device through the blocklists, or block it again.",
		Validate: func(args json.RawMessage) error {
			_, err := adblockArgs(args)
			return err
		},
		Detail: func(args json.RawMessage) string {
			a, _ := adblockArgs(args)
			if *a.On {
				return "let " + a.MAC + " through the blocklists"
			}
			return "blocked ads and trackers for " + a.MAC + " again"
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := adblockArgs(req.Args)
			if err != nil {
				return nil, err
			}
			if !BehindUnbound() {
				return map[string]any{"ok": false, "problem": "blocking per device needs Unbound answering DNS on this router"}, nil
			}
			if err := r.SetExempt(a.MAC, *a.On, req.Actor.User); err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	})
}

type adblockSet struct {
	MAC string `json:"mac"`
	On  *bool  `json:"on"`
}

func adblockArgs(args json.RawMessage) (adblockSet, error) {
	var a adblockSet
	if err := json.Unmarshal(args, &a); err != nil || a.On == nil || !pauseMACRE.MatchString(strings.ToLower(a.MAC)) {
		return a, proto.Errorf(proto.CodeBadArgs, "args are a device's mac, and on: true or false")
	}
	a.MAC = strings.ToLower(a.MAC)
	return a, nil
}
