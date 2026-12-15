package api

import (
	"encoding/json"
	"io"
	"net/http"

	"panel/internal/httpx"
	"panel/internal/store"
)

// Preferences are stored per user and scoped to the core or to one module.
//
// The core never looks inside the body. What a module wants to remember --
// which charts are on show, which columns are hidden -- is the module's
// business, and a core that understood it would have to be changed every time
// a module wanted to remember something new.

func (s *Server) prefScope(w http.ResponseWriter, r *http.Request) (string, bool) {
	scope := r.PathValue("scope")
	if !store.ValidPrefScope(scope) {
		httpx.Fail(w, http.StatusBadRequest, "bad_scope",
			"Settings are scoped to the core or to one module.")
		return "", false
	}
	if scope != "core" {
		if _, known := s.cfg.Modules.Get(scope); !known {
			httpx.Fail(w, http.StatusNotFound, "no_module", "No module named "+scope+" is installed.")
			return "", false
		}
	}
	return scope, true
}

func (s *Server) handleGetPrefs(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.prefScope(w, r)
	if !ok {
		return
	}
	body, err := s.cfg.Store.GetPrefs(r.Context(), httpx.User(r.Context()).ID, scope)
	if err != nil {
		s.cfg.Logger.Printf("prefs read: %v", err)
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not read your settings.")
		return
	}
	if body == nil {
		// Absent is not missing: it means the defaults apply.
		httpx.JSON(w, http.StatusOK, map[string]any{"scope": scope, "body": nil})
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"scope": scope, "body": json.RawMessage(body)})
}

func (s *Server) handleSetPrefs(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.prefScope(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, store.MaxPrefBytes+1))
	if err != nil {
		httpx.FailHint(w, http.StatusBadRequest, "too_large",
			"Those settings are too large to store.",
			"Preferences are for a handful of choices, not for data.")
		return
	}
	if err := s.cfg.Store.SetPrefs(r.Context(), httpx.User(r.Context()).ID, scope, body); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "rejected", err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDeletePrefs(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.prefScope(w, r)
	if !ok {
		return
	}
	if err := s.cfg.Store.DeletePrefs(r.Context(), httpx.User(r.Context()).ID, scope); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not clear your settings.")
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}
