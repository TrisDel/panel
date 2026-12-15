package api

import (
	"net/http"

	"panel/internal/httpx"
)

/* The router's networks besides Home (1.198.0; design/appliances.md,
 * decisions 393-400): Isolated and Guest. Read on the Network page;
 * switched on or off as a firewall change that waits to be kept -- so by
 * who may change the firewall, who may also keep it. */

func (s *Server) handleNetworks(w http.ResponseWriter, r *http.Request) {
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.networks.state", map[string]any{}, s.actorOf(r), &out); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"unavailable": brokerProblem(err)})
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

func (s *Server) handleSetNetwork(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
		On *bool  `json:"on"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if req.On == nil || (req.ID != "isolated" && req.ID != "guest") {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "which network, and on or off?"})
		return
	}
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.networks.set", map[string]any{"id": req.ID, "on": *req.On}, s.actorOf(r), &out); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": brokerProblem(err)})
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}
