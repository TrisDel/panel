package api

import (
	"context"
	"net/http"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/httpx"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* Enabling and disabling modules (1.92.0). See design/appliances.md, step 1.
 *
 * This tier decides nothing. The broker owns the state file, checks that a
 * module may be switched, and runs what switching it does to the machine;
 * the master starts and stops the daemon. What happens here is the
 * permission, the audit record a person reads, and telling every open
 * page that the menu has changed.
 */

// refreshModuleStates asks the broker which modules are on and records it.
// A broker that cannot be reached leaves the last answer in place.
func (s *Server) refreshModuleStates(ctx context.Context) {
	if s.cfg.Broker == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var out struct {
		Modules []modreg.State `json:"modules"`
	}
	if err := s.cfg.Broker.Call(ctx, "core.modules.state", nil,
		proto.Actor{User: "panel", RemoteAddr: "local"}, &out); err != nil {
		/* Said, once until it answers again (1.116.1): an upgraded Pi's
		 * pages were wrong for this, and nothing said why. */
		if s.statesFailed.CompareAndSwap(false, true) {
			s.cfg.Logger.Printf("modules: which are on could not be read from the broker: %v; "+
				"the pages show what was last known", err)
		}
		return
	}
	if s.statesFailed.CompareAndSwap(true, false) {
		s.cfg.Logger.Printf("modules: the broker answers again with which are on")
	}
	s.cfg.Modules.SetStates(out.Modules)
	// NAS may have come on or gone off: its logins go, or stop going, now.
	s.sharesKick()
}

type moduleSetRequest struct {
	Enabled *bool `json:"enabled"`
	// LAN is what Router's LAN port becomes when it is switched off
	// (1.96.0): "keep" or "dhcp". The broker checks it.
	LAN string `json:"lan,omitempty"`
	/* LanIface and LanAddr: the LAN port chosen, and its address, when
	 * Router is switched on for a device that is not a router (1.97.0).
	 * The broker checks them. */
	LanIface string `json:"lan_iface,omitempty"`
	LanAddr  string `json:"lan_addr,omitempty"`
}

// handleModuleSet is POST /api/modules/{id}: {"enabled": true|false}.
func (s *Server) handleModuleSet(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	mod, ok := s.cfg.Modules.Get(id)
	if !ok {
		httpx.Fail(w, http.StatusNotFound, "no_module", "No module named "+id+" is installed.")
		return
	}
	var req moduleSetRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if req.Enabled == nil {
		httpx.Fail(w, http.StatusBadRequest, "bad_request", "Say whether to enable or disable it.")
		return
	}
	if req.LAN != "" && req.LAN != "keep" && req.LAN != "dhcp" {
		httpx.Fail(w, http.StatusBadRequest, "bad_request", "The LAN port keeps its address or becomes a DHCP client.")
		return
	}
	if (req.LanIface != "" || req.LanAddr != "") && !*req.Enabled {
		httpx.Fail(w, http.StatusBadRequest, "bad_request", "A LAN port is chosen when Router is switched on.")
		return
	}

	actor := s.actorOf(r)
	action := "core.module.disable"
	if *req.Enabled {
		action = "core.module.enable"
	}
	entry := store.AuditEntry{
		Actor: actor.User, ActorID: &actor.UserID,
		Action: action, Target: id,
		RemoteAddr: actor.RemoteAddr, RequestID: actor.RequestID,
	}

	var out map[string]any
	args := map[string]any{"id": id, "enabled": *req.Enabled}
	if req.LanIface != "" {
		args["lan_iface"] = req.LanIface
		entry.Detail = "the LAN is " + req.LanIface
		if req.LanAddr != "" {
			args["lan_addr"] = req.LanAddr
			entry.Detail += " (" + req.LanAddr + ")"
		}
	}
	if req.LAN != "" {
		args["lan"] = req.LAN
		if !*req.Enabled {
			entry.Detail = map[string]string{"keep": "the LAN port keeps its address",
				"dhcp": "the LAN port becomes a DHCP client"}[req.LAN]
		}
	}
	err := s.cfg.Broker.Call(ctx, "core.modules.set", args, actor, &out)
	if err != nil {
		entry.Result, entry.Detail = store.ResultError, err.Error()
		s.audit(ctx, entry)
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	if ok, _ := out["ok"].(bool); !ok {
		/* Declined -- a base module, a missing package, a session that
		 * would be cut off. Recorded as refused with the broker's reason,
		 * which is the sentence the page shows too. */
		problem, _ := out["problem"].(string)
		entry.Result, entry.Detail = store.ResultDenied, problem
		s.audit(ctx, entry)
		httpx.JSON(w, http.StatusOK, out)
		return
	}
	entry.Result = store.ResultOK
	if changed, _ := out["changed"].(bool); !changed {
		entry.Detail = mod.Name + " was already " + map[bool]string{true: "enabled", false: "disabled"}[*req.Enabled]
	} else if p, _ := out["problem"].(string); p != "" {
		entry.Detail = p
	}
	s.audit(ctx, entry)

	s.refreshModuleStates(ctx)
	/* Answered once the daemon has actually started or stopped, so the
	 * list the page reads next is true. The master follows the state file
	 * about once a second; five is generous, and a daemon that has not
	 * moved by then is reported by the list as it is. */
	if changed, _ := out["changed"].(bool); changed {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && s.cfg.Modules.RecheckOne(id) != *req.Enabled {
			select {
			case <-ctx.Done():
				deadline = time.Now()
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
	/* Every open page rebuilds its menu from this; the one that made the
	 * change does so from the response. */
	_ = s.cfg.Hub.Publish("core.modules", "changed", map[string]any{
		"id": id, "enabled": *req.Enabled,
	})
	httpx.JSON(w, http.StatusOK, out)
}

// handleRouterLANPorts is GET /api/modules/router/lan-ports: the ports
// that can become the LAN when Router is switched on (1.97.0).
func (s *Server) handleRouterLANPorts(w http.ResponseWriter, r *http.Request) {
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.router.lan", nil, s.actorOf(r), &out); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

// handleRouterWANAccess is POST /api/modules/router/wan-access:
// {"keep": true|false}, the answer to whether the panel and SSH stay
// reachable from the internet side after Router was switched on (1.97.0).
func (s *Server) handleRouterWANAccess(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req struct {
		Keep *bool `json:"keep"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if req.Keep == nil {
		httpx.Fail(w, http.StatusBadRequest, "bad_request", "Say whether to keep it open or close it.")
		return
	}
	actor := s.actorOf(r)
	entry := store.AuditEntry{
		Actor: actor.User, ActorID: &actor.UserID,
		Action: "core.router.wan-access", Target: "router",
		RemoteAddr: actor.RemoteAddr, RequestID: actor.RequestID,
		Detail: map[bool]string{true: "the panel and SSH stay reachable from the internet side",
			false: "the panel and SSH closed to the internet side"}[*req.Keep],
	}
	var out map[string]any
	if err := s.cfg.Broker.Call(ctx, "core.router.wan-access", map[string]any{"keep": *req.Keep}, actor, &out); err != nil {
		entry.Result, entry.Detail = store.ResultError, err.Error()
		s.audit(ctx, entry)
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	if ok, _ := out["ok"].(bool); !ok {
		problem, _ := out["problem"].(string)
		entry.Result, entry.Detail = store.ResultDenied, problem
	} else {
		entry.Result = store.ResultOK
		if cut, _ := out["cut"].(bool); !*req.Keep && !cut {
			entry.Detail = "closing the panel and SSH to the internet side, awaiting confirmation"
		}
	}
	s.audit(ctx, entry)
	s.refreshModuleStates(ctx)
	httpx.JSON(w, http.StatusOK, out)
}

// handleProfiles is GET /api/profiles: {"pending": bool}, whether the
// profiles page is still to be shown (1.98.0).
func (s *Server) handleProfiles(w http.ResponseWriter, r *http.Request) {
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.profile.state", nil, s.actorOf(r), &out); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

// handleProfileAnswer is POST /api/profiles: {"choice": "later"}. Router is
// chosen by switching it on, which answers the page too.
func (s *Server) handleProfileAnswer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req struct {
		Choice string `json:"choice"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if req.Choice != "later" {
		httpx.Fail(w, http.StatusBadRequest, "bad_request", "Router is chosen by switching it on.")
		return
	}
	actor := s.actorOf(r)
	entry := store.AuditEntry{
		Actor: actor.User, ActorID: &actor.UserID,
		Action: "core.profile.answer", Target: "later",
		RemoteAddr: actor.RemoteAddr, RequestID: actor.RequestID,
		Detail: "decide later: the machine stays as it is",
	}
	var out map[string]any
	if err := s.cfg.Broker.Call(ctx, "core.profile.answer", map[string]any{"choice": "later"}, actor, &out); err != nil {
		entry.Result, entry.Detail = store.ResultError, err.Error()
		s.audit(ctx, entry)
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	if ok, _ := out["ok"].(bool); ok {
		entry.Result = store.ResultOK
	} else {
		problem, _ := out["problem"].(string)
		entry.Result, entry.Detail = store.ResultError, problem
	}
	s.audit(ctx, entry)
	httpx.JSON(w, http.StatusOK, out)
}
