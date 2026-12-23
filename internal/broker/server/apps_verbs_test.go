package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/apps"
	"panel/internal/broker/proto"
	"panel/internal/installer"
	"panel/internal/jellyfin/jellyfintest"
	"panel/internal/syncthing/syncthingtest"
)

/* appOps is the installer with its application jobs recorded and done as
 * the unit file alone: the real ones need root and Podman, and are tested
 * with both in package installer. Setting Syncthing up writes its
 * config.xml, as Syncthing does at its first start. */
type appOps struct {
	installer.Ops
	unitDir, dataRoot string
	mu                sync.Mutex
	calls             []string
	// hold, when set, keeps a setup running until it is closed.
	hold chan struct{}
	// gpu is the machine's graphics chip, as the installer would find it (1.126.0).
	gpu *apps.GPUDevice
	// aa is the AppArmor profile the installer would load and name (1.192.1): "" none.
	aa string
}

// appsFixtureTweak changes a fixture's AppsConfig before it is registered (1.126.0).
var appsFixtureTweak func(*AppsConfig, *appOps)

func (o *appOps) App(ctx context.Context, r installer.AppRequest, progress func(string)) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	a, ok := apps.Get(r.App)
	if !ok {
		return "", fmt.Errorf("no app %s", r.App)
	}
	line := r.Op + " " + r.App
	var ids []string
	for id := range r.Folders {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		line += " " + id + "=" + r.Folders[id]
	}
	if r.Keep {
		line += " keep"
	}
	if r.Purge {
		line += " purge"
	}
	switch r.Op {
	case "move":
		line += " " + r.Folder + " to " + r.To
	case "drop":
		line += " " + r.Path
	}
	o.calls = append(o.calls, line)
	if o.hold != nil && r.Op == "setup" {
		o.mu.Unlock()
		<-o.hold
		o.mu.Lock()
	}
	path := filepath.Join(o.unitDir, a.Unit())
	if r.Op == "remove" {
		os.Remove(path)
		return "removed", nil
	}
	if r.Op == "drop" {
		return "removed the old copy", nil
	}
	folders := a.DefaultFolders()
	var data string
	if b, err := os.ReadFile(path); err == nil && r.Op == "move" {
		have, _ := apps.ReadUnit(string(b))
		for k, v := range have.Folders {
			folders[k] = v
		}
		data = have.Data
		if r.Folder == "" {
			data = r.To
			if r.To == filepath.Join(o.dataRoot, a.ID) { // home: as the installer writes it
				data = ""
			}
		} else {
			folders[r.Folder] = r.To
		}
	}
	for k, v := range r.Folders {
		folders[k] = v
	}
	if r.Keep {
		if b, err := os.ReadFile(path); err == nil {
			if have, ok := apps.ReadUnit(string(b)); ok {
				for k, v := range have.Folders {
					folders[k] = v
				}
			}
		}
	}
	if progress != nil {
		progress("Copying blob 3f4ca61aafcd done")
	}
	var gpu *apps.GPUDevice
	if a.GPU {
		gpu = o.gpu
	}
	u, err := a.UnitFile(apps.UnitParams{Podman: "/usr/bin/podman", DataRoot: o.dataRoot,
		Data: data, Folders: folders, UID: 990, GID: 990, GPU: gpu, AppArmor: o.aa})
	if err != nil {
		return "", err
	}
	if a.ID == "syncthing" {
		syncthingtest.WriteConfig(filepath.Join(o.dataRoot, "syncthing", "config", "config.xml"), "st-key")
	}
	return "set up", os.WriteFile(path, []byte(u), 0o644)
}

func (o *appOps) said() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.Join(o.calls, "\n")
}

type appsFixture struct {
	*installFixture
	ops  *appOps
	jf   *jellyfintest.Server
	st   *syncthingtest.Server
	tk   *fakeTrek
	yv   *fakeYuvomi
	sc   string // systemctl's log
	dir  string
	cfg  AppsConfig
	unit string // the unit directory
}

