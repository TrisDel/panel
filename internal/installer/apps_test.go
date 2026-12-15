package installer

import (
	"context"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"panel/internal/apps"
)

/* splitExec splits a unit's ExecStart as systemd does for what the panel
 * writes: words, with "double quotes" around one that has a space. */
func splitExec(line string) []string {
	var out []string
	var cur strings.Builder
	in, have := false, false
	for _, r := range line {
		switch {
		case r == '"':
			in, have = !in, true
		case r == ' ' && !in:
			if have {
				out = append(out, cur.String())
				cur.Reset()
				have = false
			}
		default:
			cur.WriteRune(r)
			have = true
		}
	}
	if have {
		out = append(out, cur.String())
	}
	return out
}

func unitLine(t *testing.T, unit, key, runDir, name string) []string {
	t.Helper()
	for _, l := range strings.Split(unit, "\n") {
		if v, ok := strings.CutPrefix(l, key+"="); ok {
			v = strings.ReplaceAll(v, "%t", runDir)
			v = strings.ReplaceAll(v, "%n", name)
			// "-" before the program: systemd does not count its failure.
			return splitExec(strings.TrimPrefix(v, "-"))
		}
	}
	t.Fatalf("no %s in the unit", key)
	return nil
}

// A test application: an image made here from busybox, nothing pulled.
func testApp(t *testing.T) apps.App {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root: rootful podman, chown")
	}
	bb, err := exec.LookPath("busybox")
	if err != nil {
		t.Skip("no busybox to make an image from")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("no podman here")
	}
	if exec.Command("podman", "info").Run() != nil {
		t.Skip("podman does not work here")
	}
	root := filepath.Join(t.TempDir(), "rootfs")
	os.MkdirAll(filepath.Join(root, "bin"), 0o755)
	b, _ := os.ReadFile(bb)
	os.WriteFile(filepath.Join(root, "bin", "busybox"), b, 0o755)
	for _, a := range []string{"sh", "sleep", "id"} {
		os.Symlink("busybox", filepath.Join(root, "bin", a))
	}
	cmd := exec.Command("sh", "-c", "tar -C "+root+` -c . | podman import --change 'CMD ["/bin/sleep","600"]' - localhost/panel-apps-test:1`)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("could not make a test image: %v: %s", err, out)
	}
	t.Cleanup(func() { exec.Command("podman", "rmi", "-f", "localhost/panel-apps-test:1").Run() })
	/* Two folders: one it only reads, one it writes. The one it writes
	 * defaults to a place under /srv each test sets (Default, below). */
	return apps.App{ID: "paneltest", Name: "Test", Version: "1", Category: "tools",
		Summary: "a test", About: "a test", Image: "localhost/panel-apps-test", Tag: "1",
		Dirs: []apps.Dir{{Name: "config", At: "/config"}, {Name: "cache", At: "/cache"}},
		Folders: []apps.Folder{{ID: "media", Label: "Media", Default: "/srv/media", At: "/media"},
			{ID: "drop", Label: "Drop", Default: "/srv/drop", At: "/drop", Write: true}},
		Ports:  []apps.Port{{Name: "web", Proto: "tcp", Port: 8096, Scope: "local", Web: true}},
		Health: apps.Health{Port: 8096, Path: "/"},
		// A first file (1.128.1), as Plex's settings are.
		FirstFiles: []apps.FirstFile{{Dir: "config", Path: "Its Settings/first.xml", Content: "<first/>\n"}}}
}

// fold is the test application's two folders: media at lib, drop beside it.
func fold(lib string) map[string]string {
	return map[string]string{"media": lib, "drop": filepath.Join(filepath.Dir(lib), "drop")}
}

