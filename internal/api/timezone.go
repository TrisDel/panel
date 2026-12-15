package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"panel/internal/houseclock"
	"panel/internal/httpx"
	"panel/internal/store"
)

/* The house's clock (1.195.0; design/appliances.md, decision 388): the
 * machine's time zone, which the pause schedules, the daily internet time
 * and every "until 07:00" are read in, wherever the person reading is.
 *
 * GET /api/timezone says it, for the pages that show such times; POST
 * sets it (panel.admin), through the broker, and restarts the panel, as a
 * new name does -- Go reads the zone once, when a program starts. */

// clockView is the house's clock as a page reads it.
type clockView struct {
	Zone string `json:"zone"`
	// UTC: a machine whose zone nobody set, very likely.
	UTC       bool  `json:"utc"`
	OffsetSec int   `json:"offset_sec"`
	Now       int64 `json:"now"`
}

func (s *Server) clockNow() clockView {
	now := s.now()
	z := houseclock.Name()
	return clockView{Zone: z, UTC: houseclock.IsUTC(z), OffsetSec: houseclock.Offset(now), Now: now.Unix()}
}

func (s *Server) handleTimezone(w http.ResponseWriter, r *http.Request) {
	httpx.JSON(w, http.StatusOK, s.clockNow())
}

func (s *Server) handleSetTimezone(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Zone string `json:"zone"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	req.Zone = strings.TrimSpace(req.Zone)
	if !houseclock.Valid(req.Zone) {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "choose a time zone, such as Europe/Amsterdam"})
		return
	}
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.timezone.set", map[string]any{"zone": req.Zone}, s.actorOf(r), &out); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": brokerProblem(err)})
		return
	}
	u := httpx.User(r.Context())
	if ok, _ := out["ok"].(bool); !ok {
		p, _ := out["problem"].(string)
		s.audit(r.Context(), store.AuditEntry{Actor: u.Username, ActorID: &u.ID, Action: "core.timezone.set",
			Target: req.Zone, Result: store.ResultError, Detail: p, RemoteAddr: s.clientIP(r)})
		httpx.JSON(w, http.StatusOK, out)
		return
	}
	was, _ := out["was"].(string)
	s.audit(r.Context(), store.AuditEntry{Actor: u.Username, ActorID: &u.ID, Action: "core.timezone.set",
		Target: req.Zone, Result: store.ResultOK, Detail: "was " + was, RemoteAddr: s.clientIP(r)})
	// The restart, after this answer has gone: it ends this process.
	actor := s.actorOf(r)
	go func() {
		time.Sleep(500 * time.Millisecond)
		var res map[string]any
		if err := s.cfg.Broker.Call(context.Background(), "core.upgrade.restart", map[string]any{}, actor, &res); err != nil {
			s.cfg.Logger.Printf("timezone: set to %s; the panel could not be restarted: %v", req.Zone, err)
		}
	}()
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "zone": req.Zone, "was": was, "restarting": true})
}
