package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"panel/internal/httpx"
	"panel/internal/store"
)

/* Share-only accounts (1.119.0; decisions 112, 116): kept in this panel's
 * database, so here and not in the NAS module, which the NAS page reaches
 * through ctx.core as the DNS page does its blocklists. They go to Samba
 * with the panel accounts (pushShareLogins), and to no other panel. */

func (s *Server) handleShareAccounts(w http.ResponseWriter, r *http.Request) {
	list, err := s.cfg.Store.ListShareAccounts(r.Context())
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "store", "Could not read the share-only accounts.")
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"accounts": list, "max_name": store.MaxShareAccountName})
}

func (s *Server) shareAccountProblem(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrShareAccountMissing) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "There is no share-only account with that name.")
		return
	}
	// A refusal the page shows where it was asked: a name taken, no password.
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": err.Error()})
}

func (s *Server) handleAddShareAccount(w http.ResponseWriter, r *http.Request) {
	var a struct {
		Name     string `json:"name"`
		Note     string `json:"note"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&a); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "bad_request", "Expected a name, a description and a password.")
		return
	}
	if err := s.cfg.Store.AddShareAccount(r.Context(), a.Name, a.Note, a.Password); err != nil {
		s.auditAdmin(r, "nas.share_account.add", a.Name, "refused", err.Error())
		s.shareAccountProblem(w, err)
		return
	}
	s.auditAdmin(r, "nas.share_account.add", a.Name, "ok", "")
	s.sharesKick()
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleShareAccountAction(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var a struct {
		Action   string `json:"action"` // password, note, remove
		Password string `json:"password"`
		Note     string `json:"note"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&a); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "bad_request", "Expected an action.")
		return
	}
	var err error
	switch a.Action {
	case "password":
		err = s.cfg.Store.SetShareAccountPassword(r.Context(), name, a.Password)
	case "note":
		err = s.cfg.Store.SetShareAccountNote(r.Context(), name, a.Note)
	case "remove":
		err = s.cfg.Store.DeleteShareAccount(r.Context(), name)
	default:
		httpx.Fail(w, http.StatusBadRequest, "bad_request", "The action is password, note or remove.")
		return
	}
	if err != nil {
		s.auditAdmin(r, "nas.share_account."+a.Action, name, "refused", err.Error())
		s.shareAccountProblem(w, err)
		return
	}
	s.auditAdmin(r, "nas.share_account."+a.Action, name, "ok", "")
	s.sharesKick()
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}
