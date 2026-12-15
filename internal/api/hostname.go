package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"panel/internal/httpx"
	"panel/internal/store"
)

/* handleHostname is POST /api/hostname (1.121.0): the device's new name,
 * set by the broker, then the panel restarted so the fleet, its mDNS and
 * the shares say it -- the page waits for it to come back. */
func (s *Server) handleHostname(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	req.Name = strings.ToLower(strings.TrimSpace(req.Name))
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.hostname.set", map[string]any{"name": req.Name}, s.actorOf(r), &out); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": brokerProblem(err)})
		return
	}
	u := httpx.User(r.Context())
	if ok, _ := out["ok"].(bool); !ok {
		p, _ := out["problem"].(string)
		s.audit(r.Context(), store.AuditEntry{Actor: u.Username, ActorID: &u.ID, Action: "core.hostname.set",
			Target: req.Name, Result: store.ResultError, Detail: p, RemoteAddr: s.clientIP(r)})
		httpx.JSON(w, http.StatusOK, out)
		return
	}
	was, _ := out["was"].(string)
	s.audit(r.Context(), store.AuditEntry{Actor: u.Username, ActorID: &u.ID, Action: "core.hostname.set",
		Target: req.Name, Result: store.ResultOK, Detail: "was " + was, RemoteAddr: s.clientIP(r)})
	// The restart, after this answer has gone: it ends this process.
	actor := s.actorOf(r)
	go func() {
		time.Sleep(500 * time.Millisecond)
		var res map[string]any
		if err := s.cfg.Broker.Call(context.Background(), "core.upgrade.restart", map[string]any{}, actor, &res); err != nil {
			s.cfg.Logger.Printf("hostname: renamed %s to %s; the panel could not be restarted: %v", was, req.Name, err)
		}
	}()
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "name": req.Name, "was": was, "restarting": true})
}
