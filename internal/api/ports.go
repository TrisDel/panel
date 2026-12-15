package api

import (
	"net/http"

	"panel/internal/httpx"
)

/* The ports' roles (1.213.0; the broker's ports.go): which of the
 * machine's ports make up the home network, which has the internet, and
 * which are not used. Read by anyone who may see the Network page;
 * changed by whoever may change the firewall, through its window. */

func (s *Server) handlePorts(w http.ResponseWriter, r *http.Request) {
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.ports.state", map[string]any{}, s.actorOf(r), &out); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"unavailable": brokerProblem(err), "ports": []any{}})
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

func (s *Server) handleSetPorts(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Home     []string `json:"home"`
		Internet string   `json:"internet"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if len(req.Home) == 0 || req.Internet == "" {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "choose the home network’s ports and the internet’s port"})
		return
	}
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.ports.set", map[string]any{"home": req.Home, "internet": req.Internet}, s.actorOf(r), &out); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": brokerProblem(err)})
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}
