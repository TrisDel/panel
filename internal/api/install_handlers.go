package api

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"panel/internal/httpx"
	"panel/internal/store"
)

/* Installing and removing a module's packages (1.94.0; step 2 of
 * design/appliances.md). The broker runs the job; this tier checks the
 * permission, spools an uploaded bundle, records the audit entry a person
 * reads, and passes on the job's progress. */

// MaxBundle is the largest bundle upload accepted, compressed.
const MaxBundle = 512 << 20

func (s *Server) bundleSpoolPath() string {
	return filepath.Join(s.cfg.UpgradeDir, "spool", "bundle.tar.gz")
}

func (s *Server) moduleJobAudit(r *http.Request, action, id string, out map[string]any, err error) {
	e := store.AuditEntry{Action: action, Target: id, Result: store.ResultOK}
	if u := httpx.User(r.Context()); u != nil {
		e.Actor, e.ActorID = u.Username, &u.ID
	}
	e.RemoteAddr, e.RequestID = s.clientIP(r), httpx.RequestID(r.Context())
	switch {
	case err != nil:
		e.Result, e.Detail = store.ResultError, err.Error()
	case out["ok"] != true:
		p, _ := out["problem"].(string)
		e.Result, e.Detail = store.ResultDenied, p
	}
	s.audit(r.Context(), e)
}

type installRequest struct {
	Source string `json:"source"`
}

// handleModuleInstall is POST /api/modules/{id}/install: {"source":"internet"}.
func (s *Server) handleModuleInstall(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req installRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if req.Source != "internet" {
		httpx.Fail(w, http.StatusBadRequest, "bad_request",
			"Install from the internet here; a bundle is uploaded to /bundle.")
		return
	}
	var out map[string]any
	err := s.cfg.Broker.Call(r.Context(), "core.modules.install",
		map[string]any{"id": id, "source": "internet"}, s.actorOf(r), &out)
	s.moduleJobAudit(r, "core.module.install", id, out, err)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

// handleModuleBundle is POST /api/modules/{id}/bundle: the bundle file as
// the body, spooled where the broker looks for it, then installed.
func (s *Server) handleModuleBundle(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Now().Add(uploadDeadline)); err != nil {
		s.cfg.Logger.Printf("bundle upload: could not extend the read deadline: %v", err)
	}
	dst := s.bundleSpoolPath()
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "spool", err.Error())
		return
	}
	tmp := dst + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "spool", err.Error())
		return
	}
	n, err := io.Copy(f, http.MaxBytesReader(w, r.Body, MaxBundle+1))
	f.Close()
	if err != nil || n > MaxBundle {
		os.Remove(tmp)
		if n > MaxBundle {
			httpx.FailHint(w, http.StatusRequestEntityTooLarge, "too_large",
				"That file is larger than a module bundle can be.",
				fmt.Sprintf("The limit is %d MB.", MaxBundle>>20))
			return
		}
		httpx.FailHint(w, http.StatusBadRequest, "upload_failed", "The upload did not finish.",
			"Usually a dropped connection or a tab closed part-way. Try again.")
		return
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		httpx.Fail(w, http.StatusInternalServerError, "spool", err.Error())
		return
	}
	var out map[string]any
	err = s.cfg.Broker.Call(r.Context(), "core.modules.install",
		map[string]any{"id": id, "source": "bundle"}, s.actorOf(r), &out)
	s.moduleJobAudit(r, "core.module.install", id, out, err)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

type removeRequest struct {
	Confirm string `json:"confirm"`
	Purge   bool   `json:"purge"`
	// LAN: what Router's LAN port becomes (1.96.0); the broker checks it.
	LAN string `json:"lan,omitempty"`
}

// handleModuleRemove is POST /api/modules/{id}/remove: {"confirm": id, "purge": bool}.
func (s *Server) handleModuleRemove(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req removeRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	var out map[string]any
	err := s.cfg.Broker.Call(r.Context(), "core.modules.remove",
		map[string]any{"id": id, "confirm": req.Confirm, "purge": req.Purge, "lan": req.LAN}, s.actorOf(r), &out)
	s.moduleJobAudit(r, "core.module.remove", id, out, err)
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

// handleModuleJob is GET /api/modules/job: the install or removal running
// now, or the last one. When one has just finished, every open page is
// told the module list changed.
func (s *Server) handleModuleJob(w http.ResponseWriter, r *http.Request) {
	var out struct {
		Job map[string]any `json:"job"`
	}
	if err := s.cfg.Broker.Call(r.Context(), "core.modules.job", nil, s.actorOf(r), &out); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	if out.Job != nil {
		id, _ := out.Job["id"].(string)
		state, _ := out.Job["state"].(string)
		if state != "running" && id != "" && s.noteJobFinished(id) {
			/* Announced once the daemon has started or stopped, as a
			 * switch on the Modules page is (review, 1.94.0): announced
			 * before, every open page rebuilds its menu from a list that
			 * still says "not running". Five seconds, as there. */
			module, _ := out.Job["module"].(string)
			action, _ := out.Job["action"].(string)
			/* An app's job starts and stops no daemon (1.109.0): the Apps
			 * module's stays as it was. */
			app, _ := out.Job["app"].(string)
			if state == "done" && app == "" && (action == "install" || action == "remove") {
				want := action == "install"
				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) && s.cfg.Modules.RecheckOne(module) != want {
					select {
					case <-r.Context().Done():
						deadline = time.Now()
					case <-time.After(200 * time.Millisecond):
					}
				}
			}
			s.refreshModuleStates(r.Context())
			s.cfg.Modules.Recheck()
			_ = s.cfg.Hub.Publish("core.modules", "changed", map[string]any{"id": out.Job["module"]})
		}
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"job": out.Job})
}

// noteJobFinished reports whether this is the first time this tier has seen
// the job finished, so the "changed" event goes out once.
func (s *Server) noteJobFinished(id string) bool {
	s.jobMu.Lock()
	defer s.jobMu.Unlock()
	if s.lastJobSeen == id {
		return false
	}
	s.lastJobSeen = id
	return true
}
