package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"strings"

	"panel/internal/broker/proto"
	"panel/internal/mikrotik"
)

/* A new access point, found and set up (1.218.0).
 *
 * The operator's wAP ax, 2 December 2026: Quick Set has no bridge mode, a
 * MikroTik out of the box is a router whose firewall keeps the panel out,
 * and reset to CAP mode the panel reached it but its Wi-Fi stayed off,
 * waiting for a controller ("no connection to CAPsMAN"). He typed the
 * rest into its terminal. Now the panel does that:
 *
 *   - found: the module reads the panel's leases for MikroTiks (by their
 *     hardware address or the name they give, "MikroTik" out of a reset)
 *     and asks with ap.list's "seen"; those not looked after already, and
 *     not put off with "Not now" (ap.dismiss), come back as "found". A
 *     MikroTik gone from the leases forgets its "Not now".
 *   - offer: what "the same as your Wi-Fi" would be: the panel's own
 *     Wi-Fi, when it has one; else another MikroTik's it looks after.
 *   - ap.add with "setup": Bootstrap as before with the sticker password,
 *     then mikrotik.TakeOver -- CAP mode off, its radios back, the name,
 *     password and country, 5 GHz at most 80 MHz wide, its name -- and its
 *     address kept on the DHCP page. Each step said, done or not.
 *   - ap.takeover: an AP the panel looks after that is stuck in CAP mode
 *     gets its Wi-Fi back, nothing else changed ("Turn its Wi-Fi on"). */

// apSeen is a MikroTik in the panel's leases.
type apSeen struct {
	MAC      string `json:"mac"`
	Address  string `json:"address"`
	Hostname string `json:"hostname,omitempty"`
}

type apListArgs struct {
	Fresh bool      `json:"fresh"`
	Seen  *[]apSeen `json:"seen,omitempty"`
}

// apOffer is the Wi-Fi a new AP would copy: never its password here.
type apOffer struct {
	SSID string `json:"ssid"`
	// From is "panel" for the panel's own Wi-Fi, else the access point's name.
	From    string `json:"from"`
	Country string `json:"country,omitempty"`
}

// apSetup is "Set it up": its name, and its Wi-Fi -- copied (Same) or its own.
type apSetup struct {
	Name       string `json:"name"`
	Same       bool   `json:"same"`
	SSID       string `json:"ssid,omitempty"`
	Passphrase string `json:"passphrase,omitempty"`
}

func (a apSetup) check() error {
	if !plainText(a.Name, 40) {
		return errors.New("its name is up to 40 characters")
	}
	if a.Same {
		return nil
	}
	for _, x := range []mikrotik.Setting{{Key: mikrotik.KeySSID, Value: a.SSID}, {Key: mikrotik.KeyPassphrase, Value: a.Passphrase}} {
		if err := x.Check(); err != nil {
			return err
		}
	}
	return nil
}

func macOK(s string) bool {
	hw, err := net.ParseMAC(s)
	return err == nil && len(hw) == 6
}

// apHostOf is the address part of an AP's address as kept: "192.168.1.2", "192.168.1.2:8443", "[fe80::1]:443".
func apHostOf(addr string) string {
	if ap, err := netip.ParseAddrPort(addr); err == nil {
		return ap.Addr().String()
	}
	return addr
}

/* found is the MikroTiks seen that the panel does not look after and was
 * not told "Not now" about; a "Not now" for one no longer seen is let go. */
func (s *apStore) found(seen []apSeen) []apSeen {
	s.mu.Lock()
	defer s.mu.Unlock()
	known := map[string]bool{}
	for _, r := range s.file.APs {
		known[apHostOf(r.Addr)] = true
	}
	present := map[string]bool{}
	for _, x := range seen {
		present[strings.ToLower(x.MAC)] = true
	}
	kept := s.file.Dismissed[:0:0]
	for _, m := range s.file.Dismissed {
		if present[m] {
			kept = append(kept, m)
		}
	}
	if len(kept) != len(s.file.Dismissed) {
		s.file.Dismissed = kept
		if err := s.saveLocked(); err != nil {
			s.logf("could not write down the MikroTiks put off: %v", err)
		}
	}
	dismissed := map[string]bool{}
	for _, m := range s.file.Dismissed {
		dismissed[m] = true
	}
	out := []apSeen{}
	for _, x := range seen {
		mac := strings.ToLower(x.MAC)
		a, err := netip.ParseAddr(x.Address)
		if !macOK(mac) || err != nil || known[a.String()] || dismissed[mac] {
			continue
		}
		host := x.Hostname
		if !plainText(host, 64) {
			host = ""
		}
		out = append(out, apSeen{MAC: mac, Address: a.String(), Hostname: host})
	}
	return out
}

/* source is the Wi-Fi a new AP copies: the panel's own, else the first
 * network of an AP the panel looks after. Country is RouterOS's name. */
func (s *apStore) source(aps []apView) (ssid, pass, country, from string, ok bool) {
	if s.cfg.MainWiFi != nil {
		if ssid, pass, code, ok := s.cfg.MainWiFi(); ok {
			return ssid, pass, mikrotik.CountryName(code), "panel", true
		}
	}
	for _, v := range aps {
		if !v.Online || v.ReadOnly {
			continue
		}
		for _, r := range v.Radios {
			if r.Mode == "ap" && r.Master == "" && r.SSID != "" && len(r.Passphrase) >= 8 {
				name := v.Name
				if name == "" {
					name = v.Addr
				}
				return r.SSID, r.Passphrase, r.Country, name, true
			}
		}
	}
	return "", "", "", "", false
}

