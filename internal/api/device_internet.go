package api

import (
	"net/http"

	"panel/internal/httpx"
)

/* A device with no internet, and the Isolated network's exceptions
 * (1.198.1; design/appliances.md, decision 398). No internet is the
 * pause's sibling with no end -- a camera that should never call home --
 * so it is for who may pause. An exception lets one isolated device reach
 * one home device's address: a firewall rule, so for who may change the
 * firewall. Neither cuts anybody off, so neither waits to be kept. */

func (s *Server) handleDeviceInternet(w http.ResponseWriter, r *http.Request) {
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.offline.state", map[string]any{}, s.actorOf(r), &out); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"available": false, "unavailable": brokerProblem(err)})
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

func (s *Server) handleSetDeviceInternet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MAC string `json:"mac"`
		Off *bool  `json:"off"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if req.Off == nil || req.MAC == "" {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "which device, and its internet off or on?"})
		return
	}
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.offline.set", map[string]any{"mac": req.MAC, "off": *req.Off}, s.actorOf(r), &out); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": brokerProblem(err)})
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

func (s *Server) handleNetworkAllow(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MAC  string `json:"mac"`
		To   string `json:"to"`
		Name string `json:"name"`
		On   *bool  `json:"on"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if req.On == nil || req.MAC == "" || req.To == "" {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "which device, which home device, and allowed or not?"})
		return
	}
	var out map[string]any
	args := map[string]any{"mac": req.MAC, "to": req.To, "name": req.Name, "on": *req.On}
	if err := s.cfg.Broker.Call(r.Context(), "core.networks.allow", args, s.actorOf(r), &out); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": brokerProblem(err)})
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}
