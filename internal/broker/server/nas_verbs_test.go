package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"panel/internal/apps"
	"panel/internal/installer"
	"panel/internal/nas"
	"panel/internal/nas/nastest"
)

/* diskOps is the installer with its disk jobs recorded: the real ones are
 * tested in package installer, on a loop device. */
type diskOps struct {
	installer.Ops
	mu    sync.Mutex
	calls []string
	fail  error
	// answers are what an op says, by op, in place of the usual (1.191.0).
	answers map[string]string
}

func (o *diskOps) Disk(ctx context.Context, r installer.DiskRequest, progress func(string)) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.calls = append(o.calls, strings.Join(strings.Fields(r.Op+" "+r.Disk+" "+r.Part+" "+r.Name+" "+r.Path+" "+r.Target+" "+r.Which+" "+r.Snap+
		map[bool]string{true: " write", false: ""}[r.Write]), " "))
	if progress != nil {
		progress("a line of the tool's")
	}
	if o.fail != nil {
		return "", o.fail
	}
	if a, ok := o.answers[r.Op]; ok {
		return a, nil
	}
	if r.Op == "folder" {
		return "panel-nas", nil
	}
	return "mounted at /srv/" + r.Name, nil
}

func (o *diskOps) said() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.Join(o.calls, "\n")
}

type nasFixture struct {
	*installFixture
	ops   *diskOps
	units string
	etc   string // passwd and group, as the stand-in tools change them
	smb   string // smb.conf
	state string // the module's state
	sc    string // what systemctl was asked
	roots nas.Roots
	logs  *lockedLog // what the verbs logged (1.167.0)
}

// lockedLog is a log the broker's goroutines may write at once.
type lockedLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func newNASFixture(t *testing.T) *nasFixture {
	t.Helper()
	f := newInstallFixture(t)
	units := filepath.Join(f.root, "units")
	os.MkdirAll(units, 0o755)
	// NAS, on, as its manifest has it: its hooks are the module's.
	f.gate = NewModuleGate(ModulesConfig{
		StatePath: filepath.Join(f.root, "modules", "state.json"),
		Modules: []ModuleInfo{{ID: NASModule, Name: "NAS",
			Packages: []string{"btrfs-progs", "gdisk", "samba", "samba-vfs-modules", "wsdd2"}}},
		DpkgStatus: filepath.Join(f.root, "status"),
		Logger:     log.New(io.Discard, "", 0),
	})
	// Its packages, installed.
	st, _ := os.ReadFile(filepath.Join(f.root, "status"))
	for _, p := range []string{"btrfs-progs", "gdisk", "samba", "samba-vfs-modules", "wsdd2"} {
		st = append(st, "Package: "+p+"\nStatus: install ok installed\n\n"...)
	}
	os.WriteFile(filepath.Join(f.root, "status"), st, 0o644)
	cfg := f.cfg
	cfg.Ops = nil
	ops := &diskOps{Ops: NewInstaller(cfg, f.gate).Ops()}
	cfg.Ops = ops
	f.in = NewInstaller(cfg, f.gate)
	f.reg = NewRegistry()
	RegisterInstallVerbs(f.reg, f.in)
	/* Shares' tools: useradd, userdel and groupadd that change a passwd
	 * and group of the test's own; a systemctl that notes what it is
	 * asked, a unit active while a file says so. */
	etc := filepath.Join(f.root, "etc")
	bin := filepath.Join(f.root, "nasbin")
	os.MkdirAll(etc, 0o755)
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(etc, "passwd"), []byte("root:x:0:0:root:/root:/bin/bash\n"+
		"nas-eve:x:1500:1500:Eve:/home/eve:/bin/bash\n"), 0o644)
	os.WriteFile(filepath.Join(etc, "group"), []byte("root:x:0:\n"), 0o644)
	sc := filepath.Join(f.root, "nas-systemctl.log")
	os.WriteFile(filepath.Join(bin, "useradd"), []byte(`#!/bin/sh
[ -e `+f.root+`/useradd-fails ] && { echo "useradd: cannot lock /etc/passwd"; exit 1; }
for n; do :; done; c=""; while [ $# -gt 0 ]; do [ "$1" = --comment ] && c="$2"; shift; done
echo "$n:x:$((900 + $(wc -l < `+etc+`/passwd))):900:$c:/nonexistent:/usr/sbin/nologin" >> `+etc+`/passwd
`), 0o755)
	os.WriteFile(filepath.Join(bin, "userdel"), []byte(`#!/bin/sh
grep -v "^$2:" `+etc+`/passwd > `+etc+`/p; cp `+etc+`/p `+etc+`/passwd
`), 0o755)
	os.WriteFile(filepath.Join(bin, "groupadd"), []byte("#!/bin/sh\necho \"$2:x:900:\" >> "+etc+"/group\n"), 0o755)
	os.WriteFile(filepath.Join(bin, "systemctl"), []byte(`#!/bin/sh
echo "$*" >> `+sc+`
case "$1" in
is-active) [ -e `+f.root+`/active-$3 ];;
is-enabled) [ -e `+f.root+`/active-$3 ];;
enable) touch `+f.root+`/active-$3;;
disable) rm -f `+f.root+`/active-$3;;
esac
`), 0o755)
	roots := nastest.Machine(t)
	logs := &lockedLog{}
	state := filepath.Join(f.root, "nas")
	smb := filepath.Join(f.root, "samba", "smb.conf")
	RegisterNASVerbs(f.reg, NASConfig{Roots: roots, UnitDir: units, MountRoot: "/srv",
		Installer: f.in, Gate: f.gate, Logger: log.New(logs, "", 0),
		StateDir: state, SmbConf: smb, Passwd: filepath.Join(etc, "passwd"),
		Systemctl: []string{filepath.Join(bin, "systemctl")}, Useradd: filepath.Join(bin, "useradd"),
		Userdel: filepath.Join(bin, "userdel"), Groupadd: filepath.Join(bin, "groupadd"),
		/* Samba's sessions: one open for nas-anna and one for nas-ben; ending
		 * one is noted. With --json, what $SMBJSON says (1.167.0). */
		Smbstatus: []string{"sh", "-c", `if [ "$1" = --json ]; then cat "` + filepath.Join(f.root, "smbstatus.json") + `"; exit; fi
printf 'PID Username Group Machine\n----\n4242 nas-anna panel-nas 192.168.1.5\n4343 nas-ben panel-nas 192.168.1.6\n'`, "smbstatus"},
		Smbcontrol: []string{"sh", "-c", "echo \"$*\" >> " + filepath.Join(f.root, "smbcontrol.log"), "smbcontrol"}})
	return &nasFixture{installFixture: f, ops: ops, units: units, etc: etc, smb: smb, state: state, sc: sc, roots: roots, logs: logs}
}

