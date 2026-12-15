package api

import (
	"net/http"
	"runtime"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	"panel/internal/httpx"
	"panel/internal/store"
)

// handleHealth is deliberately unauthenticated and deliberately terse: it is
// what a monitoring check reads, so it must not become an information leak.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	status := "ok"

	if _, err := s.cfg.Store.AppliedMigrations(ctx); err != nil {
		status = "degraded"
	}
	if _, err := s.cfg.Broker.Ping(ctx, proto.Actor{User: "health"}); err != nil {
		status = "degraded"
	}

	code := http.StatusOK
	if status != "ok" {
		code = http.StatusServiceUnavailable
	}
	httpx.JSON(w, code, map[string]any{
		"status": status,
		"uptime": int64(time.Since(s.started).Seconds()),
	})
}

func (s *Server) handleModules(w http.ResponseWriter, r *http.Request) {
	/* Asked fresh: the page that just enabled a module reads this next,
	 * and a menu thirty seconds behind its own button is a menu that
	 * looks broken. Both are cheap -- one broker call and a dial per
	 * socket, all local. */
	s.refreshModuleStates(r.Context())
	s.cfg.Modules.Recheck()
	mods := s.cfg.Modules.List()
	if mods == nil {
		mods = nil
	}
	httpx.JSON(w, http.StatusOK, map[string]any{
		"modules":     mods,
		"api_version": 1,
	})
}

func (s *Server) handleChannels(w http.ResponseWriter, r *http.Request) {
	grants := httpx.Grants(r.Context())
	all := s.cfg.Hub.Channels()

	type channelView struct {
		Name       string `json:"name"`
		Desc       string `json:"desc"`
		Perm       string `json:"perm"`
		Subscribed bool   `json:"permitted"`
	}
	out := make([]channelView, 0, len(all))
	for _, c := range all {
		out = append(out, channelView{
			Name: c.Name, Desc: c.Desc, Perm: c.Perm,
			Subscribed: grants.Can(c.Perm),
		})
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"channels": out})
}

type brokerPingRequest struct {
	Note string `json:"note,omitempty"`
}

// handleBrokerPing exercises the full privileged path: API tier to root broker
// and back, with an audit record written at both ends. With an empty verb table
// this is the only thing that path can do, which is the point.
func (s *Server) handleBrokerPing(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := httpx.User(ctx)

	var req brokerPingRequest
	if r.ContentLength > 0 && !httpx.DecodeJSON(w, r, &req) {
		return
	}

	actor := proto.Actor{
		User:       u.Username,
		UserID:     u.ID,
		SessionID:  httpx.Session(ctx).TokenFP[:16],
		RemoteAddr: s.clientIP(r),
		RequestID:  httpx.RequestID(ctx),
	}

	var result map[string]any
	err := s.cfg.Broker.Call(ctx, "core.ping", req, actor, &result)

	entry := store.AuditEntry{
		Actor: u.Username, ActorID: &u.ID,
		Action: "core.broker.ping", Target: "core.ping",
		RemoteAddr: actor.RemoteAddr, RequestID: actor.RequestID,
	}
	if err != nil {
		entry.Result, entry.Detail = store.ResultError, err.Error()
		s.audit(ctx, entry)

		if broker.IsUnavailable(err) {
			httpx.FailHint(w, http.StatusServiceUnavailable, "broker_unavailable",
				"The privileged broker is not responding.",
				"panel-masterd supervises it; check /var/log/panel/panel.log, or: systemctl restart panel")
			return
		}
		httpx.Fail(w, http.StatusBadGateway, "broker_error", err.Error())
		return
	}
	entry.Result = store.ResultOK
	s.audit(ctx, entry)

	httpx.JSON(w, http.StatusOK, map[string]any{"broker": result})
}

func (s *Server) handleBrokerVerbs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := httpx.User(ctx)
	actor := proto.Actor{
		User: u.Username, UserID: u.ID,
		RemoteAddr: s.clientIP(r),
		RequestID:  httpx.RequestID(ctx),
	}
	var result map[string]any
	if err := s.cfg.Broker.Call(ctx, "core.verbs", nil, actor, &result); err != nil {
		httpx.Fail(w, http.StatusServiceUnavailable, "broker_unavailable",
			"Could not read the verb table: "+err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, result)
}

func goroutines() int { return runtime.NumGoroutine() }
