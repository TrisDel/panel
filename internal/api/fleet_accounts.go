package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/cards"
	"panel/internal/fleet"
	"panel/internal/httpx"
	"panel/internal/store"
)

/* Sharing accounts between paired panels (1.113.0; design/appliances.md,
 * decisions 81-88; the store's side is internal/store/accounts.go).
 *
 * # RAISING A PAIRING TO SHARE ACCOUNTS (decisions 81, 82)
 *
 * An administrator on B shows a code, as for pairing; one on A types it
 * beside B on A's Panels page. A asks B, over the pinned link, for B's
 * accounts with their secrets replaced by digests (preview: the code is
 * checked, not spent), and lists what both have and differs. The person
 * chooses whose to keep, one by one; A asks B again with the code (share:
 * now spent), B marks the pairing as sharing and answers with its whole
 * set, A takes the versions chosen as changes of its own -- so they win --
 * marks its side, and the two exchange.
 *
 * # KEEPING THEM THE SAME (decisions 84-86)
 *
 * Each panel sends its whole set to every panel it shares with, which
 * merges it and answers with its own, which the first merges: after a
 * change here (a second later), and every minute. A merge that takes
 * anything is itself a change, so it goes on to the panels sharing with
 * this one: one account list.
 *
 * # WHAT A PANEL REFUSES
 *
 * A set from a panel it does not share accounts with (its side may say
 * so before this one's does, while a share is being made, and then the
 * next exchange works); and any change that would leave it without an
 * administrator (the store's).
 */

// FeatureAccounts is what a panel that can share accounts says in its facts.
const FeatureAccounts = "accounts"

// accountsEvery is how often panels sharing accounts exchange anyway.
const accountsEvery = time.Minute

type peerAccounts struct {
	LastOK  time.Time      `json:"last_ok,omitzero"`
	Problem string         `json:"problem,omitempty"`
	Refused []store.Change `json:"refused,omitempty"`
}

type accountsState struct {
	mu     sync.Mutex
	kick   chan struct{}
	status map[string]*peerAccounts // by fingerprint
	busy   map[string]bool
}

func (s *Server) accts() *accountsState {
	s.acctOnce.Do(func() {
		s.acctS = &accountsState{kick: make(chan struct{}, 1), status: map[string]*peerAccounts{},
			busy: map[string]bool{}}
	})
	return s.acctS
}

// accountsKick asks for an exchange soon: an account changed here.
func (s *Server) accountsKick() {
	select {
	case s.accts().kick <- struct{}{}:
	default:
	}
	s.sharesKick() // and Samba's logins (1.116.0)
}

/* startAccounts is called once the fleet has its identity: changes here
 * are stamped with it, and exchanged. */
func (s *Server) startAccounts(ctx context.Context, f *fleetState) {
	s.cfg.Store.SetOrigin(f.id.Fingerprint)
	s.cfg.Store.OnAccountsChanged(s.accountsKick)
	s.startTOTPNews(ctx, f)
	go s.accountsLoop(ctx, f)
	go s.sharesLoop(ctx, f)
}

func (s *Server) accountsLoop(ctx context.Context, f *fleetState) {
	a := s.accts()
	t := time.NewTicker(accountsEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.kick:
			// A second, so a change made of several writes goes as one.
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		case <-t.C:
		}
		s.syncAccounts(ctx, f, "")
	}
}

/* syncAccounts exchanges with every panel sharing accounts, or with the
 * one named. */
func (s *Server) syncAccounts(ctx context.Context, f *fleetState, only string) {
	peers, err := s.cfg.Store.Peers(ctx)
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	for _, p := range peers {
		if p.Share != "accounts" || (only != "" && p.Fingerprint != only) {
			continue
		}
		a := s.accts()
		a.mu.Lock()
		if a.busy[p.Fingerprint] {
			a.mu.Unlock()
			continue
		}
		a.busy[p.Fingerprint] = true
		a.mu.Unlock()
		wg.Add(1)
		go func(p store.Peer) {
			defer wg.Done()
			defer func() {
				a.mu.Lock()
				delete(a.busy, p.Fingerprint)
				a.mu.Unlock()
			}()
			s.exchangeAccounts(ctx, f, p)
		}(p)
	}
	wg.Wait()
}