// mounted records a disk the panel mounts, as its unit.
func (f *nasFixture) mounted(name string) {
	os.WriteFile(filepath.Join(f.units, nas.UnitName(name)),
		[]byte(nas.MountUnit(name, "/srv/"+name, "uuid-"+name, "btrfs")), 0o644)
}

// jellyfinOn sets Jellyfin up with its media folder at path.
func (f *nasFixture) jellyfinOn(t *testing.T, path string) {
	t.Helper()
	a, _ := apps.Get("jellyfin")
	folders := a.DefaultFolders()
	for k := range folders {
		folders[k] = path
	}
	u, err := a.UnitFile(apps.UnitParams{Podman: "/usr/bin/podman", DataRoot: "/var/lib/panel-apps",
		Folders: folders, UID: 990, GID: 990})
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(f.units, a.Unit()), []byte(u), 0o644)
}

func (f *nasFixture) refused(t *testing.T, verb string, args map[string]any, want string) {
	t.Helper()
	v, _ := f.reg.Lookup(verb)
	raw := mustJSON(args)
	if v.Validate != nil {
		if err := v.Validate(raw); err != nil {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s %v: refused with %q, not %q", verb, args, err, want)
			}
			return
		}
	}
	got := f.call(t, verb, args)
	if got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), want) {
		t.Errorf("%s %v: %v, not refused with %q", verb, args, got, want)
	}
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func TestTheDisksAreShownWithWhatCanBeDoneWithThem(t *testing.T) {
	f := newNASFixture(t)
	got := f.call(t, "nas.state", map[string]any{})
	disks := map[string]map[string]any{}
	for _, d := range got["disks"].([]any) {
		m := d.(map[string]any)
		disks[m["name"].(string)] = m
	}
	if len(disks) != 5 || disks["mmcblk0"]["system"] != true || disks["sda"]["system"] != false {
		t.Fatalf("the disks: %v", got["disks"])
	}
	part := disks["sda"]["parts"].([]any)[0].(map[string]any)
	if part["can_mount"] != true || part["suggest"] != "myfilms" || part["fstype"] != "exfat" {
		t.Errorf("the exFAT partition: %v", part)
	}
	// The SD card's partitions are the machine's own: not offered.
	for _, p := range disks["mmcblk0"]["parts"].([]any) {
		if p.(map[string]any)["can_mount"] == true {
			t.Errorf("offered to mount the machine's own %v", p)
		}
	}
	if ms := got["mounts"].([]any); len(ms) != 0 || got["job"] != nil {
		t.Errorf("mounts or a job, with none: %v", got)
	}

	f.mounted("films")
	f.jellyfinOn(t, "/srv/films/media")
	got = f.call(t, "nas.state", map[string]any{})
	ms := got["mounts"].([]any)
	if len(ms) != 1 {
		t.Fatalf("the mounts: %v", ms)
	}
	m := ms[0].(map[string]any)
	if m["name"] != "films" || m["at"] != "/srv/films" || m["writable"] != true || m["mounted"] != false ||
		fmt.Sprint(m["apps"]) != "[Jellyfin]" {
		t.Errorf("the mount: %v", m)
	}
}

