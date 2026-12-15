package api

import (
	"net/http"

	"panel/internal/httpx"
	"panel/internal/store"
)

/* This machine put onto a disk from the browser (1.139.0; design/
 * appliances.md, decisions 198-200): while it runs the live image from a
 * USB stick, every page says so and offers it; the disk is confirmed by
 * typing its model; the restart is the person's, once the stick is out.
 * core.machine.install: administrators. The broker decides what may be
 * written (core.machine.*), and the installer runs panelctl install. */

// handleMachine is GET /api/machine: live or not, the disks, the install job.
func (s *Server) handleMachine(w http.ResponseWriter, r *http.Request) {
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.machine.state", map[string]any{}, s.actorOf(r), &out); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"live": false, "problem": err.Error()})
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

func (s *Server) machineAudit(r *http.Request, action, target, result, detail string) {
	u := httpx.User(r.Context())
	e := store.AuditEntry{Action: action, Target: target, Result: result, Detail: detail, RemoteAddr: s.clientIP(r)}
	if u != nil {
		e.Actor, e.ActorID = u.Username, &u.ID
	}
	s.audit(r.Context(), e)
}

// handleMachineInstall is POST /api/machine/install: {disk, confirm}.
func (s *Server) handleMachineInstall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Disk    string `json:"disk"`
		Confirm string `json:"confirm"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.machine.install", map[string]any{"disk": req.Disk, "confirm": req.Confirm},
		s.actorOf(r), &out); err != nil {
		p := brokerProblem(err)
		s.machineAudit(r, "core.machine.install", req.Disk, store.ResultError, p)
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": p})
		return
	}
	if ok, _ := out["ok"].(bool); ok {
		s.machineAudit(r, "core.machine.install", req.Disk, store.ResultOK, "installing this machine onto /dev/"+req.Disk)
		s.addMoment(r.Context(), store.Moment{Source: "core", Kind: "change", Level: "warn",
			Text: "This machine is being installed onto /dev/" + req.Disk, Detail: "by " + whoName(httpx.User(r.Context()))})
	} else {
		p, _ := out["problem"].(string)
		s.machineAudit(r, "core.machine.install", req.Disk, store.ResultError, p)
	}
	httpx.JSON(w, http.StatusOK, out)
}

// handleMachineRestart is POST /api/machine/restart: after the install, once the stick is out.
func (s *Server) handleMachineRestart(w http.ResponseWriter, r *http.Request) {
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.system.reboot", map[string]any{}, s.actorOf(r), &out); err != nil {
		s.machineAudit(r, "core.system.reboot", "", store.ResultError, err.Error())
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": err.Error()})
		return
	}
	if ok, _ := out["ok"].(bool); ok {
		s.machineAudit(r, "core.system.reboot", "", store.ResultOK, "restarted after installing this machine onto a disk")
	} else {
		p, _ := out["problem"].(string)
		s.machineAudit(r, "core.system.reboot", "", store.ResultError, p)
	}
	httpx.JSON(w, http.StatusOK, out)
}