func (s *Server) setAccountsStatus(fp string, f func(*peerAccounts)) {
	a := s.accts()
	a.mu.Lock()
	st := a.status[fp]
	if st == nil {
		st = &peerAccounts{}
		a.status[fp] = st
	}
	before := *st
	f(st)
	changed := before.Problem != st.Problem || len(before.Refused) != len(st.Refused) || before.LastOK.IsZero() != st.LastOK.IsZero()
	a.mu.Unlock()
	if changed {
		s.fleetChanged()
	}
}

// exchangeAccounts is one exchange with one panel.
func (s *Server) exchangeAccounts(ctx context.Context, f *fleetState, p store.Peer) {
	if n, _ := s.cfg.Store.HealClock(ctx); n > 0 {
		s.cfg.Logger.Printf("accounts: %d change(s) made here while the clock was ahead are dated now", n)
	}
	mine, err := s.cfg.Store.Accounts(ctx)
	if err != nil {
		return
	}
	var theirs store.AccountSet
	err = s.askPeer(ctx, f, p, http.MethodPost, "/fleet/v1/accounts", mine, &theirs)
	if err != nil {
		s.setAccountsStatus(p.Fingerprint, func(st *peerAccounts) {
			st.Problem = p.Name + " could not be reached to share accounts: " + err.Error()
		})
		return
	}
	res, err := s.cfg.Store.MergeAccounts(ctx, theirs)
	if err != nil {
		s.setAccountsStatus(p.Fingerprint, func(st *peerAccounts) {
			st.Problem = "What " + p.Name + " sent could not be taken: " + err.Error()
		})
		return
	}
	s.afterMerge(ctx, p, res, s.refusedBefore(p.Fingerprint))
	s.setAccountsStatus(p.Fingerprint, func(st *peerAccounts) {
		st.LastOK, st.Problem, st.Refused = time.Now().UTC(), "", res.Refused
	})
}

/* askPeer makes one request of a paired panel: at the address recorded,
 * and at the one it now announces. */
func (s *Server) askPeer(ctx context.Context, f *fleetState, p store.Peer, method, path string, body, out any) error {
	tries := []string{}
	if p.Address != "" {
		tries = append(tries, p.Address)
	}
	for _, fd := range f.mdns.Found() {
		if fd.Fingerprint == p.Fingerprint && fd.Addr != p.Address {
			tries = append(tries, fd.Addr)
		}
	}
	if len(tries) == 0 {
		return errors.New("its address is not known")
	}
	var last error
	for _, addr := range tries {
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		conn, _, err := s.dialFleet(cctx, f, addr, p.Fingerprint)
		if err != nil {
			cancel()
			last = err
			continue
		}
		// Met there with its pinned key: its answer, whatever it is, is
		// the answer -- asking elsewhere would only repeat it.
		err = fleetDo(cctx, conn, method, path, body, out)
		cancel()
		return err
	}
	return last
}

// panelNames is every panel this one knows, by fingerprint: to say where
// a change was made.
func (s *Server) panelNames(ctx context.Context) map[string]string {
	out := map[string]string{}
	if f := s.fleetReady(); f != nil {
		out[f.id.Fingerprint] = "this panel"
	}
	if ps, err := s.cfg.Store.Peers(ctx); err == nil {
		for _, p := range ps {
			out[p.Fingerprint] = p.Name
		}
	}
	return out
}

func whereMade(names map[string]string, fp string) string {
	if n, ok := names[fp]; ok && n != "" {
		return n
	}
	if fp == "" {
		return "a panel"
	}
	return "another panel (" + fleet.Short(fp) + ")"
}

/* afterMerge writes what a merge did to the audit trail and the Activity
 * page, and keeps the machine in step: SSH keys to the broker, Linux
 * accounts reconciled. */
