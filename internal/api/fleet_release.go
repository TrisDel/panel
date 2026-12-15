package api

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	"panel/internal/cards"
	"panel/internal/fleet"
	"panel/internal/httpx"
	"panel/internal/pkgbundle"
	"panel/internal/store"
	"panel/internal/upgrade"
)

/* One update for every panel (1.120.0; the operator's answer of 2
 * October: "upload to one panel, and when that has worked the other
 * detects the new version through it, asks for the same update, and the
 * user just has to confirm").
 *
 * The panel updated keeps the release it was updated from (the upload,
 * copied as it arrives: the spool's own file is the installer's, read
 * once and removed). Once that version runs here and is kept, it is in
 * this panel's facts, and a panel it shares accounts with -- which may
 * already manage this one, so no new trust -- fetches it over the paired
 * link, stages it as an upload is staged, and says it is ready to
 * install. Installing is the person's: the usual Install, the usual
 * window, the usual Keep. The panel behind can pass it on in turn.
 *
 * Not offered: a version not yet kept (it may still undo itself), one
 * built for another kind of machine, or to a panel that only sees. */

// FactRelease is the release a panel can pass on (1.120.0).
type FactRelease struct {
	Version string `json:"version"`
	Arch    string `json:"arch"`
	Size    int64  `json:"size"`
	SHA256  string `json:"sha256"`
}

// keptRelease is what is remembered of the release kept to pass on.
type keptRelease struct {
	FactRelease
	From string `json:"from,omitempty"` // the panel it came from, if one did
}

/* fetchedState is what this panel did about a release another one has:
 * fetched and staged (Version, From), refused, or turned down here. */
type fetchedState struct {
	Version  string    `json:"version,omitempty"`
	From     string    `json:"from,omitempty"`
	FromFP   string    `json:"from_fp,omitempty"`
	At       time.Time `json:"at,omitempty"`
	Problem  string    `json:"problem,omitempty"`
	Declined bool      `json:"declined,omitempty"`
	Site     bool      `json:"site,omitempty"` // from the download site, not a panel (1.174.0)
}

type releaseState struct {
	mu sync.Mutex // one upload or fetch at a time
}

func (s *Server) spoolDir() string     { return filepath.Join(s.cfg.UpgradeDir, "spool") }
func (s *Server) keptPath() string     { return filepath.Join(s.spoolDir(), "release.tar.gz") }
func (s *Server) keptMetaPath() string { return filepath.Join(s.spoolDir(), "release.json") }
func (s *Server) fetchedPath() string  { return filepath.Join(s.spoolDir(), "fetched.json") }
func (s *Server) readKept() (keptRelease, bool) {
	var k keptRelease
	b, err := os.ReadFile(s.keptMetaPath())
	if err != nil || json.Unmarshal(b, &k) != nil || k.Version == "" {
		return k, false
	}
	if fi, err := os.Stat(s.keptPath()); err != nil || fi.Size() != k.Size {
		return k, false
	}
	return k, true
}

func (s *Server) readFetched() fetchedState {
	var f fetchedState
	if b, err := os.ReadFile(s.fetchedPath()); err == nil {
		json.Unmarshal(b, &f)
	}
	return f
}

func (s *Server) writeFetched(f fetchedState) {
	b, _ := json.Marshal(f)
	tmp := s.fetchedPath() + ".part"
	if os.WriteFile(tmp, b, 0o640) == nil {
		os.Rename(tmp, s.fetchedPath())
	}
}

/* spooled is a release arriving: into the spool, where the installer
 * stages it from, and into a copy kept to pass on -- both written as it
 * comes, and hashed. */
type spooled struct {
	s        *Server
	tmp, kep string
	f, k     *os.File
	h        hash.Hash
	n        int64
}

func (s *Server) openSpooled() (*spooled, error) {
	if err := os.MkdirAll(s.spoolDir(), 0o750); err != nil {
		return nil, err
	}
	sp := &spooled{s: s, tmp: s.spoolPath() + ".part", kep: s.keptPath() + ".part", h: sha256.New()}
	var err error
	if sp.f, err = os.OpenFile(sp.tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640); err != nil {
		return nil, err
	}
	if sp.k, err = os.OpenFile(sp.kep, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640); err != nil {
		sp.f.Close()
		os.Remove(sp.tmp)
		return nil, err
	}
	return sp, nil
}

func (sp *spooled) Write(p []byte) (int, error) {
	if _, err := sp.f.Write(p); err != nil {
		return 0, err
	}
	// The copy to pass on is a convenience: a full disk there does not stop the update here.
	if sp.k != nil {
		if _, err := sp.k.Write(p); err != nil {
			sp.k.Close()
			sp.k = nil
			os.Remove(sp.kep)
		}
	}
	sp.h.Write(p)
	sp.n += int64(len(p))
	return len(p), nil
}

