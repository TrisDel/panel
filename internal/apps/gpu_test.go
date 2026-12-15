package apps

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

/* The graphics chip in an app's run (1.126.0): its node and its group,
 * only for an app that takes one and only when there is one; written in
 * the unit's header and read back; nothing that is not a render node. */
func TestAnAppIsGivenTheGraphicsChip(t *testing.T) {
	p := UnitParams{Podman: "/usr/bin/podman", DataRoot: "/var/lib/panel-apps", UID: 990, GID: 990,
		Folders: map[string]string{"media": "/srv/media"}, GPU: &GPUDevice{Path: "/dev/dri/renderD128", GID: 992}}
	args, err := Jellyfin.RunArgs(p, "panel-jellyfin")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(" "+strings.Join(args, " ")+" ", " --device /dev/dri/renderD128:/dev/dri/renderD128 --group-add 992 ") {
		t.Errorf("not given: %v", args)
	}
	u, _ := Jellyfin.UnitFile(p)
	if in, _ := ReadUnit(u); in.GPU != "/dev/dri/renderD128" {
		t.Errorf("the unit does not say it: %+v", in)
	}
	// An app that does not take one is not given it.
	st, _ := Get("syncthing")
	if st.GPU {
		t.Fatal("Syncthing takes the chip")
	}
	sp := p
	sp.Folders = st.DefaultFolders()
	if args, _ := st.RunArgs(sp, "x"); strings.Contains(strings.Join(args, " "), "--device") {
		t.Errorf("Syncthing given the chip: %v", args)
	}
	if u, _ := st.UnitFile(sp); strings.Contains(u, "panel-gpu") {
		t.Error("Syncthing's unit says a chip")
	}
	// None: nothing.
	p.GPU = nil
	if args, _ := Jellyfin.RunArgs(p, "x"); strings.Contains(strings.Join(args, " "), "--device") {
		t.Errorf("given a chip there is none of: %v", args)
	}
	for _, bad := range []GPUDevice{{Path: "/dev/sda", GID: 6}, {Path: "/dev/dri/renderD128 --privileged", GID: 992},
		{Path: "/dev/dri/renderD128", GID: 0}} {
		p.GPU = &bad
		if _, err := Jellyfin.RunArgs(p, "x"); err == nil {
			t.Errorf("%+v was given", bad)
		}
	}
}

func TestFindGPU(t *testing.T) {
	root := t.TempDir()
	if FindGPU(root) != nil {
		t.Error("a chip found where there is no dri")
	}
	os.MkdirAll(filepath.Join(root, "dri"), 0o755)
	os.WriteFile(filepath.Join(root, "dri", "renderD127"), nil, 0o644) // a file, not a device
	if FindGPU(root) != nil {
		t.Error("a plain file taken for a render node")
	}
	if os.Geteuid() != 0 {
		t.Skip("making a device node needs root")
	}
	node := filepath.Join(root, "dri", "renderD128")
	if err := syscall.Mknod(node, syscall.S_IFCHR|0o660, int(226<<8|128)); err != nil {
		t.Skipf("mknod: %v", err)
	}
	os.Chown(node, 0, 992)
	if g := FindGPU(root); g == nil || g.Path != node || g.GID != 992 {
		t.Errorf("found %+v", g)
	}
}

/* Plex's first settings (1.128.1): written before its first start, its
 * account's and 0600, the directory on the way made; one there already
 * left alone; a link the account put in its directory never followed. */
func TestFirstFiles(t *testing.T) {
	plex, _ := Get("plex")
	if len(plex.FirstFiles) != 1 || !strings.Contains(plex.FirstFiles[0].Content, `GdmEnabled="0"`) ||
		!strings.Contains(plex.FirstFiles[0].Content, `DlnaEnabled="0"`) || !strings.Contains(plex.FirstFiles[0].Content, `collectUsageData="0"`) ||
		!strings.Contains(plex.FirstFiles[0].Content, `sendCrashReports="0"`) || !strings.Contains(plex.FirstFiles[0].Content, `PublishServerOnPlexOnlineKey="0"`) {
		t.Fatalf("Plex's first settings: %+v", plex.FirstFiles)
	}
	for _, p := range plex.Ports {
		if p.Proto == "udp" {
			t.Errorf("a discovery port opened with discovery off: %+v", p)
		}
	}
	data := t.TempDir()
	os.MkdirAll(filepath.Join(data, "config"), 0o750)
	uid, gid := os.Getuid(), os.Getgid()
	wrote, err := plex.WriteFirstFiles(data, uid, gid)
	if err != nil || len(wrote) != 1 {
		t.Fatalf("%v %v", wrote, err)
	}
	f := filepath.Join(data, "config", "Plex Media Server", "Preferences.xml")
	b, _ := os.ReadFile(f)
	fi, _ := os.Stat(f)
	if string(b) != plex.FirstFiles[0].Content || fi.Mode().Perm() != 0o600 {
		t.Errorf("written: %v %s", fi.Mode(), b)
	}
	os.WriteFile(f, []byte("<Preferences MachineIdentifier=\"x\"/>"), 0o600)
	if wrote, err := plex.WriteFirstFiles(data, uid, gid); err != nil || len(wrote) != 0 {
		t.Errorf("a second setup over Plex's own: %v %v", wrote, err)
	}
	if b, _ := os.ReadFile(f); !strings.Contains(string(b), "MachineIdentifier") {
		t.Error("Plex's own replaced")
	}
	// A link where the directory would be: not followed out.
	data2 := t.TempDir()
	outside := t.TempDir()
	os.MkdirAll(filepath.Join(data2, "config"), 0o750)
	os.Symlink(outside, filepath.Join(data2, "config", "Plex Media Server"))
	if _, err := plex.WriteFirstFiles(data2, uid, gid); err == nil {
		t.Error("written through a link")
	}
	if left, _ := os.ReadDir(outside); len(left) != 0 {
		t.Errorf("written outside its directory: %v", left)
	}
	// A link where the file would be: left alone, not written through.
	data3 := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere")
	os.WriteFile(target, []byte("theirs"), 0o644)
	os.MkdirAll(filepath.Join(data3, "config", "Plex Media Server"), 0o750)
	os.Symlink(target, filepath.Join(data3, "config", "Plex Media Server", "Preferences.xml"))
	if wrote, err := plex.WriteFirstFiles(data3, uid, gid); err != nil || len(wrote) != 0 {
		t.Errorf("over a link: %v %v", wrote, err)
	}
	if b, _ := os.ReadFile(target); string(b) != "theirs" {
		t.Errorf("written through a link: %s", b)
	}
	// What a first file may be.
	for _, bad := range []FirstFile{{Dir: "nope", Path: "a"}, {Dir: "config", Path: "../a"}, {Dir: "config", Path: "/etc/a"},
		{Dir: "config", Path: "a/./b"}, {Dir: "config", Path: "a\\nb"}, {Dir: "config", Path: "a", Content: strings.Repeat("x", 9000)}} {
		q := plex
		q.FirstFiles = []FirstFile{bad}
		if q.Validate() == nil {
			t.Errorf("%+v taken", bad)
		}
	}
}