func (s *Server) afterMerge(ctx context.Context, from store.Peer, res store.MergeResult, before []store.Change) {
	if len(res.Applied)+len(res.Dropped)+len(res.Refused) == 0 {
		return
	}
	names := s.panelNames(ctx)
	for _, c := range res.Applied {
		action := map[string]string{"made": "core.user.create", "changed": "core.user.update",
			"deleted": "core.user.delete"}[c.What]
		if c.Kind == "role" {
			action = "core.role.update"
		}
		s.audit(ctx, store.AuditEntry{Actor: "-", Action: action, Target: c.Name, Result: store.ResultOK,
			Detail:     "shared: " + c.What + " on " + whereMade(names, c.By) + ", from " + from.Name,
			RemoteAddr: from.Address})
	}
	for _, c := range res.Dropped {
		what := "A change to the account " + c.Name
		if c.Kind == "role" {
			what = "A change to the role " + c.Name
		}
		s.audit(ctx, store.AuditEntry{Actor: "-", Action: "core.user.dropped", Target: c.Name, Result: store.ResultOK,
			Detail:     what + " made on " + whereMade(names, c.By) + " was replaced by a later one made without seeing it",
			RemoteAddr: from.Address})
		s.addMoment(ctx, store.Moment{Source: "core", Kind: "change", Level: cards.LevelWarn,
			Text: what + " was replaced", Detail: "made on " + whereMade(names, c.By) + " at " +
				time.UnixMilli(c.At).Local().Format("2 Jan 2006, 15:04") + "; a later change made elsewhere won"})
	}
	for _, c := range res.Refused {
		/* Offered again at every exchange: written down once, not every
		 * minute (review, 1.113.0). */
		if slices.ContainsFunc(before, func(b store.Change) bool { return b.Kind == c.Kind && b.Name == c.Name && b.At == c.At }) {
			continue
		}
		s.audit(ctx, store.AuditEntry{Actor: "-", Action: "core.user.update", Target: c.Name, Result: store.ResultDenied,
			Detail: "shared from " + from.Name + ", not applied: " + c.What, RemoteAddr: from.Address})
	}
	/* The Linux accounts first -- an administrator who arrived has none
	 * yet -- then their keys; away from the exchange, which a slow
	 * useradd must not hold. */
	if len(res.Applied) > 0 {
		keys := res.KeysChanged
		go func() {
			bg := context.Background()
			s.sshReconcile(bg)
			s.pushSSHKeys(bg, keys)
		}()
	}
}

/* pushSSHKeys gives the broker the keys that arrived for administrators:
 * the same key logs in on every panel (decision 83). */
func (s *Server) pushSSHKeys(ctx context.Context, names []string) {
	if len(names) == 0 || s.cfg.Broker == nil || s.sshAccountsOff() {
		return
	}
	set, err := s.cfg.Store.Accounts(ctx)
	if err != nil {
		return
	}
	users, _ := s.cfg.Store.ListUsers(ctx)
	admin := map[string]bool{}
	for _, u := range users {
		admin[u.Username] = isAdmin(u)
	}
	for _, a := range set.Accounts {
		if a.SSHKeys == nil || !admin[a.Username] || !contains(names, a.Username) {
			continue
		}
		var out map[string]any
		if err := s.cfg.Broker.Call(ctx, "core.ssh.keys", map[string]any{"username": a.Username, "keys": *a.SSHKeys},
			proto.Actor{User: "panel", RemoteAddr: "local"}, &out); err != nil {
			s.cfg.Logger.Printf("accounts: the SSH keys of %s were not set: %v", a.Username, err)
		}
	}
}

func contains(v []string, x string) bool {
	for _, y := range v {
		if y == x {
			return true
		}
	}
	return false
}

// --- the fleet's own endpoints ---------------------------------------------

func peerOf(r *http.Request) store.Peer { return r.Context().Value(peerCtxKey{}).(store.Peer) }