func (sp *spooled) abort() {
	sp.f.Close()
	os.Remove(sp.tmp)
	if sp.k != nil {
		sp.k.Close()
	}
	os.Remove(sp.kep)
}

func (sp *spooled) sum() string { return hex.EncodeToString(sp.h.Sum(nil)) }

// finish puts the upload where the installer reads it.
func (sp *spooled) finish() error {
	sp.f.Close()
	if sp.k != nil {
		sp.k.Close()
	}
	if err := os.Rename(sp.tmp, sp.s.spoolPath()); err != nil {
		os.Remove(sp.tmp)
		os.Remove(sp.kep)
		return err
	}
	return nil
}

/* keep keeps the copy, once the installer has said what version it is;
 * dropped when it refused it. */
func (sp *spooled) keep(staged map[string]any, from string) {
	v, _ := staged["version"].(string)
	if ok, _ := staged["ok"].(bool); !ok || v == "" || sp.k == nil {
		os.Remove(sp.kep)
		return
	}
	if err := os.Rename(sp.kep, sp.s.keptPath()); err != nil {
		os.Remove(sp.kep)
		return
	}
	b, _ := json.Marshal(keptRelease{FactRelease: FactRelease{Version: v, Arch: runtime.GOARCH, Size: sp.n, SHA256: sp.sum()}, From: from})
	tmp := sp.s.keptMetaPath() + ".part"
	if os.WriteFile(tmp, b, 0o640) == nil {
		os.Rename(tmp, sp.s.keptMetaPath())
	}
}

// stageSpooled has the installer look at what is in the spool.
func (s *Server) stageSpooled(ctx context.Context, actor proto.Actor) (map[string]any, error) {
	var out map[string]any
	err := s.cfg.Broker.Call(ctx, "core.upgrade.stage", map[string]any{}, actor, &out)
	return out, err
}

/* upgradeView is what this panel's upgrade state says, read as far as
 * passing a release on needs. */
type upgradeView struct {
	Version string `json:"version"`
	Pending *struct {
		Version   string `json:"version"`
		Confirmed bool   `json:"confirmed"`
	} `json:"pending"`
	Staged *struct {
		Version string `json:"version"`
	} `json:"staged"`
	Unavailable string `json:"unavailable"`
}

func (s *Server) upgradeView(ctx context.Context) (upgradeView, error) {
	var v upgradeView
	if s.cfg.Broker == nil {
		return v, errors.New("no broker")
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := s.cfg.Broker.Call(cctx, "core.upgrade.state", map[string]any{}, proto.Actor{User: "fleet"}, &v)
	if err == nil && v.Unavailable != "" {
		err = errors.New(v.Unavailable)
	}
	return v, err
}

/* offeredRelease is the release this panel passes on: the one it runs,
 * kept, built for this kind of machine. */
func (s *Server) offeredRelease(ctx context.Context) *FactRelease {
	k, ok := s.readKept()
	if !ok || k.Version != s.cfg.Version || k.Arch != runtime.GOARCH {
		return nil
	}
	v, err := s.upgradeView(ctx)
	if err != nil || (v.Pending != nil && !v.Pending.Confirmed) {
		return nil
	}
	r := k.FactRelease
	return &r
}

// handleFleetRelease is GET /fleet/v1/release, for a panel this one shares accounts with.
func (s *Server) handleFleetRelease(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(peerCtxKey{}).(store.Peer)
	if p.Share != "accounts" {
		writeFleetErr(w, http.StatusForbidden, "not_sharing",
			"This panel passes its release only to panels it shares accounts with.")
		return
	}
	rel := s.offeredRelease(r.Context())
	if rel == nil {
		writeFleetErr(w, http.StatusNotFound, "no_release", "This panel has no release to pass on.")
		return
	}
	f, err := os.Open(s.keptPath())
	if err != nil {
		writeFleetErr(w, http.StatusNotFound, "no_release", "This panel has no release to pass on.")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Length", strconv.FormatInt(rel.Size, 10))
	w.Header().Set("X-Panel-Release", rel.Version)
	w.Header().Set("X-Panel-Release-Sha256", rel.SHA256)
	n, err := io.Copy(w, io.LimitReader(f, rel.Size))
	if err == nil && n == rel.Size {
		s.cfg.Logger.Printf("fleet: passed release %s on to %s", rel.Version, p.Name)
	}
}

// fleetFetch makes one GET of a paired panel, its body written to w as it comes.
func fleetFetch(ctx context.Context, conn *tls.Conn, path string, w io.Writer, max int64) (http.Header, int64, error) {
	used := false
	tr := &http.Transport{
		DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
			if used {
				return nil, errors.New("one request per connection")
			}
			used = true
			return conn, nil
		},
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+fleet.ServerName+path, nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error.Message != "" {
			return resp.Header, 0, errors.New(cleanText(e.Error.Message, 200))
		}
		return resp.Header, 0, fmt.Errorf("the other panel answered %s", resp.Status)
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, max+1))
	if err == nil && n > max {
		err = errors.New("what it sent is larger than any panel release")
	}
	return resp.Header, n, err
}