// A library outside /tmp, which CheckLibrary refuses: under /srv, removed after.
func testLibrary(t *testing.T) string {
	t.Helper()
	base, err := os.MkdirTemp("/srv", "panel-apps-test-")
	if err != nil {
		t.Skipf("cannot make a folder under /srv: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	return base
}

func TestAnApplicationIsSetUpRunAsItsUnitSaysAndRemoved(t *testing.T) {
	a := testApp(t)
	lib := filepath.Join(testLibrary(t), "My Films")
	dir := t.TempDir()
	calls := filepath.Join(dir, "systemctl.log")
	systemctl := filepath.Join(dir, "systemctl")
	os.WriteFile(systemctl, []byte("#!/bin/sh\necho \"$@\" >> "+calls+"\n[ \"$1\" = is-active ] && exit 3\nexit 0\n"), 0o755)
	l := NewLocal(Config{Logger: log.New(io.Discard, "", 0), Apps: AppConfig{
		UnitDir: filepath.Join(dir, "units"), DataRoot: filepath.Join(dir, "apps"),
		Systemctl: systemctl, Account: "nobody",
		Lookup: func(id string) (apps.App, bool) { return a, id == a.ID },
	}})
	os.MkdirAll(filepath.Join(dir, "units"), 0o755)
	nobody := func() (int, int) {
		out, _ := exec.Command("id", "-u", "nobody").Output()
		u, _ := strconv.Atoi(strings.TrimSpace(string(out)))
		out, _ = exec.Command("id", "-g", "nobody").Output()
		g, _ := strconv.Atoi(strings.TrimSpace(string(out)))
		return u, g
	}
	uid, gid := nobody()
	ctx := context.Background()

	var seen []string
	out, err := l.App(ctx, AppRequest{Op: "setup", App: a.ID, Folders: fold(lib)}, func(s string) { seen = append(seen, s) })
	if err != nil {
		t.Fatalf("setup: %v (%s)", err, out)
	}
	if !strings.Contains(out, "made "+lib) {
		t.Errorf("it did not say it made the folder: %q", out)
	}
	if fi, err := os.Stat(lib); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o755 {
		t.Errorf("the library: %v %v", fi, err)
	}
	for _, d := range []string{"", "config", "cache"} {
		p := filepath.Join(dir, "apps", a.ID, d)
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		st := fi.Sys().(*syscall.Stat_t)
		// The data directory root's, open to the group; what is in it the account's.
		owner := uid
		if d == "" {
			owner = 0
		}
		if int(st.Uid) != owner || int(st.Gid) != gid || fi.Mode().Perm() != 0o750 {
			t.Errorf("%s is %d:%d %v, want %d:%d and 0750", p, st.Uid, st.Gid, fi.Mode().Perm(), owner, gid)
		}
	}
	/* Its first file, written before its first start, the account's
	 * (1.128.1); and said. */
	first := filepath.Join(dir, "apps", a.ID, "config", "Its Settings", "first.xml")
	if fi, err := os.Stat(first); err != nil || fi.Sys().(*syscall.Stat_t).Uid != uint32(uid) || fi.Mode().Perm() != 0o600 {
		t.Errorf("its first file: %v %v", fi, err)
	}
	if !strings.Contains(out, "wrote its first settings (Its Settings/first.xml)") {
		t.Errorf("not said: %q", out)
	}
	unitPath := filepath.Join(dir, "units", a.Unit())
	b, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatal(err)
	}
	unit := string(b)
	if got, ok := apps.ReadUnit(unit); !ok || got.Folders["media"] != lib || got.Ref != a.Ref() {
		t.Errorf("the unit says %+v", got)
	}
	log1, _ := os.ReadFile(calls)
	if string(log1) != "daemon-reload\nis-active --quiet panel-paneltest.service\n" {
		t.Errorf("systemctl was asked:\n%s", log1)
	}

	/* The unit's own command line, run as systemd would run it: Podman
	 * takes every option, and the container is the panel's, as the
	 * account, on the machine's network, with the folder read-only. */
	os.WriteFile(filepath.Join(lib, "film.mkv"), []byte("x"), 0o644)
	// Writable by anyone, so only the read-only mount stops a write.
	os.Chmod(lib, 0o777)
	run := filepath.Join(dir, "run")
	os.MkdirAll(run, 0o755)
	start := unitLine(t, unit, "ExecStart", run, a.Unit())
	/* --cgroups=split puts the container in the unit's own cgroup, which
	 * only exists where systemd runs the machine and started the unit.
	 * Everything else on the line is Podman's to accept or refuse here. */
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		var kept []string
		for _, w := range start {
			if w != "--cgroups=split" {
				kept = append(kept, w)
			}
		}
		if len(kept) != len(start)-1 {
			t.Fatal("the unit has no --cgroups=split")
		}
		start = kept
	}
	exec.Command("podman", "rm", "-f", "-t", "0", a.Container()).Run()
	t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t", "0", a.Container()).Run() })
	if out, err := exec.Command(start[0], start[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("ExecStart: %v\n%s\n%v", err, out, start)
	}
	inspect := func(f string) string {
		out, _ := exec.Command("podman", "inspect", "-f", f, a.Container()).Output()
		return strings.TrimSpace(string(out))
	}
	if got := inspect(`{{index .Config.Labels "io.panel.module"}} {{index .Config.Labels "io.panel.unit"}} {{.HostConfig.NetworkMode}} {{.Config.User}}`); got != "apps panel-paneltest.service host "+strconv.Itoa(uid)+":"+strconv.Itoa(gid) {
		t.Errorf("the container is %q", got)
	}
	if out, err := exec.Command("podman", "exec", a.Container(), "sh", "-c", "cat /media/film.mkv; touch /media/new 2>&1; touch /config/ok && echo wrote").CombinedOutput(); !strings.Contains(string(out), "x") ||
		!strings.Contains(string(out), "Read-only") || !strings.Contains(string(out), "wrote") {
		t.Errorf("inside it: %v %s", err, out)
	}
	/* The folder it writes: made by the installer, the account's, and
	 * writable from inside -- as the one it reads is not. */
	drop := filepath.Join(filepath.Dir(lib), "drop")
	if fi, err := os.Stat(drop); err != nil || int(fi.Sys().(*syscall.Stat_t).Uid) != uid {
		t.Errorf("the folder it writes: %v %v", fi, err)
	}
	if out, err := exec.Command("podman", "exec", a.Container(), "sh", "-c", "echo hi > /drop/note && echo wrote").CombinedOutput(); !strings.Contains(string(out), "wrote") {
		t.Errorf("writing its folder: %v %s", err, out)
	}
	// No capabilities, and none to gain (review, 1.108.0).
	if out, _ := exec.Command("podman", "exec", a.Container(), "sh", "-c", "grep -E '^(CapEff|CapBnd|NoNewPrivs)' /proc/self/status").CombinedOutput(); !strings.Contains(string(out), "CapEff:\t0000000000000000") ||
		!strings.Contains(string(out), "CapBnd:\t0000000000000000") || !strings.Contains(string(out), "NoNewPrivs:\t1") {
		t.Errorf("its privileges:\n%s", out)
	}
	for _, key := range []string{"ExecStop", "ExecStopPost"} {
		argv := unitLine(t, unit, key, run, a.Unit())
		if out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput(); err != nil {
			t.Errorf("%s: %v %s", key, err, out)
		}
	}
	if got := inspect("{{.State.Status}}"); got != "" {
		t.Errorf("after ExecStopPost the container is still there: %q", got)
	}

	// Again, with nothing to do: nothing is pulled, nothing restarted.
	if out, err := l.App(ctx, AppRequest{Op: "setup", App: a.ID, Folders: fold(lib)}, nil); err != nil || out != "already set up" {
		t.Errorf("a second setup: %q %v", out, err)
	}

	// Removed, with its data: the unit, the image and the directories go.
	out, err = l.App(ctx, AppRequest{Op: "remove", App: a.ID, Purge: true}, nil)
	if err != nil {
		t.Fatalf("remove: %v (%s)", err, out)
	}
	if _, err := os.Stat(unitPath); !os.IsNotExist(err) {
		t.Error("the unit is still there")
	}
	if exec.Command("podman", "image", "exists", a.Ref()).Run() == nil {
		t.Error("the image is still there")
	}
	if _, err := os.Stat(filepath.Join(dir, "apps", a.ID)); !os.IsNotExist(err) {
		t.Error("its data is still there")
	}
	if _, err := os.Stat(filepath.Join(lib, "film.mkv")); err != nil {
		t.Error("the person's folder was touched")
	}
	log2, _ := os.ReadFile(calls)
	if !strings.Contains(string(log2), "disable --now panel-paneltest.service\n") {
		t.Errorf("it was not stopped:\n%s", log2)
	}
}

func TestAnApplicationIsNotSetUpWhereItMustNotBe(t *testing.T) {
	a := testApp(t)
	base := testLibrary(t)
	dir := t.TempDir()
	systemctl := filepath.Join(dir, "systemctl")
	os.WriteFile(systemctl, []byte("#!/bin/sh\nexit 3\n"), 0o755)
	l := NewLocal(Config{Logger: log.New(io.Discard, "", 0), Apps: AppConfig{
		UnitDir: filepath.Join(dir, "units"), DataRoot: filepath.Join(dir, "apps"),
		Systemctl: systemctl, Account: "nobody",
		Lookup: func(id string) (apps.App, bool) { return a, id == a.ID },
	}})
	os.MkdirAll(filepath.Join(dir, "units"), 0o755)
	ctx := context.Background()

	// A folder that leads into /etc through a link.
	os.Symlink("/etc", filepath.Join(base, "sneaky"))
	if _, err := l.App(ctx, AppRequest{Op: "setup", App: a.ID, Folders: fold(filepath.Join(base, "sneaky", "films"))}, nil); err == nil ||
		!strings.Contains(err.Error(), "/etc") {
		t.Errorf("a folder through a link to /etc: %v", err)
	}
	if _, err := os.Stat("/etc/films"); err == nil {
		t.Fatal("/etc/films was made")
	}
	// A unit of that name that somebody else wrote is left alone.
	unitPath := filepath.Join(dir, "units", a.Unit())
	os.WriteFile(unitPath, []byte("[Service]\nExecStart=/bin/true\n"), 0o644)
	if _, err := l.App(ctx, AppRequest{Op: "setup", App: a.ID, Folders: fold(filepath.Join(base, "films"))}, nil); err == nil {
		t.Error("somebody else's unit was replaced")
	}
	if _, err := l.App(ctx, AppRequest{Op: "remove", App: a.ID}, nil); err == nil {
		t.Error("somebody else's unit was removed")
	}
	if b, _ := os.ReadFile(unitPath); string(b) != "[Service]\nExecStart=/bin/true\n" {
		t.Errorf("it was changed: %q", b)
	}
	// Root is never the account.
	l.cfg.Apps.Account = "root"
	os.Remove(unitPath)
	if _, err := l.App(ctx, AppRequest{Op: "setup", App: a.ID, Folders: fold(filepath.Join(base, "films"))}, nil); err == nil ||
		!strings.Contains(err.Error(), "root") {
		t.Errorf("run as root: %v", err)
	}
}

/* A folder reached through a link is mounted where the link led when it
 * was chosen, not where it may lead later (review, 1.108.0). */
func TestTheUnitMountsTheFolderAsItResolved(t *testing.T) {
	a := testApp(t)
	base := testLibrary(t)
	os.MkdirAll(filepath.Join(base, "disk", "films"), 0o755)
	os.Symlink(filepath.Join(base, "disk"), filepath.Join(base, "usb"))
	dir := t.TempDir()
	systemctl := filepath.Join(dir, "systemctl")
	os.WriteFile(systemctl, []byte("#!/bin/sh\n[ \"$1\" = is-active ] && exit 3\nexit 0\n"), 0o755)
	l := NewLocal(Config{Logger: log.New(io.Discard, "", 0), Apps: AppConfig{
		UnitDir: filepath.Join(dir, "units"), DataRoot: filepath.Join(dir, "apps"),
		Systemctl: systemctl, Account: "nobody",
		Lookup: func(id string) (apps.App, bool) { return a, id == a.ID },
	}})
	os.MkdirAll(filepath.Join(dir, "units"), 0o755)
	ctx := context.Background()
	if out, err := l.App(ctx, AppRequest{Op: "setup", App: a.ID, Folders: fold(filepath.Join(base, "usb", "films"))}, nil); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "units", a.Unit()))
	if got, _ := apps.ReadUnit(string(b)); got.Folders["media"] != filepath.Join(base, "disk", "films") {
		t.Errorf("the unit mounts %q", got.Folders["media"])
	}
	// Asked to keep the folder, with none given: the unit's.
	if out, err := l.App(ctx, AppRequest{Op: "setup", App: a.ID, Keep: true}, nil); err != nil || out != "already set up" {
		t.Errorf("keep: %q %v", out, err)
	}
	if got, _ := apps.ReadUnit(string(mustReadFile(t, filepath.Join(dir, "units", a.Unit())))); got.Folders["media"] != filepath.Join(base, "disk", "films") {
		t.Errorf("keep changed the folder to %q", got.Folders["media"])
	}
}

