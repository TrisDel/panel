package api

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/relsign"
)

/* The download site of a test (1.174.0): latest.json signed by a key of
 * the test's, and the releases it names. */
type fakeSite struct {
	mu    sync.Mutex
	files map[string][]byte
	asked []string
	ts    *httptest.Server
	priv  ed25519.PrivateKey
	pub   ed25519.PublicKey
}

func newFakeSite(t *testing.T) *fakeSite {
	t.Helper()
	fs := &fakeSite{files: map[string][]byte{}}
	fs.pub, fs.priv, _ = ed25519.GenerateKey(rand.Reader)
	fs.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fs.mu.Lock()
		defer fs.mu.Unlock()
		name := strings.TrimPrefix(r.URL.Path, "/dl/")
		fs.asked = append(fs.asked, name)
		b, ok := fs.files[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(fs.ts.Close)
	return fs
}

// publish puts a release on the site and a list naming it, signed by key.
func (fs *fakeSite) publish(t *testing.T, version string, tarball []byte, key ed25519.PrivateKey, edit func(*siteIndex)) {
	t.Helper()
	sum := sha256.Sum256(tarball)
	file := "panel-" + version + "-linux-" + runtime.GOARCH + ".tar.gz"
	idx := siteIndex{Version: version, Files: map[string]siteIndexFile{
		runtime.GOARCH: {File: file, Size: int64(len(tarball)), SHA256: hex.EncodeToString(sum[:])}}}
	if edit != nil {
		edit(&idx)
	}
	b, _ := json.Marshal(idx)
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.files[file] = tarball
	fs.files["latest.json"] = b
	fs.files["latest.json.sig"] = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, b)) + "\n")
}

func (fs *fakeSite) fetched(name string) int {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	n := 0
	for _, a := range fs.asked {
		if a == name {
			n++
		}
	}
	return n
}

func sitePanel(t *testing.T, version string, fs *fakeSite) (*testPanel, *fakeUpgrades) {
	t.Helper()
	fu := &fakeUpgrades{dir: t.TempDir(), version: version}
	p := mkTestPanelWith(t, func(c *Config) {
		c.Version, c.UpgradeDir, c.Broker = version, fu.dir, fakeUpgradeBroker(t, fu)
		c.UpdateURL, c.ReleaseKey, c.SiteClient = fs.ts.URL+"/dl/", fs.pub, fs.ts.Client()
	})
	return p, fu
}

/* A newer version on the download site, its list signed by the build
 * machine's key: fetched, checked against that list, staged and said,
 * once a day; installing is the person's. Cleared here, it is not fetched
 * again by itself; Check now does. */
