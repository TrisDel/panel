package api

import (
	"net/http"

	"panel/internal/httpx"
	"panel/internal/store"
)

/* Debian's updates on the Maintenance page (1.129.0; decisions 167 and
 * 168): what the broker's nightly run did and found, its switch, "Install
 * now", and the restart it asks for -- the person's to press. panel.admin,
 * as the panel's own update is. Each change is in the audit trail. */

func (s *Server) handleOSState(w http.ResponseWriter, r *http.Request) {
	s.forwardVerb(w, r, "core.os.state", map[string]any{})
}

func (s *Server) handleOSSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Auto *bool `json:"auto"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if req.Auto == nil {
		httpx.Fail(w, http.StatusBadRequest, "bad_args", "say auto: true or false")
		return
	}
	detail := "Debian's updates install each night"
	if !*req.Auto {
		detail = "Debian's updates no longer install by themselves"
	}
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.os.set", map[string]any{"auto": *req.Auto}, s.actorOf(r), &out); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	s.osAudit(r, "core.os.set", store.ResultOK, detail)
	httpx.JSON(w, http.StatusOK, out)
}

func (s *Server) handleOSInstall(w http.ResponseWriter, r *http.Request) {
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.os.install", map[string]any{}, s.actorOf(r), &out); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	if ok, _ := out["ok"].(bool); ok {
		s.osAudit(r, "core.os.install", store.ResultOK, "installing Debian's updates now")
	}
	httpx.JSON(w, http.StatusOK, out)
}

/* handleOSRestart restarts the machine, when the person says so: the one
 * restart there is (core.system.reboot, five seconds after the answer). */
func (s *Server) handleOSRestart(w http.ResponseWriter, r *http.Request) {
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.system.reboot", map[string]any{}, s.actorOf(r), &out); err != nil {
		s.osAudit(r, "core.system.reboot", store.ResultError, err.Error())
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": brokerProblem(err)})
		return
	}
	if ok, _ := out["ok"].(bool); ok {
		s.osAudit(r, "core.system.reboot", store.ResultOK, "restarted to finish Debian's updates")
	} else {
		p, _ := out["problem"].(string)
		s.osAudit(r, "core.system.reboot", store.ResultError, p)
	}
	httpx.JSON(w, http.StatusOK, out)
}

func (s *Server) osAudit(r *http.Request, action, result, detail string) {
	u := httpx.User(r.Context())
	s.audit(r.Context(), store.AuditEntry{Actor: u.Username, ActorID: &u.ID, Action: action,
		Result: result, Detail: detail, RemoteAddr: s.clientIP(r)})
}