func newAppsFixture(t *testing.T, before func(root string)) *appsFixture {
	t.Helper()
	f := newInstallFixture(t)
	root := f.root
	unitDir := filepath.Join(root, "units")
	os.MkdirAll(unitDir, 0o755)
	if before != nil {
		before(root)
	}
	// Containers and Apps, as their manifests say.
	f.gate = NewModuleGate(ModulesConfig{
		StatePath: filepath.Join(root, "modules", "state.json"),
		Modules: []ModuleInfo{
			{ID: "containers", Name: "Containers", Packages: []string{"podman"}, DefaultOff: true},
			{ID: "apps", Name: "Apps", Requires: []string{"containers"}, DefaultOff: true},
		},
		DpkgStatus: filepath.Join(root, "status"),
		AppUnitDir: unitDir,
		Logger:     log.New(io.Discard, "", 0),
	})
	cfg := f.cfg
	cfg.Ops = nil
	local := NewInstaller(cfg, f.gate).Ops()
	ops := &appOps{Ops: local, unitDir: unitDir, dataRoot: filepath.Join(root, "data")}
	cfg.Ops = ops
	f.in = NewInstaller(cfg, f.gate)
	f.reg = NewRegistry()
	RegisterInstallVerbs(f.reg, f.in)

	jf := jellyfintest.New()
	t.Cleanup(jf.Close)
	st := syncthingtest.New("st-key")
	t.Cleanup(st.Close)
	tk := newFakeTrek(filepath.Join(root, "apps", "trek.first.env"))
	t.Cleanup(tk.srv.Close)
	yv := newFakeYuvomi()
	t.Cleanup(yv.srv.Close)
	sc := filepath.Join(root, "systemctl.log")
	systemctl := filepath.Join(root, "bin", "systemctl")
	/* As systemctl does: disabling a unit that is not there is an error. */
	os.WriteFile(systemctl, []byte("#!/bin/sh\necho \"$@\" >> "+sc+
		"\n[ \"$1\" = is-active ] && echo active\n"+
		"[ \"$1\" = disable ] && [ ! -e "+unitDir+"/\"$3\" ] && "+
		"{ echo \"Failed to disable unit: Unit file $3 does not exist.\"; exit 1; }\nexit 0\n"), 0o755)
	ac := AppsConfig{
		StateDir: filepath.Join(root, "apps"), MediaStateDir: filepath.Join(root, "media"),
		DataRoot: filepath.Join(root, "data"),
		URLs:     map[string]string{"jellyfin": jf.URL, "syncthing": st.URL, "trek": tk.srv.URL, "yuvomi": yv.srv.URL},
		Folders:  map[string]string{"sync": "/srv/panel-test-sync"},
		Version:  "1.109.0", Systemctl: []string{systemctl}, Arch: "riscv64", // no report ships for it: offered only when a test trusts it
		Installer: f.in, Gate: f.gate, Logger: log.New(io.Discard, "", 0),
		FirstRunWait: 300 * time.Millisecond,
		FindGPU:      func() *apps.GPUDevice { return nil }, GPUAfter: time.Hour,
		// Not the machine's: a test machine with AppArmor would put every unit behind.
		AppArmorOn: func() bool { return false },
	}
	if appsFixtureTweak != nil {
		appsFixtureTweak(&ac, ops)
	}
	RegisterAppsVerbs(f.reg, ac)
	return &appsFixture{installFixture: f, ops: ops, jf: jf, st: st, tk: tk, yv: yv, dir: root, sc: sc, cfg: ac, unit: unitDir}
}

// app is one app's entry in the catalogue.
func (f *appsFixture) app(t *testing.T, id string) map[string]any {
	t.Helper()
	got := f.call(t, "apps.catalogue", map[string]any{})
	list, _ := got["apps"].([]any)
	for _, a := range list {
		if m := a.(map[string]any); m["id"] == id {
			return m
		}
	}
	t.Fatalf("no %s in the catalogue: %v", id, got)
	return nil
}

// on switches Apps on, as the Modules page does once Containers is installed.
func (f *appsFixture) on(t *testing.T) {
	t.Helper()
	status := filepath.Join(f.root, "status")
	b, _ := os.ReadFile(status)
	os.WriteFile(status, append(b, "Package: podman\nStatus: install ok installed\n\n"...), 0o644)
	if res := f.gate.set(context.Background(), proto.Actor{User: "x"}, "apps", true); res["ok"] != true {
		t.Fatalf("Apps on: %v", res)
	}
}

func (f *appsFixture) systemctl() string {
	b, _ := os.ReadFile(f.sc)
	return string(b)
}