func TestANewVersionOnTheDownloadSiteIsFetchedCheckedAndOffered(t *testing.T) {
	fs := newFakeSite(t)
	p, fu := sitePanel(t, "1.173.1", fs)
	ctx := context.Background()
	tarball := releaseTarball(t, "1.174.0")
	fs.publish(t, "1.174.0", tarball, fs.priv, nil)

	now := time.Now()
	if !p.srv.siteDue(now) {
		t.Fatal("never looked, and not due")
	}
	got, err := p.srv.lookOnSite(ctx, false)
	if err != nil || got["ok"] != true || got["version"] != "1.174.0" || fu.staged != "1.174.0" {
		t.Fatalf("the daily look: %v %v (staged %q)", got, err, fu.staged)
	}
	if was := p.srv.readFetched(); !was.Site || was.Version != "1.174.0" || was.From != "" {
		t.Fatalf("what was fetched: %+v", was)
	}
	if k, ok := p.srv.readKept(); !ok || k.Version != "1.174.0" || k.Size != int64(len(tarball)) {
		t.Fatalf("not kept to pass on: %+v %v", k, ok)
	}
	// Said: on the Version card, and in Activity.
	code, out := p.c.do("GET", "/api/upgrade", "")
	site, _ := out["site"].(map[string]any)
	if code != 200 || site["staged"] != true || site["latest"] != "1.174.0" || site["on"] != true || site["problem"] != nil || site["checked_at"] == nil {
		t.Fatalf("the card: %d %v", code, out)
	}
	if pn, _ := out["panels"].(map[string]any); pn != nil && pn["staged_from"] != nil {
		t.Fatalf("the download site is not a panel: %v", pn)
	}
	ms, _ := p.st.ListMoments(ctx, 10)
	if len(ms) == 0 || ms[0].Text != "Version 1.174.0 is ready to install" || ms[0].Detail != "From the download site" || ms[0].Link != "maint" {
		t.Fatalf("Activity: %+v", ms)
	}

	// Once a day: not again an hour later, again after a day.
	if p.srv.siteDue(now.Add(time.Hour)) || !p.srv.siteDue(now.Add(siteEvery+time.Minute)) {
		t.Error("the daily look is not daily")
	}
	// Looked again, with it staged: not fetched again.
	if got, err := p.srv.lookOnSite(ctx, false); err != nil || got["ready"] != true || fu.stages != 1 {
		t.Fatalf("looked again: %v %v (%d stages)", got, err, fu.stages)
	}

	// Cleared here: turned down, not fetched by itself; Check now fetches it.
	if code, _ := p.c.do("POST", "/api/upgrade/discard", "{}"); code != 200 {
		t.Fatal(code)
	}
	if was := p.srv.readFetched(); !was.Declined {
		t.Fatalf("clearing it did not turn it down: %+v", was)
	}
	if got, err := p.srv.lookOnSite(ctx, false); got != nil || err != nil || fu.stages != 1 {
		t.Fatalf("a version cleared here was fetched again by itself: %v %v", got, err)
	}
	code, out = p.c.do("POST", "/api/upgrade/check", "{}")
	if code != 200 || out["ok"] != true || out["version"] != "1.174.0" || fu.stages != 2 {
		t.Fatalf("Check now: %d %v (%d stages)", code, out, fu.stages)
	}

	// Somebody's own upload waiting: the daily look leaves it alone, and the card does not call it the site's.
	fu.mu.Lock()
	fu.staged = "1.173.9"
	fu.mu.Unlock()
	if _, out := p.c.do("GET", "/api/upgrade", ""); out["site"].(map[string]any)["staged"] != nil {
		t.Fatalf("an upload said to be from the download site: %v", out["site"])
	}
	fs.publish(t, "1.174.1", releaseTarball(t, "1.174.1"), fs.priv, nil)
	if got, err := p.srv.lookOnSite(ctx, false); got != nil || err != nil || fu.staged != "1.173.9" {
		t.Fatalf("an upload was replaced: %v %v %q", got, err, fu.staged)
	}
	// Not while an update waits to be kept.
	fu.mu.Lock()
	fu.staged, fu.pending = "", map[string]any{"version": "1.174.0", "confirmed": false}
	fu.mu.Unlock()
	if _, err := p.srv.lookOnSite(ctx, true); err == nil || !strings.Contains(err.Error(), "waiting to be kept") {
		t.Fatalf("fetched while an update waits to be kept: %v", err)
	}
	// Up to date: nothing to fetch.
	fu.mu.Lock()
	fu.pending = nil
	fu.mu.Unlock()
	fs.publish(t, "1.173.1", releaseTarball(t, "1.173.1"), fs.priv, nil)
	if got, err := p.srv.lookOnSite(ctx, false); err != nil || got["up_to_date"] != true || fs.fetched("panel-1.173.1-linux-"+runtime.GOARCH+".tar.gz") != 0 {
		t.Fatalf("up to date: %v %v", got, err)
	}
}

/* What the download site says is believed only when the build machine's
 * key signed it, and what arrives only when it is what that list names. */