// handleFleetAccounts: a panel sharing accounts sends its set, and gets
// this one's after merging.
func (s *Server) handleFleetAccounts(w http.ResponseWriter, r *http.Request) {
	p := peerOf(r)
	if p.Share != "accounts" {
		writeFleetErr(w, http.StatusForbidden, "not_sharing", "This panel does not share accounts with "+p.Name+".")
		return
	}
	var in store.AccountSet
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeFleetErr(w, http.StatusBadRequest, "bad_set", "That is not a set of accounts.")
		return
	}
	res, err := s.cfg.Store.MergeAccounts(r.Context(), in)
	if err != nil {
		writeFleetErr(w, http.StatusInternalServerError, "merge", "The accounts could not be taken.")
		return
	}
	s.afterMerge(r.Context(), p, res, s.refusedBefore(p.Fingerprint))
	s.setAccountsStatus(p.Fingerprint, func(st *peerAccounts) {
		st.LastOK, st.Problem, st.Refused = time.Now().UTC(), "", res.Refused
	})
	mine, err := s.cfg.Store.Accounts(r.Context())
	if err != nil {
		writeFleetErr(w, http.StatusInternalServerError, "read", "The accounts here could not be read.")
		return
	}
	writeJSONOK(w, mine)
}

type shareRequest struct {
	Code string `json:"code"`
}

/* checkShareCode is the host's check of a code typed on a panel it is
 * already paired with: the same code, and the same limits on guessing,
 * as pairing. */
func (s *Server) checkShareCode(w http.ResponseWriter, r *http.Request) (string, bool) {
	f := s.fleetReady()
	p := peerOf(r)
	var req shareRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeFleetErr(w, http.StatusBadRequest, "bad_request", "bad request")
		return "", false
	}
	remote, _, _ := net.SplitHostPort(r.RemoteAddr)
	refuse := func() {
		writeFleetErr(w, http.StatusForbidden, "wrong_code", "That is not a code "+f.name+" is showing.")
	}
	code, _, ok, err := s.cfg.Store.CurrentCode(r.Context(), time.Now())
	if err != nil || !ok || !f.mayTry(code, remote) {
		refuse()
		return "", false
	}
	/* Made to share accounts with this panel and no other: a code shown
	 * to pair a new one does not let a panel that only sees raise itself
	 * (review, 1.113.0). Counted as a wrong code. */
	if fleet.Normalize(req.Code) != code || s.cfg.Store.CodePurpose(r.Context(), code) != "share:"+p.Fingerprint {
		f.missed(code, remote)
		s.cfg.Store.MissCode(context.WithoutCancel(r.Context()), code)
		s.audit(r.Context(), store.AuditEntry{Actor: "-", Action: "core.fleet.share", Target: p.Name,
			Result: store.ResultDenied, Detail: "the code to share accounts was wrong", RemoteAddr: remote})
		refuse()
		return "", false
	}
	return code, true
}

// redacted is a set with its secrets replaced by digests: enough to tell
// whether two accounts differ, and nothing to sign in with.
func redacted(set store.AccountSet) store.AccountSet {
	out := store.AccountSet{Roles: set.Roles, Accounts: make([]store.SharedAccount, len(set.Accounts))}
	digest := func(v string) string {
		if v == "" {
			return ""
		}
		h := sha256.Sum256([]byte("panel-share:" + v))
		return "sha256:" + hex.EncodeToString(h[:])
	}
	for i, a := range set.Accounts {
		a.PwHash, a.TOTPSecret, a.NTHash = digest(a.PwHash), digest(a.TOTPSecret), digest(a.NTHash)
		out.Accounts[i] = a
	}
	return out
}

// handleFleetSharePreview: what this panel has, for the other to compare.
func (s *Server) handleFleetSharePreview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.checkShareCode(w, r); !ok {
		return
	}
	// Keys set before 1.113.0 read first, on this side too (review).
	s.noteSSHKeys(r.Context())
	mine, err := s.cfg.Store.Accounts(r.Context())
	if err != nil {
		writeFleetErr(w, http.StatusInternalServerError, "read", "The accounts here could not be read.")
		return
	}
	writeJSONOK(w, redacted(mine))
}