func (f *appsFixture) ports() []string {
	var out []string
	for _, p := range f.gate.PortsOf("apps") {
		out = append(out, p.Proto+"/"+p.Port+"/"+p.Scope)
	}
	sort.Strings(out)
	return out
}

func stepTexts(j *Job) string {
	var texts []string
	for _, s := range j.Steps {
		texts = append(texts, s.Text)
	}
	return strings.Join(texts, " | ")
}

func (f *appsFixture) job(t *testing.T, verb string, args any) *Job {
	t.Helper()
	if got := f.call(t, verb, args); got["ok"] != true {
		t.Fatalf("%s: %v", verb, got)
	}
	return f.wait(t)
}

func TestAnAppIsOfferedOnlyWhereItWasCertified(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "")
	f := newAppsFixture(t, nil)
	if a := f.app(t, "jellyfin"); a["offered"] != false || a["installed"] != false {
		t.Errorf("jellyfin with no report: %v", a)
	}
	got := f.call(t, "apps.install", map[string]any{"id": "jellyfin"})
	if got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), "not been certified on this kind of machine (riscv64)") {
		t.Errorf("installed without a report: %v", got)
	}
	if f.ops.said() != "" {
		t.Errorf("the installer was asked: %s", f.ops.said())
	}
}

func TestJellyfinIsInstalledFromTheCatalogueAndRunsAsMediasDid(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "jellyfin,syncthing")
	f := newAppsFixture(t, nil)
	ctx := context.Background()

	// Apps itself: Podman for Containers, then Apps on. No image.
	j := f.job(t, "core.modules.install", map[string]any{"id": "apps", "source": "internet"})
	if j.State != "done" || stepTexts(j) != "Checking what is needed | Finishing anything left half-installed | "+
		"Updating the package lists | Installing podman (for Containers) | Enabling Apps" {
		t.Fatalf("Apps: %s %s: %s", j.State, j.Problem, stepTexts(j))
	}
	if !f.gate.Enabled("apps") || !f.gate.Enabled("containers") {
		t.Fatal("Apps and Containers are not both on")
	}

	a := f.app(t, "jellyfin")
	if a["offered"] != true || a["installed"] != false || a["defaults"].(map[string]any)["media"] != "/srv/media" {
		t.Errorf("before: %v", a)
	}
	v, _ := f.reg.Lookup("apps.install")
	for _, bad := range []string{`{"id":"nginx"}`, `{"id":"jellyfin","folders":{"media":"/etc"}}`,
		`{"id":"jellyfin","folders":{"films":"/srv/films"}}`} {
		if err := v.Validate(json.RawMessage(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	j = f.job(t, "apps.install", map[string]any{"id": "jellyfin", "folders": map[string]string{"media": "/srv/films"}})
	if j.State != "done" || j.App != "jellyfin" || j.Module != "apps" ||
		stepTexts(j) != "Downloading and setting up Jellyfin 12.1 | Starting Jellyfin" {
		t.Fatalf("install: %s %s: %s", j.State, j.Problem, stepTexts(j))
	}
	if f.ops.said() != "setup jellyfin media=/srv/films" {
		t.Errorf("the installer was asked: %s", f.ops.said())
	}
	if !strings.Contains(f.systemctl(), "enable --now panel-jellyfin.service") {
		t.Errorf("Jellyfin was not started: %s", f.systemctl())
	}
	if got := f.call(t, "apps.install", map[string]any{"id": "jellyfin"}); got["ok"] != false {
		t.Errorf("installed twice: %v", got)
	}
	for _, ms := range f.gate.states(ctx) {
		if ms.ID == "apps" && (strings.Join(ms.Apps, ",") != "jellyfin" || len(ms.Packages) != 0) {
			t.Errorf("Apps' row: %+v", ms)
		}
	}
	a = f.app(t, "jellyfin")
	if a["installed"] != true || a["unit"] != "active" || a["on"] != true || a["answering"] != true ||
		a["folders_now"].(map[string]any)["media"] != "/srv/films" || a["update"] != false {
		t.Errorf("after: %v", a)
	}

	// Connect: the password once; only a key is kept, where Media kept it.
	if got := f.call(t, "apps.jellyfin.connect", map[string]any{"username": "admin", "password": "wrong"}); got["ok"] != false {
		t.Errorf("a wrong password: %v", got)
	}
	if got := f.call(t, "apps.jellyfin.connect", map[string]any{"username": "admin", "password": "secret"}); got["ok"] != true {
		t.Fatalf("connect: %v", got)
	}
	keyFile := filepath.Join(f.dir, "media", "jellyfin.json")
	b, _ := os.ReadFile(keyFile)
	if strings.Contains(string(b), "secret") {
		t.Error("the password was kept")
	}
	if fi, _ := os.Stat(keyFile); fi == nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the key file: %v", fi)
	}
	f.jf.Mu.Lock()
	f.jf.Sessions = []jellyfintest.Session{{ID: "s1", User: "anna", Device: "Living room", DeviceID: "tv",
		Title: "Heat", Kind: "Movie", Seconds: 60, Length: 6000, Control: true, Playing: true}}
	f.jf.Mu.Unlock()
	ss := f.call(t, "apps.jellyfin.sessions", map[string]any{})
	if list, _ := ss["sessions"].([]any); len(list) != 1 || list[0].(map[string]any)["title"] != "Heat" {
		t.Errorf("sessions: %v", ss)
	}
	if got := f.call(t, "apps.jellyfin.command", map[string]any{"session": "s1", "command": "pause"}); got["ok"] != true {
		t.Errorf("pause: %v", got)
	}
	for _, ms := range f.gate.states(ctx) {
		if ms.ID == "apps" && (!strings.Contains(ms.Effect, "Jellyfin stops") || !strings.Contains(ms.Effect, "playing")) {
			t.Errorf("the switch does not say what stops: %q", ms.Effect)
		}
	}
	if p := strings.Join(f.ports(), " "); p != "tcp/8096/local udp/7359/local" {
		t.Errorf("ports: %s", p)
	}

	// Another folder: the installer rewrites the unit, the rest kept.
	j = f.job(t, "apps.folders", map[string]any{"id": "jellyfin", "folders": map[string]string{"media": "/srv/tv"}})
	if j.State != "done" || j.Action != "folders" {
		t.Fatalf("folders: %s %s", j.State, j.Problem)
	}
	if a := f.app(t, "jellyfin"); a["folders_now"].(map[string]any)["media"] != "/srv/tv" {
		t.Errorf("the folder is %v", a["folders_now"])
	}

	// Stopped: its port shuts, and it stays stopped when Apps comes back on.
	if got := f.call(t, "apps.stop", map[string]any{"id": "jellyfin"}); got["ok"] != true {
		t.Fatalf("stop: %v", got)
	}
	if !strings.Contains(f.systemctl(), "disable --now panel-jellyfin.service") || len(f.ports()) != 0 {
		t.Errorf("stopped: %s, ports %v", f.systemctl(), f.ports())
	}
	if a := f.app(t, "jellyfin"); a["on"] != false {
		t.Errorf("stopped, it says on: %v", a["on"])
	}
	os.WriteFile(f.sc, nil, 0o644)
	f.gate.set(ctx, proto.Actor{User: "x"}, "apps", false)
	f.gate.set(ctx, proto.Actor{User: "x"}, "apps", true)
	if strings.Contains(f.systemctl(), "enable") {
		t.Errorf("a stopped app was started with Apps: %s", f.systemctl())
	}
	if got := f.call(t, "apps.start", map[string]any{"id": "jellyfin"}); got["ok"] != true || len(f.ports()) != 2 {
		t.Errorf("start: %v, ports %v", got, f.ports())
	}

	// Containers cannot go while an app is installed; nor can Apps.
	if got := f.call(t, "core.modules.remove", map[string]any{"id": "containers", "confirm": "containers"}); got["ok"] != false ||
		!strings.Contains(fmt.Sprint(got["problem"]), "Apps is installed and needs Containers") {
		t.Errorf("removing Containers under Jellyfin: %v", got)
	}
	if got := f.call(t, "core.modules.remove", map[string]any{"id": "apps", "confirm": "apps"}); got["ok"] != false ||
		!strings.Contains(fmt.Sprint(got["problem"]), "Jellyfin is installed; remove it on the Self-hosted page first") {
		t.Errorf("removing Apps under Jellyfin: %v", got)
	}

	// Removed with its data: the key goes, in Jellyfin too.
	f.jf.Mu.Lock()
	f.jf.Sessions = nil
	f.jf.Mu.Unlock()
	if got := f.call(t, "apps.remove", map[string]any{"id": "jellyfin", "purge": true, "confirm": "Jellyfin"}); got["ok"] != false {
		t.Errorf("removed without its id typed: %v", got)
	}
	j = f.job(t, "apps.remove", map[string]any{"id": "jellyfin", "purge": true, "confirm": "jellyfin"})
	if j.State != "done" || stepTexts(j) != "Forgetting what the panel keeps of Jellyfin | Stopping and removing Jellyfin" {
		t.Fatalf("removal: %s %s: %s", j.State, j.Problem, stepTexts(j))
	}
	if !strings.HasSuffix(f.ops.said(), "remove jellyfin purge") {
		t.Errorf("the installer was asked: %s", f.ops.said())
	}
	if _, err := os.Stat(keyFile); !os.IsNotExist(err) {
		t.Error("the key is still kept")
	}
	f.jf.Mu.Lock()
	if len(f.jf.Keys) != 0 {
		t.Errorf("the key is still in Jellyfin: %v", f.jf.Keys)
	}
	f.jf.Mu.Unlock()
	if len(f.ports()) != 0 {
		t.Errorf("ports after: %v", f.ports())
	}
	// Now Apps, and then Containers, can go.
	if j := f.job(t, "core.modules.remove", map[string]any{"id": "apps", "confirm": "apps", "purge": true}); j.State != "done" {
		t.Errorf("removing Apps: %s %s", j.State, j.Problem)
	}
	if j := f.job(t, "core.modules.remove", map[string]any{"id": "containers", "confirm": "containers"}); j.State != "done" {
		t.Errorf("removing Containers: %s %s", j.State, j.Problem)
	}
}

/* Syncthing's password is chosen with it and set once it answers; its
 * ports stay shut until then, and shut again if the password is taken off
 * in Syncthing (decision 74). */
func TestSyncthingsPasswordIsSetAtInstallAndItsPortsWaitForIt(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "jellyfin,syncthing")
	f := newAppsFixture(t, nil)
	f.on(t)

	if got := f.call(t, "apps.install", map[string]any{"id": "syncthing"}); got["ok"] != false ||
		!strings.Contains(fmt.Sprint(got["problem"]), "choose a name and password") {
		t.Errorf("without a password: %v", got)
	}
	v, _ := f.reg.Lookup("apps.install")
	if err := v.Validate(json.RawMessage(`{"id":"syncthing","account":{"user":"anna","password":"short"}}`)); err == nil {
		t.Error("a short password accepted")
	}
	if !v.Sensitive {
		t.Error("the install's arguments, with a password in them, would be recorded")
	}

	// Syncthing not answering: installed, its ports shut, the page asks again.
	f.st.Mu.Lock()
	f.st.Down = true
	f.st.Mu.Unlock()
	acct := map[string]string{"user": "anna", "password": "correct horse battery"}
	j := f.job(t, "apps.install", map[string]any{"id": "syncthing", "account": acct})
	if j.State != "failed" || !strings.Contains(j.Problem, "set its password on the Self-hosted page") ||
		stepTexts(j) != "Downloading and setting up Syncthing 2.1.5 | Starting Syncthing | Setting the password of Syncthing's web page" {
		t.Fatalf("install with Syncthing down: %s %s: %s", j.State, j.Problem, stepTexts(j))
	}
	if f.ops.said() != "setup syncthing sync=/srv/panel-test-sync" {
		t.Errorf("the installer was asked: %s", f.ops.said())
	}
	if a := f.app(t, "syncthing"); a["installed"] != true || a["set_up"] != false {
		t.Errorf("after: %v", a)
	}
	if len(f.ports()) != 0 {
		t.Errorf("Syncthing's ports opened without a password: %v", f.ports())
	}
	f.st.Mu.Lock()
	f.st.Down = false
	f.st.Mu.Unlock()
	if got := f.call(t, "apps.syncthing.account", acct); got["ok"] != true {
		t.Fatalf("setting it: %v", got)
	}
	if !f.st.Check("correct horse battery") || f.st.User != "anna" {
		t.Error("Syncthing does not have the password")
	}
	b, _ := os.ReadFile(filepath.Join(f.dir, "apps", "syncthing.json"))
	if strings.Contains(string(b), "correct horse") {
		t.Error("the password was kept")
	}
	if p := strings.Join(f.ports(), " "); p != "tcp/22000/local tcp/8384/local udp/21027/local udp/22000/local" {
		t.Errorf("ports: %s", p)
	}

	// The password taken off in Syncthing: shut again.
	f.st.Mu.Lock()
	f.st.Password = ""
	f.st.Mu.Unlock()
	if a := f.app(t, "syncthing"); a["set_up"] != false {
		t.Errorf("no password, set up: %v", a)
	}
	if len(f.ports()) != 0 {
		t.Errorf("ports with no password: %v", f.ports())
	}
}

