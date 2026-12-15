package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/apps"
	"panel/internal/nas"
)

/* Jellyfin installed, and two disks the NAS module mounts: films (btrfs),
 * mounted, and stick (exFAT), mounted; and old (btrfs), not. */
func newMoveFixture(t *testing.T) (*appsFixture, map[string]string) {
	t.Helper()
	t.Setenv("PANEL_TEST_APPS_TRUST", "jellyfin,syncthing")
	f := newAppsFixture(t, nil)
	f.on(t)
	at := map[string]string{}
	// Under /srv, as the panel's are: nothing is made there.
	srv := "/srv/panel-test-" + filepath.Base(f.dir)
	var mi strings.Builder
	mi.WriteString("20 1 179:2 / / rw - ext4 /dev/mmcblk0p2 rw\n")
	for i, d := range []struct{ name, fs string }{{"films", "btrfs"}, {"stick", "exfat"}, {"old", "btrfs"}} {
		at[d.name] = filepath.Join(srv, d.name)
		os.WriteFile(filepath.Join(f.unit, nas.UnitName(d.name)), []byte(nas.MountUnit(d.name, at[d.name], "u", d.fs)), 0o644)
		if d.name != "old" {
			fmt.Fprintf(&mi, "%d 20 8:%d / %s rw - %s /dev/sd%c1 rw\n", 30+i, i*16+1, at[d.name], d.fs, 'a'+i)
		}
	}
	proc := filepath.Join(f.dir, "proc")
	os.MkdirAll(filepath.Join(proc, "self"), 0o755)
	os.WriteFile(filepath.Join(proc, "self", "mountinfo"), []byte(mi.String()), 0o644)
	cfg := f.cfg
	cfg.DiskUnits, cfg.DiskProc = f.unit, proc
	f.reg = NewRegistry()
	RegisterInstallVerbs(f.reg, f.in)
	RegisterAppsVerbs(f.reg, cfg)
	f.cfg = cfg
	if j := f.job(t, "apps.install", map[string]any{"id": "jellyfin"}); j.State != "done" {
		t.Fatalf("install: %s", j.Problem)
	}
	f.ops.mu.Lock()
	f.ops.calls = nil
	f.ops.mu.Unlock()
	return f, at
}

func TestAnAppsDataAndFoldersMoveToTheNASDisks(t *testing.T) {
	f, at := newMoveFixture(t)
	home := filepath.Join(f.cfg.DataRoot, "jellyfin")
	got := f.call(t, "apps.catalogue", map[string]any{})
	var disks []string
	for _, d := range got["nas_disks"].([]any) {
		m := d.(map[string]any)
		disks = append(disks, fmt.Sprint(m["name"], " ", m["at"] == at[m["name"].(string)], " ", m["writable"], " ", m["mounted"]))
	}
	if strings.Join(disks, ", ") != "films true true true, old true true false, stick true false true" {
		t.Errorf("the disks offered: %v", disks)
	}
	if a := f.app(t, "jellyfin"); a["data_now"] != home || a["data_home"] != home {
		t.Errorf("its data: %v", a["data_now"])
	}

	// Its own data, to films: where the installer is told.
	j := f.job(t, "apps.move", map[string]any{"id": "jellyfin", "disk": "films"})
	to := apps.DataDirOn(at["films"], "jellyfin")
	if j.State != "done" || j.Action != "move" || j.App != "jellyfin" || stepTexts(j) != "Moving Jellyfin's own data to "+to {
		t.Fatalf("the move: %s %s %s", j.State, j.Problem, stepTexts(j))
	}
	if s := f.ops.said(); s != "move jellyfin  to "+to {
		t.Errorf("the installer was asked: %q", s)
	}
	if a := f.app(t, "jellyfin"); a["data_now"] != to {
		t.Errorf("its data now: %v", a["data_now"])
	}
	// Its library, to the exFAT stick: it only reads it.
	if j := f.job(t, "apps.move", map[string]any{"id": "jellyfin", "folder": "media", "disk": "stick"}); j.State != "done" {
		t.Errorf("the library to exFAT: %s", j.Problem)
	}
	// And its data back home.
	if j := f.job(t, "apps.move", map[string]any{"id": "jellyfin"}); j.State != "done" {
		t.Errorf("back home: %s", j.Problem)
	}
	if s := f.ops.said(); !strings.HasSuffix(s, "move jellyfin  to "+home) {
		t.Errorf("the installer was asked:\n%s", s)
	}
}

