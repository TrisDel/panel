package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"panel/internal/httpx"
	"panel/internal/store"
)

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.cfg.Store.ListUsers(r.Context())
	if err != nil {
		s.cfg.Logger.Printf("list users: %v", err)
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not read the account list.")
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"users": users})
}

func (s *Server) handleGetUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	u, err := s.cfg.Store.GetUser(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		httpx.Fail(w, http.StatusNotFound, "not_found", "No such account.")
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not read that account.")
		return
	}
	httpx.JSON(w, http.StatusOK, u)
}

type createUserRequest struct {
	Username    string   `json:"username"`
	DisplayName string   `json:"display_name"`
	Password    string   `json:"password"`
	Roles       []string `json:"roles"`
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	actor := httpx.User(ctx)

	var req createUserRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if !store.ValidUsername(req.Username) {
		httpx.FailHint(w, http.StatusBadRequest, "bad_username",
			"That username is not usable.",
			"Use 2 to 32 characters: lowercase letters, digits, underscore and hyphen, starting with a letter or underscore.")
		return
	}
	/* Not a name a share-only account has here (1.119.0): Samba knows
	 * both as nas-<name>, and the panel account would take its shares. */
	if s.cfg.Store.ShareAccountExists(ctx, req.Username) {
		httpx.FailHint(w, http.StatusConflict, "duplicate",
			"A share-only account on this device is called "+req.Username+".",
			"Choose another name, or remove that account on the NAS page first.")
		return
	}
	if len(req.Roles) == 0 {
		httpx.FailHint(w, http.StatusBadRequest, "no_roles",
			"Give the account at least one role.",
			"An account with no roles can sign in but do nothing.")
		return
	}

	id, err := s.cfg.Store.CreateUser(ctx, req.Username, req.DisplayName, req.Password, req.Roles)
	switch {
	case errors.Is(err, store.ErrDuplicate):
		httpx.Fail(w, http.StatusConflict, "duplicate", "That username is already taken.")
		return
	case err != nil:
		s.auditAdmin(r, "core.user.create", req.Username, store.ResultError, err.Error())
		httpx.Fail(w, http.StatusBadRequest, "rejected", err.Error())
		return
	}

	s.auditAdmin(r, "core.user.create", req.Username, store.ResultOK,
		"roles: "+joinStrings(req.Roles, ", "))
	u, _ := s.cfg.Store.GetUser(ctx, id)
	_ = actor
	/* An administrator gets a Linux account, then its password: in that
	 * order, since the password is only set on an account the panel
	 * manages (1.93.0). */
	s.afterAccountChange()
	if u != nil {
		s.sshPassword(context.Background(), *u, req.Password, false)
	}
	httpx.JSON(w, http.StatusCreated, u)
}

type setPasswordRequest struct {
	Password string `json:"password"`
}

func (s *Server) handleSetPassword(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req setPasswordRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	target, err := s.cfg.Store.GetUser(r.Context(), id)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "No such account.")
		return
	}
	if err := s.cfg.Store.SetPassword(r.Context(), id, req.Password); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "rejected", err.Error())
		return
	}
	s.auditAdmin(r, "core.user.password", target.Username, store.ResultOK, "reset by administrator")
	if u, err := s.cfg.Store.GetUser(r.Context(), id); err == nil {
		s.sshPassword(context.Background(), *u, req.Password, false)
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

type setNameRequest struct {
	DisplayName string `json:"display_name"`
}

/* Changing the name shown beside an account.
 *
 * The username is not changeable and this is. A name gets mistyped or a person
 * changes theirs, and neither should mean deleting the account and losing what
 * the trail has recorded against it -- the username stays because it is what
 * every audit entry names.
 *
 * Recorded without the new value. The trail says whose name changed and who
 * changed it, which is what somebody reading it later needs; the name itself is
 * on the page for anyone entitled to look.
 */
func (s *Server) handleSetDisplayName(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req setNameRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	target, err := s.cfg.Store.GetUser(r.Context(), id)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "No such account.")
		return
	}
	if err := s.cfg.Store.SetDisplayName(r.Context(), id, req.DisplayName); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "rejected", err.Error())
		return
	}
	s.auditAdmin(r, "core.user.rename", target.Username, store.ResultOK, "display name changed")
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

type setRolesRequest struct {
	Roles []string `json:"roles"`
}

func (s *Server) handleSetRoles(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req setRolesRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	target, err := s.cfg.Store.GetUser(r.Context(), id)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "No such account.")
		return
	}
	err = s.cfg.Store.SetRoles(r.Context(), id, req.Roles)
	if errors.Is(err, store.ErrLastAdmin) {
		httpx.FailHint(w, http.StatusConflict, "last_admin",
			"That change would leave the panel with no administrator.",
			"Give another account the admin role first.")
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "rejected", err.Error())
		return
	}
	s.auditAdmin(r, "core.user.roles", target.Username, store.ResultOK, joinStrings(req.Roles, ", "))
	s.afterAccountChange()
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