// With Syncthing up, the install sets the password itself.
func TestSyncthingInstalledInOneGo(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "syncthing")
	f := newAppsFixture(t, nil)
	f.on(t)
	j := f.job(t, "apps.install", map[string]any{"id": "syncthing", "folders": map[string]string{"sync": "/srv/shared"},
		"account": map[string]string{"user": "anna", "password": "correct horse battery"}})
	if j.State != "done" {
		t.Fatalf("install: %s %s %+v", j.State, j.Problem, j.Steps)
	}
	if !f.st.Check("correct horse battery") || len(f.ports()) != 4 {
		t.Errorf("password %v, ports %v", f.st.Check("correct horse battery"), f.ports())
	}
}

/* The Pi's 1.108.0: Media on, Jellyfin set up with its folder and the
 * panel's key. After the upgrade Apps is on, and Jellyfin is Apps'
 * Jellyfin, running, with its key and its port -- though no report for
 * it has shipped yet. */
func TestMediaOn1108BecomesApps(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "")
	f := newAppsFixture(t, func(root string) {
		os.MkdirAll(filepath.Join(root, "modules"), 0o750)
		os.WriteFile(filepath.Join(root, "modules", "state.json"),
			[]byte(`{"version":1,"modules":{"containers":{"enabled":true},"media":{"enabled":true,"by":"robin"}}}`), 0o640)
		os.WriteFile(filepath.Join(root, "units", "panel-jellyfin.service"), []byte(
			"# Written by the panel (the media module, panel-installd).\n"+
				"# panel-app: jellyfin 12.1 "+apps.Jellyfin.Ref()+"\n# panel-library: /srv/media\n\n[Unit]\n"), 0o644)
		os.MkdirAll(filepath.Join(root, "media"), 0o700)
		os.WriteFile(filepath.Join(root, "media", "jellyfin.json"),
			[]byte(`{"key":"k","device_id":"panel-1","connected_as":"admin","set_up":true}`), 0o600)
	})
	if !f.gate.Enabled("apps") {
		t.Fatal("Apps is off after the upgrade")
	}
	a := f.app(t, "jellyfin")
	if a["installed"] != true || a["on"] != true || a["offered"] != false || a["update"] != false ||
		a["folders_now"].(map[string]any)["media"] != "/srv/media" {
		t.Errorf("Jellyfin: %v", a)
	}
	if st, _ := a["addon_state"].(map[string]any); st["connected"] != true || st["connected_as"] != "admin" {
		t.Errorf("the key was lost: %v", a["addon_state"])
	}
	if p := strings.Join(f.ports(), " "); p != "tcp/8096/local udp/7359/local" {
		t.Errorf("ports: %s", p)
	}
	// Not offered again here, so not updated either; stopping and starting still work.
	if got := f.call(t, "apps.stop", map[string]any{"id": "jellyfin"}); got["ok"] != true {
		t.Errorf("stop: %v", got)
	}
}

