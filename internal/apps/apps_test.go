package apps

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAFolderIsAPlainFolderOutsideTheSystem(t *testing.T) {
	for _, ok := range []string{"/srv/media", "/mnt/usb", "/media/pi/My Films", "/home/anna/Videos", "/data", "/opt/media"} {
		if err := CheckLibrary(ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "srv/media", "/srv/media/", "/srv//media", "/srv/../etc", "/",
		"/etc", "/etc/ssh", "/usr/share", "/var/lib/docker", "/root/films", "/boot",
		"/srv/a:b", `/srv/a"b`, `/srv/a\b`, "/srv/50%", "/srv/$HOME", "/srv/a\nb", "/srv/it's",
		"/var/lib/panel/apps/jellyfin", "/proc/1"} {
		if err := CheckLibrary(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestTheCatalogueHasItsRecipes(t *testing.T) {
	var ids []string
	for _, a := range All() {
		ids = append(ids, a.ID)
	}
	if strings.Join(ids, " ") != "jellyfin plex syncthing trek yuvomi" {
		t.Errorf("catalogue: %v", ids)
	}
	if Jellyfin.ID != "jellyfin" || Jellyfin.WebPort() != 8096 || !Jellyfin.FirstRun {
		t.Errorf("Jellyfin: %+v", Jellyfin)
	}
}

func TestJellyfinsUnitIsAsItWas(t *testing.T) {
	u, err := Jellyfin.UnitFile(UnitParams{Podman: "/usr/bin/podman", DataRoot: DataRoot,
		Folders: map[string]string{"media": "/media/pi/My Films"}, UID: 990, GID: 985})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"--user 990:985",
		"--network host",
		"--pull=never",
		"--label io.panel.module=apps --label io.panel.unit=panel-jellyfin.service",
		`--volume "/media/pi/My Films:/media:ro"`,
		"--volume /var/lib/panel/apps/jellyfin/config:/config",
		"--volume /var/lib/panel/apps/jellyfin/cache:/cache",
		"docker.io/jellyfin/jellyfin@sha256:78d3ea1207d1322471fcac39a614f004f2ccf7e878f95ab2977d752f07e4dd7e\n",
		`RequiresMountsFor=/var/lib/panel/apps/jellyfin "/media/pi/My Films"`,
		"CPUWeight=50", "MemoryHigh=75%\n", "Type=notify", "WantedBy=multi-user.target",
		"--cap-drop=all --security-opt=no-new-privileges", "Delegate=yes\n", "KillMode=mixed\n",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("the unit does not have %q:\n%s", want, u)
		}
	}
	if strings.Contains(u, "privileged") || strings.Contains(u, "--user 0") {
		t.Error("it runs as root")
	}
	got, ok := ReadUnit(u)
	if !ok || got.ID != "jellyfin" || got.Version != "12.1" || got.Ref != Jellyfin.Ref() || got.Folders["media"] != "/media/pi/My Films" {
		t.Errorf("read back %+v %v", got, ok)
	}
	if _, ok := ReadUnit("[Unit]\nDescription=someone else's\n"); ok {
		t.Error("a unit the panel did not write was read as the panel's")
	}
	if _, err := Jellyfin.UnitFile(UnitParams{Podman: "/usr/bin/podman", DataRoot: DataRoot,
		Folders: map[string]string{"media": "/etc"}}); err == nil {
		t.Error("a unit was written for /etc")
	}
	if _, err := Jellyfin.UnitFile(UnitParams{Podman: "/usr/bin/podman", DataRoot: DataRoot,
		Folders: map[string]string{}}); err == nil {
		t.Error("a unit was written without its folder")
	}
}

// A unit written by 1.108 -- the operator's Pi's -- is read as Jellyfin's, its folder included.
func TestAUnitFrom1108IsRead(t *testing.T) {
	old := "# Written by the panel (the media module, panel-installd). Rewritten when its folder\n" +
		"# changes or the panel moves it to a new release; removed with the module.\n" +
		"# Changes made here are lost.\n" +
		"# panel-app: jellyfin 12.1 docker.io/jellyfin/jellyfin@sha256:78d3ea1207d1322471fcac39a614f004f2ccf7e878f95ab2977d752f07e4dd7e\n" +
		"# panel-library: /srv/media\n\n[Unit]\n"
	got, ok := ReadUnit(old)
	if !ok || got.ID != "jellyfin" || got.Ref != Jellyfin.Ref() || got.Folders["media"] != "/srv/media" {
		t.Errorf("%+v %v", got, ok)
	}
}

/* TREK (1.121.0): its program started directly, as the panel runs apps --
 * the image's own command starts as root to switch user, which an app
 * with no capabilities cannot -- and its first administrator passed only
 * by name, from the add-on's root-only file, never written in the unit. */
func TestTreksUnitStartsItsProgramAndKeepsItsFirstAdministratorOut(t *testing.T) {
	a, ok := Get("trek")
	if !ok {
		t.Fatal("no TREK")
	}
	u, err := a.UnitFile(UnitParams{Podman: "/usr/bin/podman", DataRoot: DataRoot, Folders: map[string]string{}, UID: 992, GID: 992})
	if err != nil {
		t.Fatal(err)
	}
	ref := a.Ref() + " node --require tsconfig-paths/register dist/index.js\n"
	for _, want := range []string{"--env ADMIN_EMAIL --env ADMIN_PASSWORD ", "--workdir /app/server ",
		"EnvironmentFile=-/var/db/panel/apps/trek.first.env\n", "--env COOKIE_SECURE=false ",
		"--volume /var/lib/panel/apps/trek/data:/app/data ", "--volume /var/lib/panel/apps/trek/uploads:/app/uploads ",
		"--user 992:992 ", "--cap-drop=all "} {
		if !strings.Contains(u, want) {
			t.Errorf("no %q:\n%s", want, u)
		}
	}
	if !strings.Contains(u, strings.TrimSuffix(ref, "\n")) {
		t.Errorf("not started as its program:\n%s", u)
	}
	if strings.Contains(u, "ADMIN_PASSWORD=") || strings.Contains(u, "gosu") {
		t.Errorf("a password in the unit, or the image's own command:\n%s", u)
	}
	// The new parts of a recipe are held as strictly as the rest.
	for _, bad := range []func(*App){
		func(b *App) { b.Command = []string{"node; rm -rf /"} },
		func(b *App) { b.Command = []string{"$HOME"} },
		func(b *App) { b.Workdir = "/app/../etc" },
		func(b *App) { b.Workdir = "relative" },
		func(b *App) { b.FirstEnv = []string{"admin_email"} },
		func(b *App) { b.FirstEnv = []string{"A=B"} },
		func(b *App) { b.Addon, b.FirstRun = "", false },
	} {
		b := a
		b.Command = append([]string{}, a.Command...)
		bad(&b)
		if err := b.Validate(); err == nil {
			t.Errorf("accepted: workdir %q command %q first %q addon %q", b.Workdir, b.Command, b.FirstEnv, b.Addon)
		}
	}
}

func TestSyncthingsUnitWritesItsFolderAndOpensOnlyItsPorts(t *testing.T) {
	a, _ := Get("syncthing")
	u, err := a.UnitFile(UnitParams{Podman: "/usr/bin/podman", DataRoot: DataRoot,
		Folders: map[string]string{"sync": "/srv/sync"}, UID: 991, GID: 991})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--volume /srv/sync:/var/syncthing/Sync ", "--volume /var/lib/panel/apps/syncthing/config:/var/syncthing/config",
		"MemoryHigh=50%\n", "# panel-folder: sync /srv/sync\n"} {
		if !strings.Contains(u, want) {
			t.Errorf("no %q:\n%s", want, u)
		}
	}
	if strings.Contains(u, "/srv/sync:/var/syncthing/Sync:ro") {
		t.Error("Syncthing's folder is read-only: it could not sync")
	}
}

func TestARecipeIsHeldToWhatAUnitTakes(t *testing.T) {
	good := Jellyfin
	for name, mut := range map[string]func(*App){
		"an id with a dot":       func(a *App) { a.ID = "jelly.fin" },
		"no digest":              func(a *App) { a.Digest, a.Tag = "", "" },
		"a short digest":         func(a *App) { a.Digest = "sha256:abc" },
		"an image with a space":  func(a *App) { a.Image = "docker.io/x y" },
		"a port to anywhere":     func(a *App) { a.Ports = []Port{{Name: "x", Proto: "tcp", Port: 8096, Scope: "anywhere", Web: true}} },
		"a setting with a $":     func(a *App) { a.Env = []Env{{Name: "X", Value: "$HOME"}} },
		"a setting with a space": func(a *App) { a.Env = []Env{{Name: "X", Value: "a b"}} },
		"a default in /etc":      func(a *App) { a.Folders = []Folder{{ID: "media", Label: "x", Default: "/etc", At: "/media"}} },
		"two mounts at one place": func(a *App) {
			a.Dirs = []Dir{{Name: "config", At: "/media"}}
		},
		"a health check off its ports": func(a *App) { a.Health = Health{Port: 9999, Path: "/"} },
		"an unknown add-on":            func(a *App) { a.Addon = "shell" },
		"first run without an add-on":  func(a *App) { a.Addon = "" },
		"a mount point with a colon":   func(a *App) { a.Dirs = []Dir{{Name: "config", At: "/con:fig"}} },
		"memory as bytes":              func(a *App) { a.MemoryHigh = "2G" },
	} {
		a := good
		a.Ports = append([]Port{}, good.Ports...)
		mut(&a)
		if err := a.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := good.Validate(); err != nil {
		t.Errorf("Jellyfin: %v", err)
	}
}

func TestAnAppIsOfferedOnlyWhereItsExactImageWasCertified(t *testing.T) {
	a := Jellyfin
	defer func(saved map[string]Report) { reports = saved }(reports)
	reports = map[string]Report{
		"jellyfin/arm64": {App: "jellyfin", Arch: "arm64", Version: a.Version, Digest: a.Digest, Passed: true},
		"jellyfin/amd64": {App: "jellyfin", Arch: "amd64", Version: a.Version, Digest: a.Digest, Passed: false},
	}
	if _, ok := Certified(a, "arm64"); !ok {
		t.Error("not offered on arm64, which passed")
	}
	if _, ok := Certified(a, "amd64"); ok {
		t.Error("offered on amd64, which failed")
	}
	if _, ok := Certified(a, "riscv64"); ok {
		t.Error("offered where it was never checked")
	}
	older := a
	older.Digest = "sha256:" + strings.Repeat("0", 64)
	if _, ok := Certified(older, "arm64"); ok {
		t.Error("a report for one image let another be offered")
	}
	t.Setenv("PANEL_TEST_APPS_TRUST", "jellyfin")
	if _, ok := Certified(a, "amd64"); !ok {
		t.Error("a test's trust was not honoured")
	}
}

/* systemd itself reads the files, where this machine has it: the quoting of
 * a folder with a space, the % escapes, every setting's name. */
func TestSystemdAcceptsTheUnits(t *testing.T) {
	sa, err := exec.LookPath("systemd-analyze")
	if err != nil {
		t.Skip("no systemd-analyze here")
	}
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Skip("no podman here: systemd-analyze wants ExecStart's program to exist")
	}
	for _, a := range All() {
		dir := t.TempDir()
		folders := map[string]string{}
		for _, f := range a.Folders {
			// Need not exist: systemd only reads the path here.
			folders[f.ID] = "/srv/panel test/" + f.ID
		}
		u, err := a.UnitFile(UnitParams{Podman: podman, DataRoot: dir, Folders: folders, UID: 990, GID: 985})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, a.Unit())
		os.WriteFile(path, []byte(u), 0o644)
		paths := []string{path}
		out, err := exec.Command(sa, append([]string{"verify", "--man=no"}, paths...)...).CombinedOutput()
		/* Only what it says about this file: in a container without systemd
		 * running it also complains about the machine's own units. */
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, "panel-"+a.ID) && !strings.Contains(line, "network-online.target") {
				t.Errorf("systemd-analyze on %s: %s", a.ID, line)
			}
		}
		if testing.Verbose() {
			t.Logf("systemd-analyze (%v):\n%s", err, out)
		}
	}
}

