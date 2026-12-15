package api

import (
	"net/http"
	"strconv"

	"panel/internal/broker/proto"
	"panel/internal/broker/server"
	"panel/internal/httpx"
)

// logActor names the caller, so the trail says who read what.
func (s *Server) logActor(r *http.Request) proto.Actor {
	ctx := r.Context()
	u := httpx.User(ctx)
	a := proto.Actor{
		User:       u.Username,
		UserID:     u.ID,
		RemoteAddr: s.clientIP(r),
		RequestID:  httpx.RequestID(ctx),
	}
	if sess := httpx.Session(ctx); sess != nil && len(sess.TokenFP) >= 16 {
		a.SessionID = sess.TokenFP[:16]
	}
	return a
}

/* Reading the machine's logs.
 *
 * The verb takes an id from a list the broker declares, never a path -- a path
 * parameter would be "read any file the broker can reach" wearing a modest
 * name. This tier's job is the permission split: which of those ids a given
 * caller may ask for.
 */

func (s *Server) handleListLogs(w http.ResponseWriter, r *http.Request) {
	var res map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.logs.list", nil, s.logActor(r), &res); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "unavailable", err.Error())
		return
	}
	/* What the caller may actually open, marked on each entry.
	 *
	 * Listing a log somebody cannot read is not a leak -- the names are in the
	 * manual -- and hiding it would leave them wondering why the panel shows
	 * fewer logs than the machine has. Saying "you cannot open this one" is the
	 * honest version.
	 */
	if logs, ok := res["logs"].([]any); ok {
		sensitive := httpx.Grants(r.Context()).Can("core.log.sensitive")
		for _, entry := range logs {
			m, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			needsMore, _ := m["sensitive"].(bool)
			m["readable"] = !needsMore || sensitive
		}
	}
	httpx.JSON(w, http.StatusOK, res)
}

func (s *Server) handleReadLog(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	// The sensitive ones need the second permission as well.
	if server.Sensitive(id) && !httpx.Grants(r.Context()).Can("core.log.sensitive") {
		httpx.Fail(w, http.StatusForbidden, "forbidden",
			"That log names people and their failed sign-ins; it needs core.log.sensitive.")
		return
	}

	args := map[string]any{"id": id}
	if n := r.URL.Query().Get("lines"); n != "" {
		if v, err := strconv.Atoi(n); err == nil {
			args["lines"] = v
		}
	}
	if m := r.URL.Query().Get("match"); m != "" {
		args["match"] = m
	}

	var res map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.logs.read", args, s.logActor(r), &res); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "unavailable", err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, res)
}