func TestAMoveIsRefusedBeforeItStarts(t *testing.T) {
	f, at := newMoveFixture(t)
	v, _ := f.reg.Lookup("apps.move")
	for _, bad := range []string{`{"id":"nginx"}`, `{"id":"jellyfin","folder":"films"}`, `{"id":"jellyfin","disk":"../etc"}`} {
		if err := v.Validate(json.RawMessage(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	for args, want := range map[string]string{
		`{"id":"jellyfin","disk":"stick"}`:  "stick is exfat",
		`{"id":"jellyfin","disk":"old"}`:    "not mounted",
		`{"id":"jellyfin","disk":"usb"}`:    "no disk called usb",
		`{"id":"jellyfin"}`:                 "already there",
		`{"id":"syncthing","disk":"films"}`: "not installed",
	} {
		var a map[string]any
		json.Unmarshal([]byte(args), &a)
		if got := f.call(t, "apps.move", a); got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), want) {
			t.Errorf("%s: %v", args, got)
		}
	}
	_ = at
	if s := f.ops.said(); s != "" {
		t.Errorf("the installer was asked: %s", s)
	}
}

func TestAnOldCopyIsShownAndRemovedWhenAsked(t *testing.T) {
	f, at := newMoveFixture(t)
	old := filepath.Join(f.cfg.DataRoot, "jellyfin")
	b, _ := json.Marshal([]apps.OldCopy{{App: "jellyfin", Path: old, MovedTo: apps.DataDirOn(at["films"], "jellyfin"),
		Files: 3, Bytes: 4096, At: time.Now()}})
	os.WriteFile(apps.OldCopiesFile(f.cfg.DataRoot), b, 0o644)
	got := f.call(t, "apps.catalogue", map[string]any{})
	if cs, _ := got["old_copies"].([]any); len(cs) != 1 || cs[0].(map[string]any)["path"] != old {
		t.Errorf("the old copies: %v", got["old_copies"])
	}
	if got := f.call(t, "apps.drop", map[string]any{"id": "jellyfin", "path": "/srv/media"}); got["ok"] != false {
		t.Errorf("removed what is not an old copy: %v", got)
	}
	if got := f.call(t, "apps.drop", map[string]any{"id": "syncthing", "path": old}); got["ok"] != false {
		t.Errorf("removed another app's old copy: %v", got)
	}
	if j := f.job(t, "apps.drop", map[string]any{"id": "jellyfin", "path": old}); j.State != "done" || j.Action != "drop" {
		t.Errorf("the job: %+v", j)
	}
	if s := f.ops.said(); s != "drop jellyfin "+old {
		t.Errorf("the installer was asked: %q", s)
	}
}

// Syncthing's key is read where its data is, moved or not.
func TestSyncthingsSettingsAreReadWhereItsDataIs(t *testing.T) {
	f, at := newMoveFixture(t)
	if j := f.job(t, "apps.install", map[string]any{"id": "syncthing",
		"account": map[string]string{"user": "anna", "password": "correct horse battery"}}); j.State != "done" {
		t.Fatal(j.Problem)
	}
	m := &appsModule{cfg: f.cfg}
	st := newSyncthingAddon(m)
	if got := st.configXML(); got != filepath.Join(f.cfg.DataRoot, "syncthing", "config", "config.xml") {
		t.Errorf("at home: %s", got)
	}
	f.job(t, "apps.move", map[string]any{"id": "syncthing", "disk": "films"})
	if got := st.configXML(); got != filepath.Join(apps.DataDirOn(at["films"], "syncthing"), "config", "config.xml") {
		t.Errorf("moved: %s", got)
	}
}
