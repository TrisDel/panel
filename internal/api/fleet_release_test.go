package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	bserver "panel/internal/broker/server"
	"panel/internal/store"
)

/* One update for every panel (1.120.0): a fake installer per panel, which
 * stages what is in the spool by reading the panel-<version> directory a
 * release unpacks to, and says what is pending and staged. */
type fakeUpgrades struct {
	mu      sync.Mutex
	dir     string // the panel's upgrade_dir
	version string
	pending map[string]any
	staged  string
	stages  int
}

func (f *fakeUpgrades) state() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]any{"version": f.version, "pending": f.pending}
	if f.staged != "" {
		out["staged"] = map[string]any{"version": f.staged, "files": 1, "plan": map[string]any{"changed": []string{"bin/panel-api"}}}
	}
	return out
}

func (f *fakeUpgrades) stage() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stages++
	spool := filepath.Join(f.dir, "spool", "incoming.tar.gz")
	defer os.Remove(spool)
	fh, err := os.Open(spool)
	if err != nil {
		return map[string]any{"ok": false, "problem": "there is no uploaded release to look at"}
	}
	defer fh.Close()
	gz, err := gzip.NewReader(fh)
	if err != nil {
		return map[string]any{"ok": false, "problem": "that is not a release"}
	}
	h, err := tar.NewReader(gz).Next()
	if err != nil || !strings.HasPrefix(h.Name, "panel-") {
		return map[string]any{"ok": false, "problem": "that is not a release"}
	}
	f.staged = strings.TrimSuffix(strings.TrimPrefix(h.Name, "panel-"), "/")
	return map[string]any{"ok": true, "version": f.staged}
}

func fakeUpgradeBroker(t *testing.T, f *fakeUpgrades) *broker.Client {
	t.Helper()
	reg := bserver.NewRegistry()
	reg.Add(&bserver.Verb{Name: "core.upgrade.state", Module: "core",
		Run: func(context.Context, proto.Request) (any, error) { return f.state(), nil }})
	reg.Add(&bserver.Verb{Name: "core.upgrade.stage", Module: "core",
		Run: func(context.Context, proto.Request) (any, error) { return f.stage(), nil }})
	reg.Add(&bserver.Verb{Name: "core.upgrade.discard", Module: "core", Mutates: true,
		Run: func(context.Context, proto.Request) (any, error) {
			f.mu.Lock()
			f.staged = ""
			f.mu.Unlock()
			return map[string]any{"ok": true}, nil
		}})
	dir, _ := os.MkdirTemp("", "brk")
	t.Cleanup(func() { os.RemoveAll(dir) })
	aud, _ := bserver.NewAuditor(filepath.Join(dir, "audit.log"))
	srv, err := bserver.New(bserver.Config{SocketPath: filepath.Join(dir, "b.sock"), SocketGroup: -1,
		Registry: reg, Auditor: aud, Logger: log.New(io.Discard, "", 0),
		Callers: []bserver.Caller{{UID: uint32(os.Getuid()), Module: "core"}}})
	if err != nil {
		t.Fatal(err)
	}
	srv.Listen()
	go srv.Serve()
	t.Cleanup(func() { srv.Close() })
	c := broker.NewClient(filepath.Join(dir, "b.sock"), 5*time.Second)
	t.Cleanup(func() { c.Close() })
	return c
}

// releaseTarball is a release as far as the fake installer reads one.
func releaseTarball(t *testing.T, version string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "panel-" + version + "/", Typeflag: tar.TypeDir, Mode: 0o755})
	body := []byte(strings.Repeat("a panel release ", 4096))
	tw.WriteHeader(&tar.Header{Name: "panel-" + version + "/bin/panel-api", Mode: 0o755, Size: int64(len(body))})
	tw.Write(body)
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func upgradePanel(t *testing.T, version string) (*testPanel, *fakeUpgrades) {
	t.Helper()
	fu := &fakeUpgrades{dir: t.TempDir(), version: version}
	p := mkTestPanelWith(t, func(c *Config) {
		c.Version, c.UpgradeDir, c.Broker = version, fu.dir, fakeUpgradeBroker(t, fu)
	})
	return p, fu
}