type setDisabledRequest struct {
	Disabled bool `json:"disabled"`
}

func (s *Server) handleSetDisabled(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req setDisabledRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	target, err := s.cfg.Store.GetUser(r.Context(), id)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "No such account.")
		return
	}
	err = s.cfg.Store.SetDisabled(r.Context(), id, req.Disabled)
	if errors.Is(err, store.ErrLastAdmin) {
		httpx.FailHint(w, http.StatusConflict, "last_admin",
			"That change would leave the panel with no administrator.",
			"Give another account the admin role first.")
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not change that account.")
		return
	}
	state := "enabled"
	if req.Disabled {
		state = "disabled"
	}
	s.auditAdmin(r, "core.user.disabled", target.Username, store.ResultOK, state)
	s.afterAccountChange()
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

type setTOTPHomeRequest struct {
	Ask bool `json:"ask"`
}

/* The second factor asked at home too (1.187.0, decision 376). Off by default:
 * a second factor is needed from outside only (decision 247). From outside the
 * code is always asked, whatever this is. */
func (s *Server) handleSetTOTPHome(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req setTOTPHomeRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	target, err := s.cfg.Store.GetUser(r.Context(), id)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "No such account.")
		return
	}
	if err := s.cfg.Store.SetTOTPHomeAsk(r.Context(), id, req.Ask); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not change that account.")
		return
	}
	state := "asked at home only from outside"
	if req.Ask {
		state = "asked at home too"
	}
	s.auditAdmin(r, "core.user.totp_home", target.Username, store.ResultOK, state)
	s.afterAccountChange()
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if me := httpx.User(ctx); me != nil && me.ID == id {
		httpx.FailHint(w, http.StatusConflict, "self_delete",
			"You cannot delete the account you are signed in with.",
			"Sign in as another administrator to remove it.")
		return
	}
	target, err := s.cfg.Store.GetUser(ctx, id)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "No such account.")
		return
	}
	err = s.cfg.Store.DeleteUser(ctx, id)
	if errors.Is(err, store.ErrLastAdmin) {
		httpx.FailHint(w, http.StatusConflict, "last_admin",
			"That would leave the panel with no administrator.",
			"Give another account the admin role first.")
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not remove that account.")
		return
	}
	s.auditAdmin(r, "core.user.delete", target.Username, store.ResultOK, "")
	s.afterAccountChange()
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListRoles(w http.ResponseWriter, r *http.Request) {
	roles, err := s.cfg.Store.ListRoles(r.Context())
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not read the role list.")
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"roles": roles})
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	q := store.AuditQuery{
		Actor:  r.URL.Query().Get("actor"),
		Action: r.URL.Query().Get("action"),
		// `q`, the name every search box in every tool uses.
		Text: strings.TrimSpace(r.URL.Query().Get("q")),
	}
	if v := r.URL.Query().Get("before"); v != "" {
		q.Before, _ = strconv.ParseInt(v, 10, 64)
	}
	if v := r.URL.Query().Get("limit"); v != "" {
		q.Limit, _ = strconv.Atoi(v)
	}
	entries, err := s.cfg.Store.ListAudit(r.Context(), q)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not read the audit trail.")
		return
	}
	/* `more` says whether asking again would return anything.
	 *
	 * Without it the page can only guess from a full page that there is
	 * probably more -- which is wrong exactly when the total is a
	 * multiple of the limit, and leaves a "Show more" button that
	 * returns nothing. One extra row is read and dropped to answer it.
	 */
	more := false
	if len(entries) == q.Limit && q.Limit > 0 {
		probe := q
		probe.Limit = 1
		if len(entries) > 0 {
			probe.Before = entries[len(entries)-1].ID
		}
		if rest, err := s.cfg.Store.ListAudit(r.Context(), probe); err == nil {
			more = len(rest) > 0
		}
	}

	httpx.JSON(w, http.StatusOK, map[string]any{"entries": entries, "more": more})
}

func (s *Server) auditAdmin(r *http.Request, action, target, result, detail string) {
	ctx := r.Context()
	u := httpx.User(ctx)
	e := store.AuditEntry{
		Action: action, Target: target, Result: result, Detail: detail,
		RemoteAddr: s.clientIP(r),
		RequestID:  httpx.RequestID(ctx),
	}
	if u != nil {
		e.Actor, e.ActorID = u.Username, &u.ID
	}
	s.audit(ctx, e)
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		httpx.Fail(w, http.StatusBadRequest, "bad_id", "That is not a valid account id.")
		return 0, false
	}
	return id, true
}

func joinStrings(v []string, sep string) string {
	out := ""
	for i, s := range v {
		if i > 0 {
			out += sep
		}
		out += s
	}
	return out
}