// A job runs one at a time, and nothing else is done to its app meanwhile.
func TestAnAppsJobHoldsItsApp(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "jellyfin,syncthing")
	f := newAppsFixture(t, nil)
	f.on(t)
	f.job(t, "apps.install", map[string]any{"id": "jellyfin"})
	f.ops.mu.Lock()
	f.ops.hold = make(chan struct{})
	f.ops.mu.Unlock()
	if got := f.call(t, "apps.folders", map[string]any{"id": "jellyfin", "folders": map[string]string{"media": "/srv/tv"}}); got["ok"] != true {
		t.Fatalf("folders: %v", got)
	}
	for verb, args := range map[string]any{
		"apps.stop":            map[string]any{"id": "jellyfin"},
		"apps.remove":          map[string]any{"id": "jellyfin", "confirm": "jellyfin"},
		"apps.install":         map[string]any{"id": "syncthing", "account": map[string]string{"user": "a", "password": "0123456789"}},
		"core.modules.install": map[string]any{"id": "containers", "source": "internet"},
	} {
		if got := f.call(t, verb, args); got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), "Jellyfin is") {
			t.Errorf("%s during a folder change: %v", verb, got)
		}
	}
	RegisterModuleVerbs(f.reg, f.gate)
	if res := f.call(t, "core.modules.set", map[string]any{"id": "apps", "enabled": false}); res["ok"] != false ||
		!f.gate.Enabled("apps") {
		t.Errorf("Apps switched off during a job: %v", res)
	}
	if got := f.call(t, "apps.catalogue", map[string]any{}); got["job"] == nil {
		t.Error("the catalogue does not show the job")
	}
	close(f.ops.hold)
	if j := f.wait(t); j.State != "done" {
		t.Errorf("folders: %s %s", j.State, j.Problem)
	}
}

