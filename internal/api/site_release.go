package api

/* New versions from the download site (1.174.0; design/appliances.md,
 * decisions 319-322).
 *
 * Once a day this panel asks the download site -- the bucket the images
 * and releases are published in, update_url -- what its newest version
 * is. The answer is latest.json, signed (latest.json.sig) by the key that
 * stays on the build machine; a panel checks the signature with the key
 * built into it (internal/relsign) before it believes a word. Newer than
 * this one, and built for this kind of machine: the release is fetched,
 * its size and SHA-256 checked against the signed index, and staged
 * exactly as an upload is. Installing it is the person's: the usual
 * Install, the usual window, the usual Keep.
 *
 * Every panel looks for itself (decision 322); passing a release between
 * panels that share accounts goes on beside it. The daily look can be
 * switched off on Maintenance, and "Check now" looks at once. A version
 * cleared here is not fetched again by itself, as with another panel's.
 */

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	"panel/internal/cards"
	"panel/internal/httpx"
	"panel/internal/pkgbundle"
	"panel/internal/relsign"
	"panel/internal/store"
	"panel/internal/upgrade"
)

// siteIndexMax is the most latest.json, or its signature, may be.
const siteIndexMax = 64 << 10

// siteEvery is how often the download site is asked; siteRetry, after a failure.
const (
	siteEvery = 24 * time.Hour
	siteRetry = 6 * time.Hour
)

// siteIndex is latest.json: the newest version, each architecture's release.
type siteIndex struct {
	Version string                   `json:"version"`
	Files   map[string]siteIndexFile `json:"files"`
}