func TestWhatTheDownloadSiteSaysIsBelievedOnlyWhenSigned(t *testing.T) {
	fs := newFakeSite(t)
	p, fu := sitePanel(t, "1.173.1", fs)
	ctx := context.Background()
	file := "panel-1.174.0-linux-" + runtime.GOARCH + ".tar.gz"
	tarball := releaseTarball(t, "1.174.0")
	_, other, _ := ed25519.GenerateKey(rand.Reader)

	refused := func(what, want string) {
		t.Helper()
		before := fs.fetched(file)
		_, err := p.srv.lookOnSite(ctx, true)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v", what, err)
		}
		if fu.staged != "" {
			t.Fatalf("%s: staged %q", what, fu.staged)
		}
		if st := p.srv.readSite(); st.OK || !strings.Contains(st.Problem, want) {
			t.Fatalf("%s: not said: %+v", what, st)
		}
		if strings.Contains(want, "signature") && fs.fetched(file) != before {
			t.Fatalf("%s: the release was fetched on an unsigned list", what)
		}
	}
	fs.publish(t, "1.174.0", tarball, other, nil)
	refused("signed by another key", "not panel's")
	now := time.Now()
	if p.srv.siteDue(now.Add(time.Hour)) || !p.srv.siteDue(now.Add(siteRetry+time.Minute)) {
		t.Error("after a failure, not tried again in six hours")
	}

	_, out := p.c.do("GET", "/api/upgrade", "")
	if site, _ := out["site"].(map[string]any); site == nil || !strings.Contains(fmt.Sprint(site["problem"]), "not panel's") {
		t.Fatalf("the problem is not on the card: %v", out["site"])
	}
	// Signed, and still not believed: a list with no version; one too large to be one.
	fs.publish(t, "1.174.0", tarball, fs.priv, func(i *siteIndex) { i.Version = "" })
	refused("a list with no version", "cannot be read")
	fs.publish(t, "1.174.0", tarball, fs.priv, nil)
	fs.mu.Lock()
	big := append([]byte{}, fs.files["latest.json"]...)
	big = append(big[:len(big)-1], []byte(`,"pad":"`+strings.Repeat("x", siteIndexMax)+`"}`)...)
	fs.files["latest.json"] = big
	fs.files["latest.json.sig"] = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(fs.priv, big)))
	fs.mu.Unlock()
	refused("a list larger than any", "larger than it can be")
	// One look at a time: a fetch or an upload under way, and Check now says so.
	p.srv.release.mu.Lock()
	if _, err := p.srv.lookOnSite(ctx, true); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("a look while a release arrives: %v", err)
	}
	p.srv.release.mu.Unlock()

	fs.publish(t, "1.174.0", tarball, fs.priv, nil)
	fs.mu.Lock()
	fs.files["latest.json"] = []byte(strings.Replace(string(fs.files["latest.json"]), "1.174.0", "1.174.9", 1))
	fs.mu.Unlock()
	refused("changed after it was signed", "not panel's")
	fs.mu.Lock()
	fs.files["latest.json.sig"] = []byte("??")
	fs.mu.Unlock()
	refused("a signature that is none", "not a signature")
	fs.mu.Lock()
	delete(fs.files, "latest.json.sig")
	fs.mu.Unlock()
	refused("no signature", "404")

	fs.publish(t, "1.174.0", tarball, fs.priv, func(i *siteIndex) {
		f := i.Files[runtime.GOARCH]
		f.SHA256 = strings.Repeat("0", 64)
		i.Files[runtime.GOARCH] = f
	})
	refused("a release not the one signed for", "size or checksum differs")
	fs.publish(t, "1.174.0", releaseTarball(t, "1.175.0"), fs.priv, nil)
	refused("a release of another version", "not the 1.174.0 the signed list names")
	if _, err := os.Stat(p.srv.keptPath()); err == nil {
		t.Error("a release refused was kept to pass on")
	}
	fs.publish(t, "1.174.0", tarball, fs.priv, func(i *siteIndex) {
		f := i.Files[runtime.GOARCH]
		f.File = "../" + f.File
		i.Files[runtime.GOARCH] = f
	})
	refused("a name with a path in it", "names its release oddly")
	fs.publish(t, "1.174.0", tarball, fs.priv, func(i *siteIndex) {
		i.Files = map[string]siteIndexFile{"riscv": i.Files[runtime.GOARCH]}
	})
	refused("built for another machine only", "not built for this kind of machine")

	// And then a good one: taken, and the problem goes.
	fs.publish(t, "1.174.0", tarball, fs.priv, nil)
	if got, err := p.srv.lookOnSite(ctx, false); err != nil || fu.staged != "1.174.0" {
		t.Fatalf("a good list after bad ones: %v %v", got, err)
	}
	if st := p.srv.readSite(); !st.OK || st.Problem != "" {
		t.Fatalf("the problem stays: %+v", st)
	}
}

/* The daily look can be switched off; Check now looks anyway. Only an
 * administrator's. Without an address or a key, nothing is fetched. */