/* fetchRelease brings a paired panel's release here and stages it. The
 * person installs it, or not. */
func (s *Server) fetchRelease(ctx context.Context, f *fleetState, p store.Peer, rel FactRelease) (map[string]any, error) {
	sp, err := s.openSpooled()
	if err != nil {
		return nil, err
	}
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
		sp.abort()
		return nil, errors.New("its address is not known")
	}
	var hdr http.Header
	err = errors.New("it did not answer")
	for _, addr := range tries {
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		conn, _, derr := s.dialFleet(cctx, f, addr, p.Fingerprint)
		cancel()
		if derr != nil {
			err = derr
			continue
		}
		// A release over a slow link takes minutes; ten is the upload's own limit.
		fctx, fcancel := context.WithTimeout(ctx, uploadDeadline)
		hdr, _, err = fleetFetch(fctx, conn, "/fleet/v1/release", sp, upgrade.MaxRelease)
		fcancel()
		break
	}
	if err != nil {
		sp.abort()
		return nil, err
	}
	// What arrived is what it said it would send, and what it sends is what it said it has.
	switch {
	case hdr.Get("X-Panel-Release") != rel.Version:
		err = fmt.Errorf("it sent version %q, not %s", cleanText(hdr.Get("X-Panel-Release"), 40), rel.Version)
	case sp.n != rel.Size || !strings.EqualFold(sp.sum(), rel.SHA256) || !strings.EqualFold(hdr.Get("X-Panel-Release-Sha256"), rel.SHA256):
		err = errors.New("what arrived is not what it said it would send (its size or checksum differs)")
	}
	if err != nil {
		sp.abort()
		return nil, err
	}
	if err := sp.finish(); err != nil {
		return nil, err
	}
	out, err := s.stageSpooled(broker.WithTimeout(ctx, 10*time.Minute), proto.Actor{User: "fleet", RemoteAddr: "via " + p.Name})
	if err != nil {
		os.Remove(sp.kep)
		return nil, err
	}
	sp.keep(out, p.Name)
	return out, nil
}

/* releaseOffer is the newest release a panel this one shares accounts
 * with can pass on, newer than this one and for this kind of machine. */
// releaseFactsFresh is how old a panel's facts may be before it is asked again (a var for tests).
var releaseFactsFresh = time.Minute

type releaseOffer struct {
	Peer    store.Peer
	Release FactRelease
}