/* The check before each start refuses a folder that became a link, or
 * one under a link, and lets the folder chosen through (review, 1.109.0).
 * Run as systemd would: its $$ is a $. */
func TestAFolderSwappedForALinkIsNotMounted(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "films")
	os.Mkdir(real, 0o755)
	os.Symlink("/", filepath.Join(base, "swapped"))
	os.Mkdir(filepath.Join(base, "dir"), 0o755)
	os.Symlink(filepath.Join(base, "dir"), filepath.Join(base, "via"))
	os.Mkdir(filepath.Join(base, "dir", "sub"), 0o755)
	u, err := Jellyfin.UnitFile(UnitParams{Podman: "/usr/bin/podman", DataRoot: DataRoot,
		Folders: map[string]string{"media": "/srv/media"}, UID: 990, GID: 990})
	if err != nil {
		t.Fatal(err)
	}
	var line string
	for _, l := range strings.Split(u, "\n") {
		if strings.HasPrefix(l, "ExecStartPre=") && strings.Contains(l, "panel-folder-check") {
			line = l
		}
	}
	script, ok := strings.CutPrefix(line, "ExecStartPre=/bin/sh -c '")
	script, rest, _ := strings.Cut(script, "' ")
	if !ok || rest != "panel-folder-check /srv/media" || strings.Count(u, "panel-folder-check") != 1 {
		t.Fatalf("the check: %q", line)
	}
	script = strings.ReplaceAll(script, "$$", "$")
	for path, want := range map[string]bool{
		real: true, filepath.Join(base, "swapped"): false, filepath.Join(base, "via", "sub"): false,
		filepath.Join(base, "gone"): false,
	} {
		err := exec.Command("/bin/sh", "-c", script, "panel-folder-check", path).Run()
		if (err == nil) != want {
			t.Errorf("%s: passed %v, want %v", path, err == nil, want)
		}
	}
}