/* A Jellyfin not set up: its port stays shut until Connect has made its
 * administrator (1.108.0, decided with the operator after the review). */
func TestJellyfinsPortOpensOnlyOnceThePanelHasMadeItsAdministrator(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "jellyfin")
	f := newAppsFixture(t, nil)
	f.jf.Mu.Lock()
	f.jf.Wizard, f.jf.Users = false, map[string]jellyfintest.User{}
	f.jf.Mu.Unlock()
	f.on(t)
	f.job(t, "apps.install", map[string]any{"id": "jellyfin"})
	if a := f.app(t, "jellyfin"); a["set_up"] != false {
		t.Fatalf("set up before its administrator: %v", a)
	}
	if len(f.ports()) != 0 {
		t.Errorf("the port is open before Jellyfin has its administrator: %v", f.ports())
	}
	got := f.call(t, "apps.jellyfin.connect", map[string]any{"username": "anna", "password": "long-pass-phrase"})
	if got["ok"] != true || got["made_administrator"] != true {
		t.Fatalf("connect: %v", got)
	}
	if p := strings.Join(f.ports(), " "); p != "tcp/8096/local udp/7359/local" {
		t.Errorf("the port after: %s", p)
	}
	// Disconnecting does not shut it again: Jellyfin still has its administrator.
	f.call(t, "apps.jellyfin.disconnect", map[string]any{})
	if len(f.ports()) != 2 {
		t.Errorf("disconnect shut the port: %v", f.ports())
	}
}