func (s *Server) releaseOffers(ctx context.Context, f *fleetState, ask bool) []releaseOffer {
	peers, err := s.cfg.Store.Peers(ctx)
	if err != nil {
		return nil
	}
	var out []releaseOffer
	for _, p := range peers {
		if p.Share != "accounts" {
			continue
		}
		var fa Facts
		if p.Facts != "" {
			json.Unmarshal([]byte(p.Facts), &fa)
		}
		if ask && time.Since(p.FactsAt) > releaseFactsFresh {
			var fresh Facts
			if s.askPeer(ctx, f, p, http.MethodGet, "/fleet/v1/facts", nil, &fresh) == nil {
				fa = fresh
				b, _ := json.Marshal(fresh)
				s.cfg.Store.PeerSeen(context.WithoutCancel(ctx), p.Fingerprint, cleanName(fresh.Name), "", string(b), time.Now())
			}
		}
		r := fa.Release
		if r == nil || r.Arch != runtime.GOARCH || r.Size <= 0 || r.Size > upgrade.MaxRelease ||
			len(r.SHA256) != 64 || pkgbundle.CompareVersions(r.Version, s.cfg.Version) <= 0 {
			continue
		}
		out = append(out, releaseOffer{Peer: p, Release: *r})
	}
	// The newest first.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && pkgbundle.CompareVersions(out[j].Release.Version, out[j-1].Release.Version) > 0; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

/* followReleases looks, now and then, for a newer release a panel this
 * one shares accounts with has; and fetches it, unless one is staged or
 * waiting to be kept here, or this version was turned down here. */
func (s *Server) followReleases(ctx context.Context, f *fleetState) {
	t := time.NewTimer(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.lookForRelease(ctx, f, "", false)
		t.Reset(2 * time.Minute)
	}
}

/* lookForRelease does one look. fp and asked: a person asked for that
 * panel's release (one turned down before, or to try again now). */
func (s *Server) lookForRelease(ctx context.Context, f *fleetState, fp string, asked bool) (map[string]any, error) {
	if !s.release.mu.TryLock() {
		return nil, errors.New("a release is being uploaded or fetched already")
	}
	defer s.release.mu.Unlock()
	v, err := s.upgradeView(ctx)
	if err != nil {
		return nil, err
	}
	if v.Pending != nil && !v.Pending.Confirmed {
		return nil, errors.New("an update here is waiting to be kept or undone first")
	}
	offers := s.releaseOffers(ctx, f, true)
	var o *releaseOffer
	for i := range offers {
		if fp == "" || offers[i].Peer.Fingerprint == fp {
			o = &offers[i]
			break
		}
	}
	if o == nil {
		if asked {
			return nil, errors.New("that panel has no newer release for this one")
		}
		return nil, nil
	}
	was := s.readFetched()
	if !asked {
		switch {
		case v.Staged != nil:
			return nil, nil // the person's own upload, or the one fetched already
		case was.Version == o.Release.Version && was.Declined:
			return nil, nil
		case was.Version == o.Release.Version && was.Problem != "" && time.Since(was.At) < 30*time.Minute:
			return nil, nil // tried lately; not every two minutes
		}
	}
	got, err := s.fetchRelease(ctx, f, o.Peer, o.Release)
	state := fetchedState{Version: o.Release.Version, From: o.Peer.Name, FromFP: o.Peer.Fingerprint, At: time.Now().UTC()}
	if err == nil {
		if ok, _ := got["ok"].(bool); !ok {
			p, _ := got["problem"].(string)
			err = errors.New(p)
		}
	}
	if err != nil {
		state.Problem = cleanText(err.Error(), 300)
		s.writeFetched(state)
		s.cfg.Logger.Printf("fleet: version %s from %s was not fetched: %v", o.Release.Version, o.Peer.Name, err)
		return nil, err
	}
	s.writeFetched(state)
	s.audit(ctx, store.AuditEntry{Actor: "-", Action: "core.upgrade.fetch", Target: o.Release.Version,
		Result: store.ResultOK, Detail: "from " + o.Peer.Name + ", staged to be installed when somebody here agrees",
		RemoteAddr: "via " + o.Peer.Name})
	s.addMoment(ctx, store.Moment{Source: "core", Kind: "change", Level: cards.LevelGood, Link: "maint",
		Text: "Version " + o.Release.Version + " is ready to install", Detail: "From " + o.Peer.Name + ", which runs it"})
	return got, nil
}

// --- this panel's endpoints -------------------------------------------------

/* handleUpgradeFromPanel is POST /api/upgrade/from-panel: fetch a paired
 * panel's release now (one turned down here before, or tried and failed). */
func (s *Server) handleUpgradeFromPanel(w http.ResponseWriter, r *http.Request) {
	f := s.fleetReady()
	if f == nil {
		httpx.Fail(w, http.StatusServiceUnavailable, "no_fleet", "This panel has no fleet identity.")
		return
	}
	var req struct {
		Fingerprint string `json:"fingerprint"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	got, err := s.lookForRelease(r.Context(), f, req.Fingerprint, true)
	if err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": err.Error()})
		return
	}
	httpx.JSON(w, http.StatusOK, got)
}

/* fromPanels is what the Version card says of the other panels: the
 * release staged here came from one; one has a newer release this panel
 * did not fetch (turned down, or it failed, and why). */
func (s *Server) fromPanels(ctx context.Context, staged string) map[string]any {
	f := s.fleetReady()
	if f == nil {
		return nil
	}
	out := map[string]any{}
	was := s.readFetched()
	if staged != "" && was.Version == staged && was.Problem == "" && !was.Site {
		out["staged_from"] = was.From
	}
	if offers := s.releaseOffers(ctx, f, false); len(offers) > 0 {
		o := offers[0]
		out["offer"] = map[string]any{"version": o.Release.Version, "from": o.Peer.Name, "fingerprint": o.Peer.Fingerprint,
			"declined": was.Version == o.Release.Version && was.Declined,
			"problem":  map[bool]string{true: was.Problem}[was.Version == o.Release.Version]}
	}
	return out
}