type siteIndexFile struct {
	File   string `json:"file"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

/* siteState is what this panel knows of the download site, kept in the
 * spool beside what was fetched: whether to look each day, when it last
 * did, and what it found. */
type siteState struct {
	Off     bool      `json:"off,omitempty"`
	Tried   time.Time `json:"tried,omitempty"`
	OK      bool      `json:"ok,omitempty"`
	Latest  string    `json:"latest,omitempty"`
	Problem string    `json:"problem,omitempty"`
}

func (s *Server) sitePath() string { return filepath.Join(s.spoolDir(), "site.json") }

func (s *Server) readSite() siteState {
	var st siteState
	if b, err := os.ReadFile(s.sitePath()); err == nil {
		json.Unmarshal(b, &st)
	}
	return st
}

/* updateSite changes what is kept of the download site, one change at a
 * time: the switch and a look in progress each write it. */
func (s *Server) updateSite(change func(*siteState)) error {
	s.siteMu.Lock()
	defer s.siteMu.Unlock()
	st := s.readSite()
	change(&st)
	if err := os.MkdirAll(s.spoolDir(), 0o750); err != nil {
		return err
	}
	b, _ := json.Marshal(st)
	tmp := s.sitePath() + ".part"
	if err := os.WriteFile(tmp, b, 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, s.sitePath())
}

// siteKey is the key releases are checked with: a test's, or the one built in.
func (s *Server) siteKey() (ed25519.PublicKey, error) {
	if s.cfg.ReleaseKey != nil {
		return s.cfg.ReleaseKey, nil
	}
	return relsign.Key()
}

func (s *Server) siteClient() *http.Client {
	if s.cfg.SiteClient != nil {
		return s.cfg.SiteClient
	}
	return http.DefaultClient
}

// siteFirst is how long after starting the first look waits: five minutes, or a test's.
func (s *Server) siteFirst() time.Duration {
	if s.cfg.SiteFirst > 0 {
		return s.cfg.SiteFirst
	}
	return 5 * time.Minute
}

// siteTick looks at the download site when the daily look is due.
func (s *Server) siteTick(ctx context.Context) {
	if s.siteDue(time.Now()) {
		s.lookOnSite(ctx, false)
	}
}

// siteDue says whether the daily look is due.
func (s *Server) siteDue(now time.Time) bool {
	st := s.readSite()
	if st.Off || s.cfg.UpdateURL == "" {
		return false
	}
	if _, err := s.siteKey(); err != nil {
		return false
	}
	wait := siteEvery
	if !st.OK {
		wait = siteRetry
	}
	return st.Tried.IsZero() || now.Sub(st.Tried) >= wait
}

// siteGet fetches one small file from the download site.
func (s *Server) siteGet(ctx context.Context, name string, w io.Writer, max int64) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(s.cfg.UpdateURL, "/")+"/"+name, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "panel/"+s.cfg.Version)
	resp, err := s.siteClient().Do(req)
	if err != nil {
		return 0, errors.New("the download site did not answer")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("the download site answered %s for %s", resp.Status, name)
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, max+1))
	if err == nil && n > max {
		err = fmt.Errorf("%s is larger than it can be", name)
	}
	return n, err
}

// releaseFile is a release's name as release.sh makes it, and nothing with a path in it.
var releaseFile = regexp.MustCompile(`^panel-[0-9][0-9A-Za-z.+~-]*-linux-[a-z0-9]+\.tar\.gz$`)

/* siteLatest reads latest.json and believes it only when its signature is
 * the build machine's. */
func (s *Server) siteLatest(ctx context.Context) (siteIndex, error) {
	var idx siteIndex
	key, err := s.siteKey()
	if err != nil {
		return idx, err
	}
	var body, sig bytes.Buffer
	cctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if _, err := s.siteGet(cctx, "latest.json", &body, siteIndexMax); err != nil {
		return idx, err
	}
	if _, err := s.siteGet(cctx, "latest.json.sig", &sig, siteIndexMax); err != nil {
		return idx, err
	}
	if err := relsign.Verify(key, body.Bytes(), sig.String()); err != nil {
		return idx, errors.New("the download site's list of versions was refused: " + err.Error())
	}
	if err := json.Unmarshal(body.Bytes(), &idx); err != nil || idx.Version == "" {
		return idx, errors.New("the download site's list of versions cannot be read")
	}
	return idx, nil
}

/* siteFetch brings the release named in a signed index here and stages it. */
func (s *Server) siteFetch(ctx context.Context, idx siteIndex, f siteIndexFile) (map[string]any, error) {
	if !releaseFile.MatchString(f.File) || f.Size <= 0 || f.Size > upgrade.MaxRelease || len(f.SHA256) != 64 {
		return nil, errors.New("the download site names its release oddly")
	}
	sp, err := s.openSpooled()
	if err != nil {
		return nil, err
	}
	fctx, cancel := context.WithTimeout(ctx, uploadDeadline)
	_, err = s.siteGet(fctx, f.File, sp, upgrade.MaxRelease)
	cancel()
	if err == nil && (sp.n != f.Size || !strings.EqualFold(sp.sum(), f.SHA256)) {
		err = errors.New("what arrived is not the release the download site's signed list names (its size or checksum differs)")
	}
	if err != nil {
		sp.abort()
		return nil, err
	}
	if err := sp.finish(); err != nil {
		return nil, err
	}
	out, err := s.stageSpooled(broker.WithTimeout(ctx, 10*time.Minute), proto.Actor{User: "updates", RemoteAddr: "the download site"})
	if err != nil {
		os.Remove(sp.kep)
		return nil, err
	}
	if v, _ := out["version"].(string); out["ok"] == true && v != idx.Version {
		/* The signed list said one version and the release is another:
		 * it is not what was signed for, so it is not left staged. */
		s.stageDiscard(ctx)
		os.Remove(sp.kep)
		return nil, fmt.Errorf("the release is version %s, not the %s the signed list names", cleanText(v, 40), idx.Version)
	}
	sp.keep(out, "")
	return out, nil
}

func (s *Server) stageDiscard(ctx context.Context) {
	var out map[string]any
	s.cfg.Broker.Call(broker.WithTimeout(ctx, time.Minute), "core.upgrade.discard", map[string]any{}, proto.Actor{User: "updates"}, &out)
}

/* lookOnSite does one look. asked: a person pressed Check now, which
 * looks even when the daily look is off, and fetches a version cleared
 * here before. What it says is for that person. */
func (s *Server) lookOnSite(ctx context.Context, asked bool) (map[string]any, error) {
	st := s.readSite()
	if !asked && st.Off {
		return nil, nil
	}
	if s.cfg.UpdateURL == "" {
		return nil, errors.New("this panel has no download site to look at (update_url)")
	}
	if _, err := s.siteKey(); err != nil {
		return nil, err
	}
	if !s.release.mu.TryLock() {
		return nil, errors.New("a release is being uploaded or fetched already")
	}
	defer s.release.mu.Unlock()

	idx, err := s.siteLatest(ctx)
	if err != nil {
		return nil, s.siteProblem(err)
	}
	s.updateSite(func(st *siteState) { st.Tried, st.OK, st.Problem, st.Latest = time.Now().UTC(), true, "", idx.Version })

	if pkgbundle.CompareVersions(idx.Version, s.cfg.Version) <= 0 {
		return map[string]any{"ok": true, "latest": idx.Version, "up_to_date": true}, nil
	}
	f, ok := idx.Files[runtime.GOARCH]
	if !ok {
		return nil, s.siteProblem(fmt.Errorf("version %s is not built for this kind of machine (%s) yet", idx.Version, runtime.GOARCH))
	}
	v, err := s.upgradeView(ctx)
	if err != nil {
		return nil, err
	}
	if v.Pending != nil && !v.Pending.Confirmed {
		return nil, errors.New("an update here is waiting to be kept or undone first")
	}
	was := s.readFetched()
	if v.Staged != nil && v.Staged.Version == idx.Version {
		return map[string]any{"ok": true, "latest": idx.Version, "version": idx.Version, "ready": true}, nil
	}
	if !asked && (v.Staged != nil || (was.Version == idx.Version && was.Declined)) {
		// Somebody's own upload, or another panel's, is waiting; or this one was cleared here.
		return nil, nil
	}
	got, err := s.siteFetch(ctx, idx, f)
	if err == nil {
		if ok, _ := got["ok"].(bool); !ok {
			p, _ := got["problem"].(string)
			err = errors.New(p)
		}
	}
	if err != nil {
		return nil, s.siteProblem(fmt.Errorf("version %s was not fetched: %v", idx.Version, err))
	}
	s.writeFetched(fetchedState{Version: idx.Version, Site: true, At: time.Now().UTC()})
	s.audit(ctx, store.AuditEntry{Actor: "-", Action: "core.upgrade.fetch", Target: idx.Version, Result: store.ResultOK,
		Detail: "from the download site, its signature checked; staged to be installed when somebody here agrees", RemoteAddr: "the download site"})
	s.addMoment(ctx, store.Moment{Source: "core", Kind: "change", Level: cards.LevelGood, Link: "maint",
		Text: "Version " + idx.Version + " is ready to install", Detail: "From the download site"})
	got["latest"] = idx.Version
	return got, nil
}

func (s *Server) siteProblem(err error) error {
	s.updateSite(func(st *siteState) {
		st.Tried, st.OK, st.Problem = time.Now().UTC(), false, cleanText(err.Error(), 300)
	})
	s.cfg.Logger.Printf("updates: %v", err)
	return err
}

/* siteView is what the Version card says of the download site. */
func (s *Server) siteView(staged string) map[string]any {
	st := s.readSite()
	out := map[string]any{"on": !st.Off, "address": s.cfg.UpdateURL != ""}
	if _, err := s.siteKey(); err != nil {
		out["unavailable"] = err.Error()
	} else if s.cfg.UpdateURL == "" {
		out["unavailable"] = "this panel has no download site to look at"
	}
	if !st.Tried.IsZero() {
		out["checked_at"] = st.Tried
	}
	if st.Latest != "" {
		out["latest"] = st.Latest
	}
	if st.Problem != "" {
		out["problem"] = st.Problem
	}
	if was := s.readFetched(); staged != "" && was.Site && was.Version == staged {
		out["staged"] = true
	}
	return out
}

/* handleUpgradeCheck is POST /api/upgrade/check: look at the download site now. */
func (s *Server) handleUpgradeCheck(w http.ResponseWriter, r *http.Request) {
	got, err := s.lookOnSite(r.Context(), true)
	if err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": err.Error()})
		return
	}
	httpx.JSON(w, http.StatusOK, got)
}

/* handleUpgradeSite is POST /api/upgrade/site {on}: the daily look, on or off. */
func (s *Server) handleUpgradeSite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		On *bool `json:"on"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	if req.On == nil {
		httpx.Fail(w, http.StatusBadRequest, "bad_request", "Say whether to look: on, true or false.")
		return
	}
	if err := s.updateSite(func(st *siteState) { st.Off = !*req.On }); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	s.audit(r.Context(), store.AuditEntry{Actor: httpx.User(r.Context()).Username, Action: "core.upgrade.site",
		Target: map[bool]string{true: "on", false: "off"}[*req.On], Result: store.ResultOK,
		Detail:     map[bool]string{true: "looks at the download site each day", false: "does not look at the download site by itself"}[*req.On],
		RemoteAddr: s.clientIP(r)})
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "on": *req.On})
}