func (s *apStore) offer(aps []apView) *apOffer {
	ssid, _, country, from, ok := s.source(aps)
	if !ok {
		return nil
	}
	return &apOffer{SSID: ssid, From: from, Country: country}
}

// plan is what TakeOver sets for "Set it up".
func (s *apStore) plan(ctx context.Context, st apSetup) (mikrotik.Plan, error) {
	p := mikrotik.Plan{Identity: strings.TrimSpace(st.Name), Width: mikrotik.MaxWidth80}
	ssid, pass, country, _, ok := s.source(s.list(ctx, false))
	if st.Same {
		if !ok {
			return p, errors.New("there is no Wi-Fi here to copy: give it a name and a password of its own")
		}
		p.SSID, p.Passphrase = ssid, pass
	} else {
		p.SSID, p.Passphrase = st.SSID, st.Passphrase
	}
	p.Country = country
	return p, nil
}

/* takeOver sets a new AP up after Bootstrap: its Wi-Fi, then its address
 * kept. The first step is Bootstrap's, done already. */
func (s *apStore) takeOver(ctx context.Context, rec apRecord, plan mikrotik.Plan, addr netip.Addr, mac string) []mikrotik.Step {
	steps := []mikrotik.Step{{Title: "Logged in with the sticker password", OK: true,
		Detail: "The panel made its own login there, and forgot the sticker password."}}
	c := s.client(rec)
	defer c.Close()
	got, err := c.TakeOver(ctx, plan)
	if err != nil {
		why := err.Error()
		if !errors.Is(err, mikrotik.ErrOldWireless) {
			why = problemWords(err)
		}
		steps = append(steps, mikrotik.Step{Title: "Its Wi-Fi", Problem: why})
	}
	steps = append(steps, got...)
	if mac != "" && s.cfg.Reserve != nil {
		if err := s.cfg.Reserve(mac, addr.String()); err != nil {
			steps = append(steps, mikrotik.Step{Title: "Kept its address", Problem: "Not kept: " + err.Error() +
				". If its address changes the panel loses it: keep " + addr.String() + " for it on the DHCP page."})
		} else {
			steps = append(steps, mikrotik.Step{Title: "Kept its address", OK: true, Detail: addr.String() + ", always the same now."})
		}
	}
	return steps
}

func (s *apStore) registerSetup(reg *Registry, needs []UnveilPath) {
	reg.Add(&Verb{
		Name: "ap.dismiss", Module: "ap",
		Summary: "Not now: a new MikroTik found on the network is not offered to be set up until it is gone and back.",
		Mutates: true,
		Needs:   needs,
		Validate: func(args json.RawMessage) error {
			var a struct {
				MAC string `json:"mac"`
			}
			if json.Unmarshal(args, &a) != nil || !macOK(a.MAC) {
				return proto.Errorf(proto.CodeBadArgs, "which MikroTik? (its hardware address)")
			}
			return nil
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a struct {
				MAC string `json:"mac"`
			}
			json.Unmarshal(req.Args, &a)
			mac := strings.ToLower(a.MAC)
			s.mu.Lock()
			defer s.mu.Unlock()
			for _, m := range s.file.Dismissed {
				if m == mac {
					return map[string]any{"ok": true}, nil
				}
			}
			if len(s.file.Dismissed) >= 64 {
				s.file.Dismissed = s.file.Dismissed[1:]
			}
			s.file.Dismissed = append(s.file.Dismissed, mac)
			if err := s.saveLocked(); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true}, nil
		},
	})

	reg.Add(&Verb{
		Name: "ap.takeover", Module: "ap",
		Summary: "Switch an access point's Wi-Fi on when it waits for a central controller (CAP mode): its networks are given back to it, nothing else changed.",
		Mutates: true,
		Needs:   needs,
		Validate: func(args json.RawMessage) error {
			var a struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(args, &a) != nil || !apIDOK(a.ID) {
				return proto.Errorf(proto.CodeBadArgs, "which access point?")
			}
			return nil
		},
		Detail: func(args json.RawMessage) string {
			var a struct {
				ID string `json:"id"`
			}
			json.Unmarshal(args, &a)
			if r, ok := s.lookup(a.ID); ok {
				return "the access point at " + r.Addr
			}
			return ""
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a struct {
				ID string `json:"id"`
			}
			json.Unmarshal(req.Args, &a)
			s.changing.Lock()
			defer s.changing.Unlock()
			s.mu.Lock()
			r, ok := s.find(a.ID)
			busy := s.pending != nil && s.pending.AP == a.ID
			s.mu.Unlock()
			if !ok {
				return nil, proto.Errorf(proto.CodeFailed, "no such access point")
			}
			if busy {
				return nil, proto.Errorf(proto.CodeFailed, "a change to this access point is waiting to be kept or undone")
			}
			c := s.client(r)
			defer c.Close()
			tctx, cancel := context.WithTimeout(ctx, s.cfg.SetupTimeout)
			defer cancel()
			steps, err := c.TakeOver(tctx, mikrotik.Plan{})
			s.forgetReading(r.ID)
			if err != nil {
				why := err.Error()
				if !errors.Is(err, mikrotik.ErrOldWireless) {
					why = problemWords(err)
				}
				return map[string]any{"ok": false, "problem": why}, nil
			}
			for _, st := range steps {
				if !st.OK {
					return map[string]any{"ok": false, "problem": st.Problem, "steps": steps}, nil
				}
			}
			return map[string]any{"ok": true, "steps": steps}, nil
		},
	})
}
