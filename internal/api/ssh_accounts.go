package api

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/httpx"
	"panel/internal/store"
)

/* SSH access for panel administrators (1.93.0).
 *
 * The broker owns the Linux side (internal/broker/server/sshuser_verbs.go)
 * and decides nothing about the panel's accounts: this tier tells it which
 * accounts exist, which are admins and which are enabled, and it makes the
 * Linux accounts it manages match. That is sent in full -- never "create
 * alice" -- so a change made while the broker was unreachable, or by
 * panelctl, is caught up by the next one: at every start, and after every
 * change to an account.
 *
 * The Linux password is what sudo asks for, and it is the panel password:
 * sent whenever this tier sees it -- an account created, a password set or
 * changed, and at sign-in until it has been set once. Never the published
 * one, and never for an account still made to change it.
 */

// sshState is the last reconcile's per-account outcome, for the page.
type sshState struct {
	/* reconciling is held from reading the account list to the broker's
	 * answer, so reconciles happen one at a time and each sends a list at
	 * least as new as the last. Without it two account changes at once
	 * could reach the broker out of order, and an older list re-open an
	 * account the newer one had just locked (review, 1.93.0). */
	reconciling sync.Mutex
	// dirty: the last reconcile did not complete; the ticker tries again.
	dirty    bool
	mu       sync.Mutex
	outcomes map[string]map[string]any
	problem  string
	off      bool // the broker has no SSH verbs: ssh_accounts = false
}

func (s *Server) sshAccountsOff() bool {
	s.ssh.mu.Lock()
	defer s.ssh.mu.Unlock()
	return s.ssh.off
}

func isAdmin(u store.User) bool {
	for _, r := range u.Roles {
		if r == "admin" {
			return true
		}
	}
	return false
}

func brokerHasNoVerb(err error) bool {
	var pe *proto.Error
	return errors.As(err, &pe) && pe.Code == proto.CodeNoVerb
}

// sshReconcile sends the whole account list to the broker.
func (s *Server) sshReconcile(ctx context.Context) bool {
	if s.cfg.Broker == nil || s.sshAccountsOff() {
		return true
	}
	s.ssh.reconciling.Lock()
	defer s.ssh.reconciling.Unlock()
	ok := s.sshReconcileLocked(ctx)
	s.ssh.mu.Lock()
	s.ssh.dirty = !ok
	s.ssh.mu.Unlock()
	if ok {
		s.noteSSHKeys(ctx)
	}
	return ok
}

/* noteSSHKeys reads, once, the keys of administrators set before 1.113.0:
 * the broker has them, and the account did not record them. Recorded
 * without a new version -- nothing changed -- so they travel with the
 * account's next change, or to a panel that has never had them. */
func (s *Server) noteSSHKeys(ctx context.Context) {
	if s.cfg.Broker == nil || s.sshAccountsOff() {
		return
	}
	names, err := s.cfg.Store.SSHKeysUnknown(ctx)
	if err != nil || len(names) == 0 {
		return
	}
	users, err := s.cfg.Store.ListUsers(ctx)
	if err != nil {
		return
	}
	var admins []string
	for _, u := range users {
		if isAdmin(u) && contains(names, u.Username) {
			admins = append(admins, u.Username)
		}
	}
	if len(admins) == 0 {
		return
	}
	var out struct {
		Accounts map[string]struct {
			Keys []struct {
				Line string `json:"line"`
			} `json:"keys"`
		} `json:"accounts"`
		Unavailable string `json:"unavailable"`
	}
	if err := s.cfg.Broker.Call(ctx, "core.ssh.state", map[string]any{"usernames": admins},
		proto.Actor{User: "panel", RemoteAddr: "local"}, &out); err != nil || out.Unavailable != "" {
		return
	}
	for _, n := range admins {
		a, ok := out.Accounts[n]
		if !ok {
			continue
		}
		lines := []string{}
		for _, k := range a.Keys {
			lines = append(lines, k.Line)
		}
		s.cfg.Store.NoteSSHKeys(ctx, n, lines)
	}
}

/* sshReconcileLocked reports success only when the broker applied the
 * whole list: an error, or a problem it reported (an unreadable record,
 * sshd refusing its settings), leaves it dirty for the ticker. A removal
 * the broker could not apply is retried, not forgotten (review, 1.93.0). */