// A unit gone from under it does not keep Apps on (review, 1.108.0).
func TestAppsCanBeSwitchedOffWithAUnitGone(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "jellyfin")
	f := newAppsFixture(t, nil)
	ctx := context.Background()
	f.on(t)
	f.job(t, "apps.install", map[string]any{"id": "jellyfin"})
	os.Remove(filepath.Join(f.unit, apps.Jellyfin.Unit()))
	if res := f.gate.set(ctx, proto.Actor{User: "x"}, "apps", false); res["ok"] != true {
		t.Errorf("switching Apps off with the unit gone: %v", res)
	}
}

/* The broker is confined (decision 56): Syncthing's key is read from its
 * config.xml under the apps' data, which only this grant opens. Smoke's
 * tree is readable through other grants, so it is asserted here. */
func TestTheAppsDataIsGrantedToTheBroker(t *testing.T) {
	f := newAppsFixture(t, nil)
	for _, u := range f.reg.Unveils() {
		if u.Path == f.cfg.DataRoot && strings.Contains(u.Perms, "r") {
			return
		}
	}
	t.Errorf("no grant for %s: %v", f.cfg.DataRoot, f.reg.Unveils())
}

/* A password goes to an app only when its own account holds the port:
 * another program on the machine's network could have taken it first
 * (review, 1.109.0). */