func mustReadFile(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Only an account the panel made is the application's, or deleted by a purge.
func TestAnAccountOfThatNameIsTheApplicationsOnlyIfThePanelMadeIt(t *testing.T) {
	dir := t.TempDir()
	passwd := filepath.Join(dir, "passwd")
	l := NewLocal(Config{Logger: log.New(io.Discard, "", 0), Apps: AppConfig{Passwd: passwd}})
	for want, line := range map[bool]string{
		true:  "panel-jellyfin:x:990:990:Jellyfin, for the panel:/nonexistent:/usr/sbin/nologin",
		false: "panel-jellyfin:x:1001:1001:Jelly Fin,,,:/home/panel-jellyfin:/bin/bash",
	} {
		os.WriteFile(passwd, []byte("root:x:0:0:root:/root:/bin/bash\n"+line+"\n"), 0o644)
		if got := l.ownAccount(apps.Jellyfin); got != want {
			t.Errorf("%s: %v", line, got)
		}
	}
}

/* Removing an app removes the image its unit runs -- an older release,
 * if it was never updated -- as well as this release's (review, 1.109.0). */
func TestRemovingAnAppRemovesTheImageItsUnitRuns(t *testing.T) {
	dir := t.TempDir()
	log1 := filepath.Join(dir, "podman.log")
	podman := filepath.Join(dir, "podman")
	// Every image exists; everything is logged.
	os.WriteFile(podman, []byte("#!/bin/sh\necho \"$@\" >> "+log1+"\nexit 0\n"), 0o755)
	systemctl := filepath.Join(dir, "systemctl")
	os.WriteFile(systemctl, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	l := NewLocal(Config{Logger: log.New(io.Discard, "", 0), Apps: AppConfig{
		UnitDir: filepath.Join(dir, "units"), DataRoot: filepath.Join(dir, "apps"),
		Podman: podman, Systemctl: systemctl, Account: "nobody",
	}})
	os.MkdirAll(filepath.Join(dir, "units"), 0o755)
	older := "docker.io/jellyfin/jellyfin@sha256:" + strings.Repeat("1", 64)
	os.WriteFile(filepath.Join(dir, "units", apps.Jellyfin.Unit()), []byte(apps.Marker+" (the Apps module, panel-installd).\n"+
		"# panel-app: jellyfin 12.0 "+older+"\n# panel-folder: media /srv/media\n\n[Unit]\n"), 0o644)
	out, err := l.App(context.Background(), AppRequest{Op: "remove", App: "jellyfin"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log1)
	if !strings.Contains(string(b), "rmi "+older+"\n") || !strings.Contains(string(b), "rmi "+apps.Jellyfin.Ref()+"\n") {
		t.Errorf("podman was asked:\n%s", b)
	}
	if !strings.Contains(out, "removed Jellyfin 12.0") {
		t.Errorf("said: %s", out)
	}
}
