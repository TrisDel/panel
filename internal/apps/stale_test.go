package apps

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

/* What an unclean stop leaves, cleared before every start (1.189.1): Plex's
 * PID file, found at its start after a reboot that did not wait for it,
 * said "already running" and Plex exited, every five seconds, for good. The
 * unit removes it first, as Plex's own account, says so in its marker, and
 * one without the marker is read as behind. */
func TestPlexClearsWhatAnUncleanStopLeft(t *testing.T) {
	plex, ok := Get("plex")
	if !ok {
		t.Fatal("no Plex")
	}
	p := UnitParams{Podman: "/usr/bin/podman", DataRoot: DataRoot, Folders: plex.DefaultFolders(), UID: 991, GID: 986}
	u, err := plex.UnitFile(p)
	if err != nil {
		t.Fatal(err)
	}
	want := `ExecStartPre=-/bin/sh -c '` + strings.ReplaceAll(StaleClear, "$", "$$") + `' panel-stale "` +
		filepath.Join(DataRoot, "plex", "config", "Plex Media Server") + `" plexmediaserver.pid 991 986`
	i, j := strings.Index(u, want), strings.Index(u, "\nExecStart=")
	if i < 0 || j < 0 || i > j {
		t.Errorf("not cleared before the start:\n%s", u)
	}
	if in, ok := ReadUnit(u); !ok || !in.StaleCleared {
		t.Errorf("the unit does not say it clears: %+v", in)
	}
	if in, _ := ReadUnit(strings.Replace(u, "# panel-stale: cleared\n", "", 1)); in.StaleCleared {
		t.Error("a unit from before reads as clearing")
	}
	// Jellyfin leaves none: no line, no marker.
	if ju, _ := Jellyfin.UnitFile(UnitParams{Podman: "/usr/bin/podman", DataRoot: DataRoot, Folders: Jellyfin.DefaultFolders(), UID: 990, GID: 985}); strings.Contains(ju, "setpriv") || strings.Contains(ju, "panel-stale") {
		t.Error("Jellyfin clears something it does not leave")
	}
	// A recipe may not name a path out of its directory, or one systemd would read otherwise.
	for _, bad := range []string{"../x.pid", "a/./b.pid", "100%.pid", `a"b.pid`} {
		b := plex
		b.StaleFiles = []StaleFile{{Dir: "config", Path: bad}}
		if b.Validate() == nil {
			t.Errorf("stale file %q passed", bad)
		}
	}
	b := plex
	b.StaleFiles = []StaleFile{{Dir: "nowhere", Path: "x.pid"}}
	if b.Validate() == nil {
		t.Error("a stale file in a directory the app does not have passed")
	}
}

/* The line itself, run (as root, where setpriv can change account): the
 * leftover goes though the directories above are root's alone; and a link
 * put in its place by the app's account does not take the removal to a
 * file of root's. */
func TestTheClearingRunsAsTheAppsAccount(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("setpriv changes account as root only")
	}
	if _, err := exec.LookPath("setpriv"); err != nil {
		t.Skip("no setpriv here")
	}
	const uid, gid = 64991, 64986
	dir := t.TempDir() // root's alone above, as /var/lib/panel is
	cfg := filepath.Join(dir, "config", "Plex Media Server")
	os.MkdirAll(cfg, 0o750)
	os.Chown(filepath.Join(dir, "config"), uid, gid)
	os.Chown(cfg, uid, gid)
	pid := filepath.Join(cfg, "plexmediaserver.pid")
	os.WriteFile(pid, []byte("1\n"), 0o640)
	os.Chown(pid, uid, gid)
	clear := func() {
		// The unit's line, as systemd runs it: /bin/sh -c StaleClear, its directory, name and account.
		exec.Command("/bin/sh", "-c", StaleClear, "panel-stale", filepath.Dir(pid), filepath.Base(pid), "64991", "64986").Run()
	}
	clear()
	if _, err := os.Stat(pid); !os.IsNotExist(err) {
		t.Fatalf("the leftover is still there: %v", err)
	}
	// The app's account swaps its directory for a link to one of root's.
	roots := filepath.Join(dir, "roots")
	os.MkdirAll(roots, 0o755)
	victim := filepath.Join(roots, "plexmediaserver.pid")
	os.WriteFile(victim, []byte("root's\n"), 0o644)
	os.RemoveAll(cfg)
	if err := os.Symlink(roots, cfg); err != nil {
		t.Fatal(err)
	}
	clear()
	if _, err := os.Stat(victim); err != nil {
		t.Errorf("the removal followed the link to root's file: %v", err)
	}
}