func (p *testPanel) upload(t *testing.T, tarball []byte) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/upgrade/upload", bytes.NewReader(tarball))
	req.Header.Set("Content-Type", "application/gzip")
	req.RemoteAddr = "192.168.1.20:5000"
	if p.c.cookie != nil {
		req.AddCookie(p.c.cookie)
	}
	req.Header.Set("X-CSRF-Token", p.c.csrf)
	w := httptest.NewRecorder()
	p.srv.Handler().ServeHTTP(w, req)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != 200 {
		t.Fatalf("upload: %d %s", w.Code, w.Body.String())
	}
	return out
}

/* Updated from an upload, a panel passes the same release to a panel it
 * shares accounts with: fetched over the paired link, checked, staged, and
 * said; installing is the person's. Not before it is kept here, not to a
 * panel that only sees, not for another kind of machine, not if what
 * arrives is not what was said; and one turned down there is fetched again
 * only when asked. */
func TestAnUpdateIsPassedToAPanelSharingAccounts(t *testing.T) {
	was := releaseFactsFresh
	releaseFactsFresh = 0
	t.Cleanup(func() { releaseFactsFresh = was })
	a, fa := upgradePanel(t, "1.120.0")
	b, fb := upgradePanel(t, "1.119.1")
	ctx := context.Background()
	tarball := releaseTarball(t, "1.120.0")

	// A's upload: staged there, and kept to pass on.
	if out := a.upload(t, tarball); out["ok"] != true || out["version"] != "1.120.0" {
		t.Fatalf("A's upload: %v", out)
	}
	k, ok := a.srv.readKept()
	if !ok || k.Version != "1.120.0" || k.Size != int64(len(tarball)) || k.Arch != runtime.GOARCH {
		t.Fatalf("kept: %+v %v", k, ok)
	}
	if a.srv.offeredRelease(ctx) == nil {
		t.Fatal("A runs 1.120.0, kept, and offers nothing")
	}
	// Not while it waits to be kept: it may still undo itself.
	fa.mu.Lock()
	fa.pending = map[string]any{"version": "1.120.0", "confirmed": false}
	fa.mu.Unlock()
	if a.srv.offeredRelease(ctx) != nil {
		t.Error("offered before it was kept")
	}
	fa.mu.Lock()
	fa.pending = nil
	fa.mu.Unlock()

	look := func(asked bool) (map[string]any, error) {
		return b.srv.lookForRelease(ctx, b.srv.fleetReady(), "", asked)
	}
	// Paired, seeing only: nothing is fetched; and A refuses B's asking even if B's side says it shares.
	pairPanels(t, a, b)
	if got, err := look(false); got != nil || err != nil || fb.stages != 0 {
		t.Fatalf("fetched from a panel that only sees: %v %v", got, err)
	}
	b.st.SetPeerShare(ctx, a.fp(), "accounts")
	if _, err := look(true); err == nil || !strings.Contains(err.Error(), "shares accounts with") {
		t.Errorf("A passed its release to a panel it does not share accounts with: %v", err)
	}
	if fb.stages != 0 {
		t.Error("staged what A refused")
	}
	b.st.SetPeerShare(ctx, a.fp(), "see")
	sharePanels(t, b, a)

	// Another kind of machine: not offered.
	meta, _ := os.ReadFile(a.srv.keptMetaPath())
	os.WriteFile(a.srv.keptMetaPath(), bytes.Replace(meta, []byte(`"arch":"`+runtime.GOARCH+`"`), []byte(`"arch":"riscv64"`), 1), 0o640)
	if got, _ := look(false); got != nil || fb.stages != 0 {
		t.Error("a release for another kind of machine was fetched")
	}
	os.WriteFile(a.srv.keptMetaPath(), meta, 0o640)

	os.Remove(b.srv.fetchedPath()) // the refusal above was a try; a fresh start for what follows
	// What arrives is not what was said: refused, said, and not tried again at once.
	good, _ := os.ReadFile(a.srv.keptPath())
	bad := append([]byte{}, good...)
	bad[len(bad)/2] ^= 0xff
	os.WriteFile(a.srv.keptPath(), bad, 0o640)
	if _, err := look(false); err == nil || !strings.Contains(err.Error(), "not what it said") {
		t.Errorf("a changed release: %v", err)
	}
	if fb.stages != 0 || b.srv.readFetched().Problem == "" {
		t.Errorf("staged anyway, or not said: %d %+v", fb.stages, b.srv.readFetched())
	}
	os.WriteFile(a.srv.keptPath(), good, 0o640)
	if got, _ := look(false); got != nil {
		t.Error("tried again at once after failing")
	}

	// Asked for: fetched, staged, said where it came from; on Home's Activity too.
	got, err := look(true)
	if err != nil || got["ok"] != true || got["version"] != "1.120.0" || fb.staged != "1.120.0" {
		t.Fatalf("fetched: %v %v (staged %q)", got, err, fb.staged)
	}
	_, st := b.c.do("GET", "/api/upgrade", "")
	panels, _ := st["panels"].(map[string]any)
	if panels == nil || panels["staged_from"] == nil || panels["staged_from"] == "" {
		t.Errorf("the Version card is not told where it came from: %v", st)
	}
	ms, _ := b.st.ListMoments(ctx, 5)
	if len(ms) == 0 || ms[0].Text != "Version 1.120.0 is ready to install" || ms[0].Link != "maint" {
		t.Errorf("the Activity line: %+v", ms)
	}
	entries, _ := b.st.ListAudit(ctx, store.AuditQuery{Action: "core.upgrade.fetch", Limit: 5})
	if len(entries) != 1 || entries[0].Target != "1.120.0" {
		t.Errorf("the audit trail: %+v", entries)
	}
	// B keeps it too, to pass on once it runs it.
	if bk, ok := b.srv.readKept(); !ok || bk.Version != "1.120.0" || bk.From == "" {
		t.Errorf("B did not keep it: %+v", bk)
	}
	// Staged: not fetched again.
	if got, _ := look(false); got != nil || fb.stages != 1 {
		t.Errorf("fetched again while staged: %d", fb.stages)
	}
	// Cleared there: turned down, not fetched by itself; asked for, it is.
	if code, out := b.c.do("POST", "/api/upgrade/discard", "{}"); code != 200 {
		t.Fatalf("discard: %d %v", code, out)
	}
	if got, _ := look(false); got != nil || fb.stages != 1 {
		t.Error("a release turned down was fetched again by itself")
	}
	_, st = b.c.do("GET", "/api/upgrade", "")
	offer, _ := st["panels"].(map[string]any)["offer"].(map[string]any)
	if offer == nil || offer["declined"] != true || offer["version"] != "1.120.0" {
		t.Errorf("the offer: %v", st["panels"])
	}
	code, out := b.c.do("POST", "/api/upgrade/from-panel", `{"fingerprint":"`+a.fp()+`"}`)
	if code != 200 || out["ok"] != true || fb.stages != 2 {
		t.Errorf("asked for: %d %v (%d)", code, out, fb.stages)
	}
	// B keeps 1.120.0 and runs 1.119.1: it passes nothing on until it runs it.
	if r := b.srv.offeredRelease(ctx); r != nil {
		t.Errorf("B offers a version it does not run: %+v", r)
	}
	// What B takes from what A says: newer than B, for B's kind of machine.
	releaseFactsFresh = time.Hour
	for _, c := range []struct {
		version, arch string
		want          int
	}{{"1.120.0", runtime.GOARCH, 1}, {"1.119.1", runtime.GOARCH, 0}, {"1.2.0", runtime.GOARCH, 0},
		{"1.120.0", "riscv64", 0}} {
		fa, _ := json.Marshal(Facts{V: 1, Name: "a", Version: c.version, Release: &FactRelease{Version: c.version,
			Arch: c.arch, Size: int64(len(tarball)), SHA256: k.SHA256}})
		b.st.PeerSeen(ctx, a.fp(), "a", "", string(fa), time.Now())
		if got := b.srv.releaseOffers(ctx, b.srv.fleetReady(), true); len(got) != c.want {
			t.Errorf("%s for %s: %d offers", c.version, c.arch, len(got))
		}
	}
}