/* Each app waits for the machine's name servers before it starts
 * (1.137.0, decision 194): its container copies /etc/resolv.conf as it
 * starts, and at boot a DHCP port may not have given any yet -- Plex then
 * could not reach plex.tv until restarted. At once when there is one; on
 * after the wait when there is none; said in the unit's own lines, so a
 * unit without it is rewritten. Run as systemd would: its $$ is a $. */
func TestAnAppWaitsForTheNameServers(t *testing.T) {
	for _, a := range All() {
		folders := map[string]string{}
		for _, f := range a.Folders {
			folders[f.ID] = f.Default
		}
		u, err := a.UnitFile(UnitParams{Podman: "/usr/bin/podman", DataRoot: DataRoot, Folders: folders, UID: 990, GID: 990})
		if err != nil {
			t.Fatal(err)
		}
		want := "ExecStartPre=/bin/sh -c '" + strings.ReplaceAll(DNSWait, "$", "$$") + "'\n"
		if !strings.Contains(u, want) || strings.Index(u, want) > strings.Index(u, "ExecStart=") {
			t.Errorf("%s: no wait before its start:\n%s", a.ID, u)
		}
		if in, _ := ReadUnit(u); !in.DNSWait {
			t.Errorf("%s: its unit does not say it waits", a.ID)
		}
		if in, _ := ReadUnit(strings.Replace(u, "# panel-dns: wait\n", "", 1)); in.DNSWait {
			t.Errorf("%s: a unit without the line read as waiting", a.ID)
		}
	}
	dir := t.TempDir()
	resolv := filepath.Join(dir, "resolv.conf")
	run := func() time.Duration {
		script := strings.ReplaceAll(strings.Replace(DNSWait, "-lt 120", "-lt 2", 1), "/etc/resolv.conf", resolv)
		start := time.Now()
		if err := exec.Command("/bin/sh", "-c", script).Run(); err != nil {
			t.Errorf("the wait failed: %v", err)
		}
		return time.Since(start)
	}
	os.WriteFile(resolv, []byte("# Generated by resolvconf\nnameserver 192.168.10.1\n"), 0o644)
	if d := run(); d > 500*time.Millisecond {
		t.Errorf("waited %v with a name server there", d)
	}
	os.WriteFile(resolv, []byte("# Generated by resolvconf\n"), 0o644)
	if d := run(); d < 1500*time.Millisecond || d > 4*time.Second {
		t.Errorf("waited %v with none (want about 2 s, then on)", d)
	}
	os.Remove(resolv)
	if d := run(); d < 1500*time.Millisecond {
		t.Errorf("waited %v with no file", d)
	}
}