/* Plex's search (1.128.3, decisions 165-166): its recipe keeps its
 * account off the network's multicast and names the ports the search
 * listens on, which are never opened; what such a port may be. */
func TestClosedPortsAndNoMulticast(t *testing.T) {
	plex, _ := Get("plex")
	if !plex.NoMulticast || len(plex.ClosedPorts) != 2 ||
		plex.ClosedPorts[0] != (ClosedPort{Name: plex.ClosedPorts[0].Name, Proto: "udp", Port: 1901}) ||
		plex.ClosedPorts[1] != (ClosedPort{Name: plex.ClosedPorts[1].Name, Proto: "udp", Port: 0}) {
		t.Fatalf("Plex's: %v %+v", plex.NoMulticast, plex.ClosedPorts)
	}
	for _, id := range []string{"jellyfin", "syncthing", "trek"} {
		if a, _ := Get(id); a.NoMulticast || len(a.ClosedPorts) != 0 {
			t.Errorf("%s asks it too", id)
		}
	}
	for _, bad := range []ClosedPort{{Proto: "udp", Port: 1901}, {Name: "x", Proto: "sctp", Port: 1}, {Name: "x", Proto: "tcp", Port: 0},
		{Name: "x", Proto: "udp", Port: -1}, {Name: "x", Proto: "udp", Port: 70000}, {Name: "x", Proto: "tcp", Port: 32400}} {
		q := plex
		q.ClosedPorts = append(append([]ClosedPort{}, plex.ClosedPorts...), bad)
		if q.Validate() == nil {
			t.Errorf("%+v taken", bad)
		}
	}
	q := plex
	q.ClosedPorts = append(append([]ClosedPort{}, plex.ClosedPorts...), plex.ClosedPorts[0])
	if q.Validate() == nil {
		t.Error("the same closed port twice taken")
	}
}

/* Plex is offered on amd64 from 1.128.4: the operator's certify of
 * 1.128.3 on the media box passed, for this recipe's exact image, with its
 * search's ports closed. Not on arm64, where it was never certified. */
func TestPlexIsCertifiedOnAmd64Only(t *testing.T) {
	plex, _ := Get("plex")
	r, ok := Certified(plex, "amd64")
	if !ok || r.Panel != "1.128.3" {
		t.Fatalf("amd64: %v %+v", ok, r)
	}
	ports := r.Checks[len(r.Checks)-1]
	if !ports.OK || !strings.Contains(ports.Detail, "closed to the network, as its recipe says: udp/1901") {
		t.Errorf("its ports: %+v", ports)
	}
	if _, ok := Certified(plex, "arm64"); ok {
		t.Error("offered on arm64")
	}
}

/* Every app runs without its image's own health check (1.132.0, decision
 * 177), and its unit says so, which is how one written before is told. */
func TestNoAppRunsItsImagesHealthCheck(t *testing.T) {
	n := 0
	for _, a := range All() {
		n++
		args, err := a.RunArgs(UnitParams{DataRoot: DataRoot, Folders: a.DefaultFolders(), UID: 990, GID: 985}, a.Container())
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, x := range args {
			found = found || x == "--health-cmd=none"
		}
		if !found {
			t.Errorf("%s runs its image's health check: %v", a.ID, args)
		}
		u, err := a.UnitFile(UnitParams{Podman: "/usr/bin/podman", DataRoot: DataRoot, Folders: a.DefaultFolders(), UID: 990, GID: 985})
		if err != nil {
			t.Fatal(err)
		}
		if in, ok := ReadUnit(u); !ok || !in.NoImageHealth {
			t.Errorf("%s's unit does not say so: %+v", a.ID, in)
		}
		if in, _ := ReadUnit(strings.Replace(u, "# panel-health: none\n", "", 1)); in.NoImageHealth {
			t.Errorf("%s: a unit from before is taken as without it", a.ID)
		}
	}
	if n < 4 {
		t.Errorf("only %d apps looked at", n)
	}
}
