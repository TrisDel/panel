package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/httpx"
)

/* Forgetting a device that is gone (1.224.0). The operator, 2 December
 * 2026: "Sometimes I want to remove or reassign a device that is offline,
 * or just see when was the last time it was online." Agreed from the
 * mockup: everything the panel keeps about it goes -- when it was seen,
 * its name, whose it is, where it belongs, its rules and rooms, and in
 * the broker its pause, its no-internet, its ad-blocking exception, its
 * priority, its exceptions on Isolated and its reserved address ("1.
 * Yes") -- and its data use stays in the totals ("2. Yes"). If it comes
 * back, it is New.
 *
 * Only for a device away: one online now would be seen again within
 * seconds, and its name and owner gone from under the family.
 *
 * The broker's parts go first, each through its own verb (each applies
 * its own change). A part the router does not do here (no firewall, no
 * DHCP) is skipped. The first that fails stops it before anything in the
 * store is forgotten, so trying again finishes it. */

// forgetAway is how long a device must have been away to be forgotten.
const forgetAway = 5 * time.Minute

func (s *Server) handleForgetDevice(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MAC string `json:"mac"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	mac := strings.ToLower(strings.TrimSpace(req.MAC))
	if !pauseMACRE.MatchString(mac) {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "That is not a device's hardware address."})
		return
	}
	ctx := r.Context()
	seen, err := s.cfg.Store.DeviceSeenByMAC(ctx)
	if err != nil {
		httpx.JSON(w, http.StatusInternalServerError, map[string]any{"error": "the record of devices could not be read"})
		return
	}
	if d, ok := seen[mac]; ok && time.Since(d.LastSeen) < forgetAway {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false,
			"problem": "It’s online, or was a moment ago. Forget it once it has been away for a few minutes."})
		return
	}
	if p := s.forgetInBroker(ctx, mac, s.actorOf(r)); p != "" {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": p})
		return
	}
	had, err := s.cfg.Store.ForgetDevice(ctx, mac)
	if err != nil {
		httpx.JSON(w, http.StatusInternalServerError, map[string]any{"error": "the device could not be forgotten"})
		return
	}
	out := map[string]any{"ok": true, "forgotten": had}
	// The access points stop moving it (1.223.0).
	if p := s.apMoves(ctx, s.actorOf(r)); p != "" {
		out["problem"] = "Forgotten, but " + p
	}
	s.cfg.Logger.Printf("device %s forgotten by %s", mac, s.actorOf(r).User)
	s.nudgeHome("core/clients")
	httpx.JSON(w, http.StatusOK, out)
}

// skipped: the router does not do this here, so there is nothing of the device's to clear.
func skipped(err error) bool {
	var e *proto.Error
	return errors.As(err, &e) && (e.Code == proto.CodeNotEnabled || e.Code == proto.CodeNoVerb || e.Code == proto.CodeDenied)
}

/* forgetInBroker clears what the broker keeps of mac; "" when done, else
 * what stopped it, in words. */
func (s *Server) forgetInBroker(ctx context.Context, mac string, actor proto.Actor) string {
	if s.cfg.Broker == nil {
		return ""
	}
	type result struct {
		OK      *bool  `json:"ok"`
		Problem string `json:"problem"`
	}
	call := func(verb string, args map[string]any) string {
		var out result
		if err := s.cfg.Broker.Call(ctx, verb, args, actor, &out); err != nil {
			if skipped(err) {
				return ""
			}
			return brokerProblem(err)
		}
		if out.OK != nil && !*out.OK && out.Problem != "" {
			return out.Problem
		}
		return ""
	}

	// Its pause: nothing when there is none.
	var pause struct {
		Pauses []struct {
			MAC string `json:"mac"`
		} `json:"paused"`
	}
	if err := s.cfg.Broker.Call(ctx, "core.pause.state", map[string]any{}, actor, &pause); err == nil {
		for _, p := range pause.Pauses {
			if strings.EqualFold(p.MAC, mac) {
				if msg := call("core.pause.clear", map[string]any{"mac": mac}); msg != "" {
					return "Its pause could not be taken off: " + msg
				}
			}
		}
	}
	// No internet, and its exceptions on Isolated: firewall changes, so only those there are.
	var off struct {
		Offline []struct {
			MAC string `json:"mac"`
		} `json:"offline"`
		Allow []struct {
			MAC string `json:"mac"`
			To  string `json:"to"`
		} `json:"allow"`
	}
	if err := s.cfg.Broker.Call(ctx, "core.offline.state", map[string]any{}, actor, &off); err == nil {
		for _, o := range off.Offline {
			if strings.EqualFold(o.MAC, mac) {
				if msg := call("core.offline.set", map[string]any{"mac": mac, "off": false}); msg != "" {
					return "Its internet could not be given back: " + msg
				}
			}
		}
		for _, a := range off.Allow {
			if strings.EqualFold(a.MAC, mac) {
				if msg := call("core.networks.allow", map[string]any{"mac": mac, "to": a.To, "on": false}); msg != "" {
					return "What it may reach at home could not be taken off: " + msg
				}
			}
		}
	}
	// Ads let through.
	var ab struct {
		Exempt []struct {
			MAC string `json:"mac"`
		} `json:"exempt"`
	}
	if err := s.cfg.Broker.Call(ctx, "core.adblock.state", map[string]any{}, actor, &ab); err == nil {
		for _, e := range ab.Exempt {
			if strings.EqualFold(e.MAC, mac) {
				if msg := call("core.adblock.set", map[string]any{"mac": mac, "on": false}); msg != "" {
					return "Its ads could not be blocked again: " + msg
				}
			}
		}
	}
	// Its priority on the line.
	var sh struct {
		Devices map[string]any `json:"devices"`
	}
	if err := s.cfg.Broker.Call(ctx, "core.shaping.state", map[string]any{}, actor, &sh); err == nil {
		for m := range sh.Devices {
			if strings.EqualFold(m, mac) {
				if msg := call("core.shaping.priority", map[string]any{"mac": mac, "level": "normal"}); msg != "" {
					return "Its priority could not be put back to normal: " + msg
				}
			}
		}
	}
	// Its reserved address, free again.
	if msg := call("core.dhcp.unreserve", map[string]any{"mac": mac}); msg != "" {
		return "Its reserved address could not be freed: " + msg
	}
	return ""
}