/* The reports that ship: Jellyfin and Syncthing passed on the operator's
 * Pi (1.109.2) and on the Protectli (amd64, 1.121.0), TREK on both
 * (1.121.1), so each is offered on both -- for its exact image. */
// No recipe ships with a stand-in digest (1.121.0: TREK's waited for the operator's).
func TestNoRecipeIsPinnedToAStandIn(t *testing.T) {
	for _, a := range All() {
		if strings.Trim(strings.TrimPrefix(a.Digest, "sha256:"), "0") == "" {
			t.Errorf("%s is pinned to %q", a.ID, a.Digest)
		}
	}
}

func TestTheShippedReportsOfferWhatPassed(t *testing.T) {
	t.Setenv("PANEL_TEST_APPS_TRUST", "")
	// Plex on amd64 only (1.128.4): the media box. (UniFi, 1.193.2, went at 1.219.0.)
	want := map[string]bool{"jellyfin/arm64": true, "jellyfin/amd64": true, "syncthing/arm64": true, "syncthing/amd64": true,
		"trek/arm64": true, "trek/amd64": true, "plex/amd64": true,
		"yuvomi/arm64": true, "yuvomi/amd64": true} // Yuvomi on the router and the NUC, 25 December (1.231.1, 1.231.2)
	for _, a := range All() {
		for _, arch := range []string{"arm64", "amd64"} {
			if _, ok := Certified(a, arch); ok != want[a.ID+"/"+arch] {
				t.Errorf("%s on %s: offered %v, want %v", a.ID, arch, ok, want[a.ID+"/"+arch])
			}
		}
	}
}