func (s *Server) sshReconcileLocked(ctx context.Context) bool {
	users, err := s.cfg.Store.ListUsers(ctx)
	if err != nil {
		return false
	}
	want := make([]map[string]any, 0, len(users))
	for _, u := range users {
		want = append(want, map[string]any{
			"username": u.Username, "display": u.DisplayName,
			"admin": isAdmin(u), "enabled": !u.Disabled,
		})
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var out struct {
		Accounts []map[string]any `json:"accounts"`
		Problem  string           `json:"problem"`
	}
	err = s.cfg.Broker.Call(ctx, "core.ssh.reconcile", map[string]any{"accounts": want},
		proto.Actor{User: "panel", RemoteAddr: "local"}, &out)
	s.ssh.mu.Lock()
	defer s.ssh.mu.Unlock()
	if brokerHasNoVerb(err) {
		s.ssh.off = true
		return true
	}
	if err != nil {
		s.ssh.problem = err.Error()
		return false
	}
	s.ssh.outcomes = map[string]map[string]any{}
	for _, o := range out.Accounts {
		if n, _ := o["username"].(string); n != "" {
			s.ssh.outcomes[n] = o
		}
	}
	s.ssh.problem = out.Problem
	if out.Problem != "" {
		return false
	}
	for _, o := range out.Accounts {
		if st, _ := o["state"].(string); st == "error" {
			return false
		}
	}
	return true
}

// sshDirty says a reconcile has not yet completed.
func (s *Server) sshDirty() bool {
	s.ssh.mu.Lock()
	defer s.ssh.mu.Unlock()
	return s.ssh.dirty
}

// sshPassword sets the Linux password from the panel's. Never the published
// one; never for an account that must still change it.
func (s *Server) sshPassword(ctx context.Context, u store.User, password string, onlyIfUnsynced bool) {
	if s.cfg.Broker == nil || s.sshAccountsOff() || !isAdmin(u) || u.Disabled ||
		u.MustChangePassword || password == "" || password == store.PublishedPassword {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var out map[string]any
	err := s.cfg.Broker.Call(ctx, "core.ssh.password", map[string]any{
		"username": u.Username, "password": password, "only_if_unsynced": onlyIfUnsynced,
	}, proto.Actor{User: u.Username, UserID: u.ID, RemoteAddr: "local"}, &out)
	if err != nil && !brokerHasNoVerb(err) {
		s.cfg.Logger.Printf("ssh: the Linux password for %s was not set: %v", u.Username, err)
	}
}

// afterAccountChange keeps the Linux side in step; detached from the
// request, so a slow useradd does not hold the page.
func (s *Server) afterAccountChange() {
	s.sshReconcile(context.Background())
}

func (s *Server) handleUserSSH(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	u, err := s.cfg.Store.GetUser(r.Context(), id)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "No such account.")
		return
	}
	res := map[string]any{"admin": isAdmin(*u)}
	if s.cfg.Broker == nil || s.sshAccountsOff() {
		res["available"] = false
		res["why"] = "SSH accounts are turned off on this machine (ssh_accounts = false in panel.conf)."
		httpx.JSON(w, http.StatusOK, res)
		return
	}
	var out struct {
		Accounts    map[string]map[string]any `json:"accounts"`
		Machine     map[string]any            `json:"machine"`
		Unavailable string                    `json:"unavailable"`
	}
	err = s.cfg.Broker.Call(r.Context(), "core.ssh.state",
		map[string]any{"usernames": []string{u.Username}}, s.actorOf(r), &out)
	if brokerHasNoVerb(err) {
		s.ssh.mu.Lock()
		s.ssh.off = true
		s.ssh.mu.Unlock()
		res["available"] = false
		res["why"] = "SSH accounts are turned off on this machine (ssh_accounts = false in panel.conf)."
		httpx.JSON(w, http.StatusOK, res)
		return
	}
	if err != nil {
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	if out.Unavailable != "" {
		httpx.Fail(w, http.StatusBadGateway, "broker", out.Unavailable)
		return
	}
	res["available"] = true
	res["account"] = out.Accounts[u.Username]
	res["machine"] = out.Machine
	s.ssh.mu.Lock()
	if o, ok := s.ssh.outcomes[u.Username]; ok {
		res["outcome"] = o
	}
	res["problem"] = s.ssh.problem
	s.ssh.mu.Unlock()
	httpx.JSON(w, http.StatusOK, res)
}

type sshKeysRequest struct {
	Keys []string `json:"keys"`
}

func (s *Server) handleUserSSHKeys(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req sshKeysRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	u, err := s.cfg.Store.GetUser(r.Context(), id)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "No such account.")
		return
	}
	if !isAdmin(*u) {
		httpx.Fail(w, http.StatusConflict, "not_admin", "Only administrators have SSH access.")
		return
	}
	/* Only one's own keys (review, 1.93.0). Another administrator adding
	 * a key here would get a shell as this person, past their two-factor,
	 * with the trail saying it was them. */
	if me := httpx.User(r.Context()); me == nil || me.ID != u.ID {
		httpx.Fail(w, http.StatusForbidden, "not_yours",
			"Only "+u.Username+" can set their own SSH keys.")
		return
	}
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.ssh.keys",
		map[string]any{"username": u.Username, "keys": req.Keys}, s.actorOf(r), &out); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	if ok, _ := out["ok"].(bool); ok {
		s.auditAdmin(r, "core.user.ssh_keys", u.Username, store.ResultOK, "SSH keys set")
		/* On the account too, so they travel (1.113.0, decision 83): the
		 * lines as the broker wrote them. */
		lines := []string{}
		if ks, _ := out["keys"].([]any); ks != nil {
			for _, k := range ks {
				if m, _ := k.(map[string]any); m != nil {
					if l, _ := m["line"].(string); l != "" {
						lines = append(lines, l)
					}
				}
			}
		}
		if err := s.cfg.Store.SetSSHKeys(r.Context(), u.ID, lines); err != nil {
			s.cfg.Logger.Printf("accounts: the SSH keys of %s were set, and not recorded: %v", u.Username, err)
		}
	}
	httpx.JSON(w, http.StatusOK, out)
}

func (s *Server) handleUserSSHAdopt(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	u, err := s.cfg.Store.GetUser(r.Context(), id)
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_found", "No such account.")
		return
	}
	if !isAdmin(*u) || u.Disabled {
		httpx.Fail(w, http.StatusConflict, "not_admin",
			"Only an enabled administrator's Linux account can be taken over.")
		return
	}
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.ssh.adopt",
		map[string]any{"username": u.Username}, s.actorOf(r), &out); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	if ok, _ := out["ok"].(bool); !ok {
		httpx.JSON(w, http.StatusOK, out)
		return
	}
	s.auditAdmin(r, "core.user.ssh_adopt", u.Username, store.ResultOK,
		"took over the existing Linux account")
	s.sshReconcile(r.Context())
	httpx.JSON(w, http.StatusOK, out)
}