// handleFleetShare: the code is spent, and this side shares accounts.
func (s *Server) handleFleetShare(w http.ResponseWriter, r *http.Request) {
	code, ok := s.checkShareCode(w, r)
	if !ok {
		return
	}
	s.noteSSHKeys(r.Context())
	p := peerOf(r)
	madeBy := s.cfg.Store.CodeMadeBy(r.Context(), code)
	if madeBy == "" {
		madeBy = "-"
	}
	s.cfg.Store.SpendCode(context.WithoutCancel(r.Context()), code)
	if err := s.cfg.Store.SetPeerShare(r.Context(), p.Fingerprint, "accounts"); err != nil {
		writeFleetErr(w, http.StatusInternalServerError, "store", "It could not be recorded here.")
		return
	}
	remote, _, _ := net.SplitHostPort(r.RemoteAddr)
	s.audit(r.Context(), store.AuditEntry{Actor: madeBy, Action: "core.fleet.share", Target: p.Name, Result: store.ResultOK,
		Detail: "accounts shared with " + p.Name + ", by this panel's code", RemoteAddr: remote})
	s.addMoment(r.Context(), store.Moment{Source: "core", Kind: "fleet", Level: cards.LevelGood,
		Text: "Accounts shared with " + p.Name, Detail: "It typed this panel's code"})
	s.fleetChanged()
	mine, err := s.cfg.Store.Accounts(r.Context())
	if err != nil {
		writeFleetErr(w, http.StatusInternalServerError, "read", "The accounts here could not be read.")
		return
	}
	writeJSONOK(w, mine)
}

// handleFleetShareEnd: the other side stopped sharing accounts.
func (s *Server) handleFleetShareEnd(w http.ResponseWriter, r *http.Request) {
	p := peerOf(r)
	if p.Share == "accounts" {
		s.cfg.Store.SetPeerShare(r.Context(), p.Fingerprint, "see")
		s.forgetPeerProxy(p.Fingerprint)
		remote, _, _ := net.SplitHostPort(r.RemoteAddr)
		s.audit(r.Context(), store.AuditEntry{Actor: "-", Action: "core.fleet.share.end", Target: p.Name,
			Result: store.ResultOK, Detail: p.Name + " stopped sharing accounts", RemoteAddr: remote})
		s.addMoment(r.Context(), store.Moment{Source: "core", Kind: "fleet", Level: cards.LevelGood,
			Text: "Accounts no longer shared with " + p.Name, Detail: "It stopped sharing; the accounts stay"})
		s.fleetChanged()
	}
	writeJSONOK(w, map[string]any{"ok": true})
}

// --- the Panels page's endpoints ------------------------------------------

type sharePlan struct {
	Clashes []store.Clash `json:"clashes"`
	ToThere []string      `json:"to_there"` // accounts only this panel has: copied there
	ToHere  []string      `json:"to_here"`  // accounts only the other has: copied here
}

func planShare(mine, theirs store.AccountSet) sharePlan {
	plan := sharePlan{Clashes: store.Clashes(redacted(mine), theirs), ToThere: []string{}, ToHere: []string{}}
	have := func(set store.AccountSet) map[string]bool {
		m := map[string]bool{}
		for _, a := range set.Accounts {
			if !a.Deleted {
				m[a.Username] = true
			}
		}
		return m
	}
	h, t := have(mine), have(theirs)
	for _, c := range plan.Clashes {
		if c.Kind == "account" {
			delete(h, c.Name)
			delete(t, c.Name)
		}
	}
	for n := range h {
		if !t[n] {
			plan.ToThere = append(plan.ToThere, n)
		}
	}
	for n := range t {
		if !h[n] {
			plan.ToHere = append(plan.ToHere, n)
		}
	}
	sort.Strings(plan.ToThere)
	sort.Strings(plan.ToHere)
	return plan
}