/* Plex (1.128.0, the operator's answers): run as its own account like every
 * app, so its program started directly -- not the image's s6 init, which
 * must start as root -- as one argument with its spaces, quoted in the
 * unit; Jellyfin's folder by default; the graphics chip; its ports shut
 * until it is claimed (first_run); its web page under /web. */
func TestPlexRunsWithoutItsInit(t *testing.T) {
	plex, ok := Get("plex")
	if !ok {
		t.Fatal("no Plex")
	}
	p := UnitParams{Podman: "/usr/bin/podman", DataRoot: DataRoot, Folders: plex.DefaultFolders(), UID: 991, GID: 986,
		GPU: &GPUDevice{Path: "/dev/dri/renderD128", GID: 992}}
	args, err := plex.RunArgs(p, "panel-plex")
	if err != nil {
		t.Fatal(err)
	}
	joined := "\x00" + strings.Join(args, "\x00") + "\x00"
	for _, want := range []string{"\x00--entrypoint=/usr/lib/plexmediaserver/Plex Media Server\x00",
		"\x00--user\x00991:986\x00", "\x00--cap-drop=all\x00", "\x00--env\x00PLEX_MEDIA_SERVER_APPLICATION_SUPPORT_DIR=/config\x00",
		"\x00--volume\x00/srv/media:/media:ro\x00", "\x00--device\x00/dev/dri/renderD128:/dev/dri/renderD128\x00"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no %q in %q", want, args)
		}
	}
	if args[len(args)-1] != plex.Ref() {
		t.Errorf("the image is not last, with nothing after it: %q", args[len(args)-3:])
	}
	u, _ := plex.UnitFile(p)
	if !strings.Contains(u, ` "--entrypoint=/usr/lib/plexmediaserver/Plex Media Server" `) {
		t.Errorf("the entrypoint is not one quoted argument in the unit:\n%s", u)
	}
	if !plex.FirstRun || plex.Addon != "plex" || plex.WebPath != "/web" || plex.WebPort() != 32400 || !plex.GPU ||
		plex.Folders[0].Default != Jellyfin.Folders[0].Default {
		t.Errorf("Plex: %+v", plex)
	}
	// What the entrypoint may hold.
	for _, bad := range []string{"bin/x", "/a  b", "/a/ b", "/a\"b", "/a$b", "/a/../b", "/a%b", "/a b/"} {
		q := plex
		q.Entrypoint = bad
		if q.Validate() == nil {
			t.Errorf("entrypoint %q taken", bad)
		}
	}
	q := plex
	q.WebPath = "/web"
	q.Ports = q.Ports[1:]
	if q.Validate() == nil {
		t.Error("a web path with no web port")
	}
}

/* Yuvomi (1.231.0, the operator's answers of 23 December): run as its
 * own account, so the image's entrypoint skips its root part (the chown
 * and setpriv) and runs the command as it is, as it does on TrueNAS; at
 * 3010, as TREK has 3000; documents in its own database, so no documents
 * folder; household. */
func TestYuvomisUnitStartsItsProgram(t *testing.T) {
	a, ok := Get("yuvomi")
	if !ok {
		t.Fatal("no Yuvomi")
	}
	if a.Category != "household" || a.WebPort() != 3010 || !a.FirstRun || a.Addon != "yuvomi" {
		t.Errorf("%+v", a)
	}
	u, err := a.UnitFile(UnitParams{Podman: "/usr/bin/podman", DataRoot: DataRoot, Folders: map[string]string{}, UID: 993, GID: 993})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--workdir /app ", "--env PORT=3010 ", "--env DOCUMENT_STORAGE_LOCAL_ENABLED=false ",
		"--volume /var/lib/panel/apps/yuvomi/data:/data ", "--volume /var/lib/panel/apps/yuvomi/backups:/backups ",
		"--volume /var/lib/panel/apps/yuvomi/modules:/app/modules ", "--user 993:993 ", "--cap-drop=all ",
		a.Ref() + " node server/index.js"} {
		if !strings.Contains(u, want) {
			t.Errorf("no %q:\n%s", want, u)
		}
	}
	if strings.Contains(u, "/documents") {
		t.Errorf("a documents folder:\n%s", u)
	}
}