func TestADiskIsRefusedBeforeAnythingIsDone(t *testing.T) {
	f := newNASFixture(t)
	f.mounted("films")
	f.refused(t, "nas.format", map[string]any{"disk": "sdb", "typed": "yes", "name": "store"}, "does not match sdb")
	f.refused(t, "nas.format", map[string]any{"disk": "mmcblk0", "typed": "mmcblk0", "name": "store"}, "runs from")
	f.refused(t, "nas.format", map[string]any{"disk": "sdb", "typed": "sdb", "name": "films"}, "films")
	f.refused(t, "nas.format", map[string]any{"disk": "../sda", "typed": "sdb", "name": "store"}, "which disk")
	f.refused(t, "nas.format", map[string]any{"disk": "sdb", "typed": "sdb", "name": "My Films"}, "not a disk's name")
	f.refused(t, "nas.mount", map[string]any{"part": "sdc1", "name": "old"}, "runs from")
	f.refused(t, "nas.format", map[string]any{"disk": "sdd", "typed": "sdd", "name": "vault"}, "in use by dm-0")
	f.refused(t, "nas.mount", map[string]any{"part": "mmcblk0p2", "name": "root"}, "runs from")
	f.refused(t, "nas.eject", map[string]any{"name": "store"}, "does not mount a disk called store")
	f.jellyfinOn(t, "/srv/films/media")
	f.refused(t, "nas.eject", map[string]any{"name": "films"}, "Jellyfin keeps its data on films")
	if s := f.ops.said(); s != "" {
		t.Errorf("the installer was asked: %s", s)
	}
}

func TestTheDiskJobsRunInTheInstaller(t *testing.T) {
	f := newNASFixture(t)
	got := f.call(t, "nas.format", map[string]any{"disk": "sdb", "typed": "/dev/sdb", "name": "store"})
	if got["ok"] != true {
		t.Fatalf("format: %v", got)
	}
	j := f.wait(t)
	if j.State != "done" || j.Module != NASModule || j.Disk != "store" || j.Action != "format" || stepStates(j) != "done,done" {
		t.Errorf("the job: %+v", j)
	}
	// The page sees it as the disks' job, with what it is about.
	st := f.call(t, "nas.state", map[string]any{})
	if job, _ := st["job"].(map[string]any); job == nil || job["disk"] != "store" {
		t.Errorf("the job in the state: %v", st["job"])
	}

	if got := f.call(t, "nas.mount", map[string]any{"part": "sda1", "name": "myfilms"}); got["ok"] != true {
		t.Fatalf("mount: %v", got)
	}
	f.wait(t)
	f.mounted("films")
	if got := f.call(t, "nas.eject", map[string]any{"name": "films"}); got["ok"] != true {
		t.Fatalf("eject: %v", got)
	}
	f.wait(t)
	if s := f.ops.said(); s != "format sdb store\nmount sda1 myfilms\neject films" {
		t.Errorf("the installer was asked:\n%s", s)
	}

	// What the installer refuses, the job reports.
	f.ops.fail = errors.New("it did not mount: no btrfs here")
	f.call(t, "nas.mount", map[string]any{"part": "sda1", "name": "other"})
	if j := f.wait(t); j.State != "failed" || !strings.Contains(j.Problem, "no btrfs here") {
		t.Errorf("a failed mount: %+v", j)
	}
}