// sharingPeer is the paired panel named in the path, and this panel's fleet.
func (s *Server) sharingPeer(w http.ResponseWriter, r *http.Request) (*fleetState, store.Peer, bool) {
	f := s.fleetReady()
	if f == nil {
		httpx.Fail(w, http.StatusServiceUnavailable, "no_fleet", "This panel has no fleet identity.")
		return nil, store.Peer{}, false
	}
	p, err := s.cfg.Store.Peer(r.Context(), r.PathValue("fp"))
	if err != nil {
		httpx.Fail(w, http.StatusNotFound, "not_paired", "This panel is not paired with that one.")
		return nil, store.Peer{}, false
	}
	return f, p, true
}

/* handleSharePreview is POST /api/fleet/peers/{fp}/share/preview: what
 * sharing accounts with that panel would copy, and what differs. */
func (s *Server) handleSharePreview(w http.ResponseWriter, r *http.Request) {
	f, p, ok := s.sharingPeer(w, r)
	if !ok {
		return
	}
	var req shareRequest
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if len(fleet.Normalize(req.Code)) != fleet.CodeLen {
		httpx.Fail(w, http.StatusBadRequest, "bad_code", "A code is ten characters, like K7QM-2XWD-9F.")
		return
	}
	plan, err := s.previewShare(r.Context(), f, p, req.Code)
	if err != nil {
		httpx.Fail(w, http.StatusForbidden, "refused", err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, plan)
}

func (s *Server) previewShare(ctx context.Context, f *fleetState, p store.Peer, code string) (sharePlan, error) {
	var theirs store.AccountSet
	if err := s.askPeer(ctx, f, p, http.MethodPost, "/fleet/v1/share/preview", shareRequest{Code: code}, &theirs); err != nil {
		return sharePlan{}, err
	}
	mine, err := s.cfg.Store.Accounts(ctx)
	if err != nil {
		return sharePlan{}, err
	}
	return planShare(mine, theirs), nil
}

/* handleShare is POST /api/fleet/peers/{fp}/share: share accounts with
 * that panel, keeping for each clash the version chosen ("here" or
 * "there", keyed "account/<name>" or "role/<name>"). */
func (s *Server) handleShare(w http.ResponseWriter, r *http.Request) {
	f, p, ok := s.sharingPeer(w, r)
	if !ok {
		return
	}
	var req struct {
		Code string            `json:"code"`
		Keep map[string]string `json:"keep"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	who := ""
	if u := httpx.User(ctx); u != nil {
		who = u.Username
	}
	fail := func(status int, code, msg string) {
		s.audit(ctx, store.AuditEntry{Actor: who, Action: "core.fleet.share", Target: p.Name, Result: store.ResultError,
			Detail: msg, RemoteAddr: s.clientIP(r), RequestID: httpx.RequestID(ctx)})
		httpx.Fail(w, status, code, msg)
	}
	if p.Share == "accounts" {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "already": true})
		return
	}
	// Keys set before 1.113.0 read first, so they travel as they are.
	s.noteSSHKeys(ctx)
	// Every clash answered, against what differs now -- before the code
	// is spent.
	plan, err := s.previewShare(ctx, f, p, req.Code)
	if err != nil {
		fail(http.StatusForbidden, "refused", err.Error())
		return
	}
	for _, c := range plan.Clashes {
		if k := req.Keep[c.Kind+"/"+c.Name]; k != "here" && k != "there" {
			httpx.JSON(w, http.StatusConflict, map[string]any{"ok": false, "plan": plan,
				"problem": "Choose which " + c.Kind + " " + c.Name + " to keep: this panel's or " + p.Name + "'s."})
			return
		}
	}
	var theirs store.AccountSet
	if err := s.askPeer(ctx, f, p, http.MethodPost, "/fleet/v1/share", shareRequest{Code: req.Code}, &theirs); err != nil {
		fail(http.StatusForbidden, "refused", err.Error())
		return
	}
	/* Roles before accounts, since accounts name them: the roles chosen,
	 * then every other role of theirs this panel takes -- so an account
	 * kept from there finds its roles here (review, 1.113.0). */
	var problems []string
	keep := func(c store.Clash) {
		var err error
		if req.Keep[c.Kind+"/"+c.Name] == "there" {
			err = s.cfg.Store.KeepTheirs(ctx, theirs, c.Kind, c.Name)
		} else {
			err = s.cfg.Store.KeepOurs(ctx, theirs, c.Kind, c.Name)
		}
		if err != nil {
			problems = append(problems, err.Error())
		}
	}
	for _, c := range plan.Clashes {
		if c.Kind == "role" {
			keep(c)
		}
	}
	if res, err := s.cfg.Store.MergeAccounts(ctx, store.AccountSet{Roles: theirs.Roles}); err == nil {
		s.afterMerge(ctx, p, res, nil)
	}
	for _, c := range plan.Clashes {
		if c.Kind != "role" {
			keep(c)
		}
	}
	if err := s.cfg.Store.SetPeerShare(ctx, p.Fingerprint, "accounts"); err != nil {
		fail(http.StatusInternalServerError, "store", "It could not be recorded here.")
		return
	}
	s.audit(ctx, store.AuditEntry{Actor: who, Action: "core.fleet.share", Target: p.Name, Result: store.ResultOK,
		Detail: fmt.Sprintf("accounts shared with %s; %d clash(es) chosen, %d account(s) copied there, %d here",
			p.Name, len(plan.Clashes), len(plan.ToThere), len(plan.ToHere)),
		RemoteAddr: s.clientIP(r), RequestID: httpx.RequestID(ctx)})
	s.addMoment(ctx, store.Moment{Source: "core", Kind: "fleet", Level: cards.LevelGood,
		Text: "Accounts shared with " + p.Name, Detail: "by " + who})
	s.fleetChanged()
	if p2, err := s.cfg.Store.Peer(ctx, p.Fingerprint); err == nil {
		s.exchangeAccounts(context.WithoutCancel(ctx), f, p2)
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "problems": problems})
}

/* handleShareEnd is DELETE /api/fleet/peers/{fp}/share: stop sharing
 * accounts with that panel. The accounts stay, on both (decision 87). */
func (s *Server) handleShareEnd(w http.ResponseWriter, r *http.Request) {
	f, p, ok := s.sharingPeer(w, r)
	if !ok {
		return
	}
	if err := s.cfg.Store.SetPeerShare(r.Context(), p.Fingerprint, "see"); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "store", "It could not be recorded here.")
		return
	}
	s.forgetPeerProxy(p.Fingerprint)
	told := s.askPeer(r.Context(), f, p, http.MethodPost, "/fleet/v1/share/end", map[string]any{}, nil) == nil
	who := ""
	if u := httpx.User(r.Context()); u != nil {
		who = u.Username
	}
	detail := "stopped sharing accounts with " + p.Name + "; " + p.Name + " was told"
	if !told {
		detail = "stopped sharing accounts with " + p.Name + "; it could not be reached, and what it sends is refused from now"
	}
	s.audit(r.Context(), store.AuditEntry{Actor: who, Action: "core.fleet.share.end", Target: p.Name, Result: store.ResultOK,
		Detail: detail, RemoteAddr: s.clientIP(r), RequestID: httpx.RequestID(r.Context())})
	s.addMoment(r.Context(), store.Moment{Source: "core", Kind: "fleet", Level: cards.LevelGood,
		Text: "Accounts no longer shared with " + p.Name, Detail: "by " + who + "; the accounts stay"})
	a := s.accts()
	a.mu.Lock()
	delete(a.status, p.Fingerprint)
	a.mu.Unlock()
	s.fleetChanged()
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "told": told})
}

// refusedBefore is what the last exchange with a panel refused.
func (s *Server) refusedBefore(fp string) []store.Change {
	a := s.accts()
	a.mu.Lock()
	defer a.mu.Unlock()
	if st, ok := a.status[fp]; ok {
		return slices.Clone(st.Refused)
	}
	return nil
}

// accountsRow is what the Panels page shows of a pairing's sharing.
func (s *Server) accountsRow(p store.Peer) *peerAccounts {
	a := s.accts()
	a.mu.Lock()
	defer a.mu.Unlock()
	if st, ok := a.status[p.Fingerprint]; ok {
		c := *st
		return &c
	}
	return nil
}