func TestAPasswordGoesOnlyToThePortOfTheAppsOwnAccount(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "syncthing")
	f := newAppsFixture(t, nil)
	f.on(t)
	proc := filepath.Join(f.dir, "proc")
	os.MkdirAll(filepath.Join(proc, "net"), 0o755)
	listen := func(uid string) {
		os.WriteFile(filepath.Join(proc, "net", "tcp"), []byte(
			"  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"+
				"   0: 0100007F:20C0 00000000:0000 0A 00000000:00000000 00:00000000 00000000 "+uid+"        0 4242 1\n"+
				"   1: 0100007F:20C0 0100007F:9C40 01 00000000:00000000 00:00000000 00000000     0        0 4243 1\n"), 0o644)
	}
	cfg := f.cfg
	cfg.CheckListener, cfg.ProcRoot = true, proc
	cfg.LookupUID = func(name string) (string, error) {
		if name != "panel-syncthing" {
			return "", fmt.Errorf("no %s", name)
		}
		return "991", nil
	}
	f.reg = NewRegistry()
	RegisterInstallVerbs(f.reg, f.in)
	RegisterAppsVerbs(f.reg, cfg)
	os.WriteFile(filepath.Join(proc, "net", "tcp"), []byte("  sl  local_address\n"), 0o644)
	acct := map[string]string{"user": "anna", "password": "correct horse battery"}
	j := f.job(t, "apps.install", map[string]any{"id": "syncthing", "account": acct})
	if j.State != "failed" || !strings.Contains(j.Problem, "not listening yet") {
		t.Errorf("nothing listening: %s %s", j.State, j.Problem)
	}
	listen("0")
	if got := f.call(t, "apps.syncthing.account", acct); got["ok"] != false ||
		!strings.Contains(fmt.Sprint(got["problem"]), "held by another account (uid 0), not panel-syncthing") {
		t.Errorf("another account's port: %v", got)
	}
	f.st.Mu.Lock()
	patches := f.st.Patches
	f.st.Mu.Unlock()
	if patches != 0 {
		t.Error("the password was sent to a port the app does not hold")
	}
	listen("991")
	if got := f.call(t, "apps.syncthing.account", acct); got["ok"] != true {
		t.Errorf("its own port: %v", got)
	}
	f.st.Mu.Lock()
	defer f.st.Mu.Unlock()
	if f.st.Address != "0.0.0.0:8384" {
		t.Errorf("its page listens at %s after its password", f.st.Address)
	}
}

// And Jellyfin's administrator's password the same.
func TestJellyfinsPasswordGoesOnlyToItsOwnPort(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "jellyfin")
	f := newAppsFixture(t, nil)
	f.on(t)
	f.job(t, "apps.install", map[string]any{"id": "jellyfin"})
	proc := filepath.Join(f.dir, "proc")
	os.MkdirAll(filepath.Join(proc, "net"), 0o755)
	os.WriteFile(filepath.Join(proc, "net", "tcp6"), []byte("  sl  local_address\n"+
		"   0: 00000000000000000000000000000000:1FA0 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 99 1\n"), 0o644)
	cfg := f.cfg
	cfg.CheckListener, cfg.ProcRoot = true, proc
	cfg.LookupUID = func(string) (string, error) { return "990", nil }
	f.reg = NewRegistry()
	RegisterAppsVerbs(f.reg, cfg)
	if got := f.call(t, "apps.jellyfin.connect", map[string]any{"username": "admin", "password": "secret"}); got["ok"] != false ||
		!strings.Contains(fmt.Sprint(got["problem"]), "held by another account (uid 1000)") {
		t.Errorf("connect to a port Jellyfin does not hold: %v", got)
	}
	f.jf.Mu.Lock()
	defer f.jf.Mu.Unlock()
	if len(f.jf.Keys) != 0 || f.jf.LoggedIn != 0 {
		t.Error("Jellyfin was signed in to")
	}
}

// An app installed while Apps is off is not started, now or at boot (review, 1.109.0).
func TestAnAppIsNotStartedWithAppsOff(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "jellyfin")
	f := newAppsFixture(t, nil)
	j := f.job(t, "apps.install", map[string]any{"id": "jellyfin"})
	if j.State != "done" || j.Steps[1].State != "skipped" {
		t.Errorf("job: %s %s %+v", j.State, j.Problem, j.Steps)
	}
	if strings.Contains(f.systemctl(), "enable") {
		t.Errorf("started with Apps off: %s", f.systemctl())
	}
	f.on(t)
	if !strings.Contains(f.systemctl(), "enable --now panel-jellyfin.service") {
		t.Errorf("not started when Apps came on: %s", f.systemctl())
	}
}