func TestTheDailyLookCanBeTurnedOffAndCheckNowStillLooks(t *testing.T) {
	fs := newFakeSite(t)
	p, fu := sitePanel(t, "1.173.1", fs)
	ctx := context.Background()
	fs.publish(t, "1.174.0", releaseTarball(t, "1.174.0"), fs.priv, nil)

	if code, out := p.c.do("POST", "/api/upgrade/site", `{"on":false}`); code != 200 || out["on"] != false {
		t.Fatalf("off: %d %v", code, out)
	}
	if p.srv.siteDue(time.Now()) {
		t.Error("due while off")
	}
	if got, err := p.srv.lookOnSite(ctx, false); got != nil || err != nil || len(fs.asked) != 0 {
		t.Fatalf("looked while off: %v %v %v", got, err, fs.asked)
	}
	_, out := p.c.do("GET", "/api/upgrade", "")
	if site, _ := out["site"].(map[string]any); site["on"] != false {
		t.Fatalf("the card: %v", out["site"])
	}
	if code, out := p.c.do("POST", "/api/upgrade/check", "{}"); code != 200 || out["version"] != "1.174.0" || fu.staged != "1.174.0" {
		t.Fatalf("Check now while off: %d %v", code, out)
	}
	if st := p.srv.readSite(); !st.Off {
		t.Error("Check now switched the daily look back on")
	}
	if code, _ := p.c.do("POST", "/api/upgrade/site", `{"on":true}`); code != 200 || p.srv.readSite().Off {
		t.Fatal("not back on")
	}
	if code, _ := p.c.do("POST", "/api/upgrade/site", `{}`); code != 400 {
		t.Errorf("neither on nor off: %d", code)
	}
	p.c.signIn("watcher", "watcher pass 1")
	for _, path := range []string{"/api/upgrade/site", "/api/upgrade/check"} {
		if code, _ := p.c.do("POST", path, `{"on":false}`); code != 403 {
			t.Errorf("%s by a non-administrator: %d", path, code)
		}
	}

	// No address: nothing to look at, and said.
	p.srv.cfg.UpdateURL = ""
	if p.srv.siteDue(time.Now().Add(48 * time.Hour)) {
		t.Error("due with no address")
	}
	if _, err := p.srv.lookOnSite(ctx, true); err == nil || !strings.Contains(err.Error(), "no download site") {
		t.Errorf("no address: %v", err)
	}
	if v := p.srv.siteView(""); v["address"] != false || v["unavailable"] == nil {
		t.Errorf("no address on the card: %v", v)
	}
	// No key built in: nothing fetched, and said. (Only where this tree has none.)
	if _, err := relsign.Key(); errors.Is(err, relsign.ErrNoKey) {
		p.srv.cfg.UpdateURL, p.srv.cfg.ReleaseKey = fs.ts.URL+"/dl/", nil
		if p.srv.siteDue(time.Now().Add(48 * time.Hour)) {
			t.Error("due with no key")
		}
		if _, err := p.srv.lookOnSite(ctx, true); !errors.Is(err, relsign.ErrNoKey) {
			t.Errorf("no key: %v", err)
		}
		if v := p.srv.siteView(""); v["unavailable"] != relsign.ErrNoKey.Error() {
			t.Errorf("no key on the card: %v", v)
		}
	}
}

/* The look starts by itself, a while after the panel does; not when it is
 * switched off. */
func TestTheDailyLookStartsByItself(t *testing.T) {
	for _, off := range []bool{false, true} {
		fs := newFakeSite(t)
		p, fu := sitePanel(t, "1.173.1", fs)
		fs.publish(t, "1.174.0", releaseTarball(t, "1.174.0"), fs.priv, nil)
		if off {
			p.srv.updateSite(func(st *siteState) { st.Off = true })
		}
		p.srv.cfg.SiteFirst = 20 * time.Millisecond
		hk, stop := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { p.srv.Housekeeping(hk); close(done) }()
		staged := func() string {
			fu.mu.Lock()
			defer fu.mu.Unlock()
			return fu.staged
		}
		for i := 0; i < 100 && staged() == ""; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		if off {
			time.Sleep(100 * time.Millisecond)
		}
		stop()
		<-done
		if got := staged(); (got == "1.174.0") == off {
			t.Errorf("off %v: staged %q", off, got)
		}
	}
}
