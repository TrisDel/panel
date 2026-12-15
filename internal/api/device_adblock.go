package api

import (
	"net/http"

	"panel/internal/httpx"
)

/* A device let through the blocklists (1.201.0; design/appliances.md, decision
 * 406). Blocking stays on for everybody; a device that breaks on it -- a
 * smart TV's own app, a work laptop -- is let through by its hardware
 * address, and panel follows its address. It cuts nobody off, so it is for
 * who may pause a device and doesn't wait to be kept. */

func (s *Server) handleDeviceAdblock(w http.ResponseWriter, r *http.Request) {
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.adblock.state", map[string]any{}, s.actorOf(r), &out); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"available": false, "unavailable": brokerProblem(err)})
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

func (s *Server) handleSetDeviceAdblock(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MAC     string `json:"mac"`
		Through *bool  `json:"through"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if req.Through == nil || req.MAC == "" {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "which device, and let through or blocked?"})
		return
	}
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.adblock.set", map[string]any{"mac": req.MAC, "on": *req.Through}, s.actorOf(r), &out); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": brokerProblem(err)})
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}
