package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/nas"
	"panel/internal/secret"
)

const brokerFS = "77aa88bb-0000-1111-2222-333344445555"

/* btrfsDisk1 makes sde the panel's disk1 -- btrfs, mounted -- with the
 * kernel's account of it holding the devices given; "" in devices for one
 * missing. once and twice are the data held on one disk and on two. */
func (f *nasFixture) btrfsDisk1(t *testing.T, devices []string, once, twice int64, mounted bool) string {
	t.Helper()
	w := func(p, s string) { os.MkdirAll(filepath.Dir(p), 0o755); os.WriteFile(p, []byte(s), 0o644) }
	r := f.roots
	for i, d := range []string{"sde", "sdf"} {
		dev := map[int]string{0: "8:64", 1: "8:80"}[i]
		part := map[int]string{0: "8:65", 1: "8:81"}[i]
		w(filepath.Join(r.Sys, "block", d, "size"), "490733568")
		w(filepath.Join(r.Sys, "block", d, "dev"), dev)
		w(filepath.Join(r.Sys, "block", d, d+"1", "size"), "490731520")
		w(filepath.Join(r.Sys, "block", d, d+"1", "dev"), part)
		w(filepath.Join(r.Run, "udev/data/b"+part), "E:ID_FS_TYPE=btrfs\nE:ID_FS_UUID="+brokerFS+"\nE:ID_FS_UUID_SUB=sub-"+d+"1\n")
		if i == 0 {
			continue
		}
		// sdf is in disk1 only when it is one of its devices.
		in := false
		for _, x := range devices {
			in = in || x == "sdf1"
		}
		if !in {
			w(filepath.Join(r.Run, "udev/data/b"+part), "E:ID_FS_TYPE=ext4\nE:ID_FS_UUID=other\n")
			os.RemoveAll(filepath.Join(r.Sys, "block", d))
		}
	}
	mi, _ := os.ReadFile(filepath.Join(r.Proc, "self/mountinfo"))
	if mounted {
		mi = append(mi, "99 20 8:65 / /srv/disk1 rw - btrfs /dev/sde1 rw\n"...)
	}
	os.WriteFile(filepath.Join(r.Proc, "self/mountinfo"), mi, 0o644)
	fs := filepath.Join(r.Sys, "fs/btrfs", brokerFS)
	os.RemoveAll(fs)
	if mounted {
		for i, d := range devices {
			missing := "0"
			if d == "" {
				missing = "1"
			} else {
				os.MkdirAll(filepath.Join(fs, "devices"), 0o755)
				os.Symlink("/dev/"+d, filepath.Join(fs, "devices", d))
			}
			w(filepath.Join(fs, "devinfo", string(rune('1'+i)), "missing"), missing)
		}
		if once > 0 {
			w(filepath.Join(fs, "allocation/data/single/used_bytes"), "1000")
		}
		if twice > 0 {
			w(filepath.Join(fs, "allocation/data/raid1/used_bytes"), "3000")
		}
		w(filepath.Join(fs, "exclusive_operation"), "none")
	}
	unit := nas.MountUnit("disk1", "/srv/disk1", brokerFS, "btrfs")
	if len(devices) > 1 {
		unit = nas.WithOptions(unit, nas.MirrorOptions())
	}
	os.WriteFile(filepath.Join(f.units, nas.UnitName("disk1")), []byte(unit), 0o644)
	return fs
}

func (f *nasFixture) timer(name string) {
	os.MkdirAll(filepath.Join(f.units, "timers.target.wants"), 0o755)
	os.Symlink("../panel-scrub@.timer", filepath.Join(f.units, "timers.target.wants", nas.ScrubTimerUnit(name)))
}

func nasModuleOf(f *nasFixture) *nasModule {
	return &nasModule{cfg: NASConfig{Roots: f.roots, UnitDir: f.units, MountRoot: "/srv", StateDir: f.state,
		NoteDir: filepath.Join(f.state, "mirrors"), UdevRulesDir: filepath.Join(f.root, "rules"), HalfWait: time.Nanosecond}}
}

/* The broker asks the installer to tend only when there is something to:
 * read from /sys and the units, never by running anything. */
func TestTheBrokerSeesWhatNeedsTending(t *testing.T) {
	f := newNASFixture(t)
	f.btrfsDisk1(t, []string{"sde1"}, 1, 0, true)
	m := nasModuleOf(f)
	if why := m.needTend(); !strings.Contains(why, "no monthly check") {
		t.Fatalf("a btrfs disk without its check: %q", why)
	}
	f.timer("disk1")
	if why := m.needTend(); why != "" {
		t.Fatalf("nothing to do: %q", why)
	}
	// Both disks, some data still once: the copy wants finishing.
	f.btrfsDisk1(t, []string{"sde1", "sdf1"}, 1, 3, true)
	if why := m.needTend(); !strings.Contains(why, "holds some data once") {
		t.Errorf("single copies: %q", why)
	}
	// A disk missing: noted, and the rule for the next start written; then nothing more.
	f.btrfsDisk1(t, []string{"sde1", ""}, 1, 3, true)
	if why := m.needTend(); !strings.Contains(why, "used with a disk missing") {
		t.Errorf("a disk missing, mounted: %q", why)
	}
	os.MkdirAll(filepath.Join(f.state, "mirrors"), 0o755)
	os.WriteFile(filepath.Join(f.state, "mirrors", "disk1.json"), []byte(`{"recheck":true,"alone_from":"x"}`), 0o644)
	os.MkdirAll(filepath.Join(f.root, "rules"), 0o755)
	os.WriteFile(filepath.Join(f.root, "rules", nas.DegradedRuleName(brokerFS)), nil, 0o644)
	if why := m.needTend(); why != "" {
		t.Errorf("a disk missing, noted: %q", why)
	}
	// Both back: the rule taken away, the single copies copied.
	f.btrfsDisk1(t, []string{"sde1", "sdf1"}, 1, 3, true)
	if why := m.needTend(); !strings.Contains(why, "both its disks again") {
		t.Errorf("both back: %q", why)
	}
	os.Remove(filepath.Join(f.root, "rules", nas.DegradedRuleName(brokerFS)))
	os.WriteFile(filepath.Join(f.state, "mirrors", "disk1.json"), []byte(`{"recheck":true}`), 0o644)
	if why := m.needTend(); !strings.Contains(why, "holds some data once") {
		t.Errorf("single copies after: %q", why)
	}
	// Given up on: not asked again; said on the page instead.
	os.WriteFile(filepath.Join(f.state, "mirrors", "disk1.json"), []byte(`{"stopped":"no","work":"convert","tries":3}`), 0o644)
	if why := m.needTend(); why != "" {
		t.Errorf("asked again after giving up: %q", why)
	}
	os.Remove(filepath.Join(f.state, "mirrors", "disk1.json"))
	// Not mounted, a mirror, one disk here: mount it from that one.
	f2 := newNASFixture(t)
	f2.btrfsDisk1(t, []string{"sde1", ""}, 0, 3, false)
	f2.timer("disk1")
	m2 := nasModuleOf(f2)
	if why := m2.needTend(); !strings.Contains(why, "not mounted, and sde1 is here") {
		t.Errorf("a half mirror not mounted: %q", why)
	}
	// Not before three minutes, by default: a slow disk at a start is waited for.
	m2.cfg.HalfWait = 0
	m2.unmountedSince("disk1", false)
	if why := m2.needTend(); why != "" {
		t.Errorf("mounted from one disk at once: %q", why)
	}
	/* Second review. Last used from its other disk alone: not mounted from
	 * this one -- held, once, and said; then not asked again. */
	m2.cfg.HalfWait = time.Nanosecond
	os.MkdirAll(filepath.Join(f2.state, "mirrors"), 0o755)
	note2 := func(s string) { os.WriteFile(filepath.Join(f2.state, "mirrors", "disk1.json"), []byte(s), 0o644) }
	note2(`{"alone_from":"sub-sdf1"}`)
	if why := m2.needTend(); !strings.Contains(why, "must not be mounted from") {
		t.Errorf("only the other half here: %q", why)
	}
	note2(`{"alone_from":"sub-sdf1","held":"plug that disk in again"}`)
	if why := m2.needTend(); why != "" {
		t.Errorf("held, and asked again: %q", why)
	}
	if b, _ := jsonOf(f2.call(t, "nas.state", map[string]any{})["mounts"]); !strings.Contains(b, `"held_other":true`) ||
		!strings.Contains(b, `"held":"plug that disk in again"`) {
		t.Errorf("the page is not told it may use this disk anyway: %s", b)
	}
	note2(`{"alone_from":"sub-sde1"}`)
	if why := m2.needTend(); !strings.Contains(why, "sde1 is here") {
		t.Errorf("the half used last: %q", why)
	}
	os.Remove(filepath.Join(f2.state, "mirrors", "disk1.json"))
	// A check left of a disk the panel no longer mounts.
	f2.timer("old")
	os.Remove(filepath.Join(f2.units, nas.UnitName("disk1")))
	os.Remove(filepath.Join(f2.units, "timers.target.wants", nas.ScrubTimerUnit("disk1")))
	if why := nasModuleOf(f2).needTend(); !strings.Contains(why, "left of old") {
		t.Errorf("a check without its disk: %q", why)
	}
}

/* Second review: the missing disk plugged in again is noted (the kernel
 * takes it back only at the next start); the check after a disk was missing
 * is done only by a finished result newer than its start. */
func TestTheBrokerSeesADiskBackAndACheckDone(t *testing.T) {
	f := newNASFixture(t)
	f.btrfsDisk1(t, []string{"sde1", ""}, 0, 3, true)
	f.timer("disk1")
	m := nasModuleOf(f)
	os.MkdirAll(filepath.Join(f.state, "mirrors"), 0o755)
	note := func(s string) { os.WriteFile(filepath.Join(f.state, "mirrors", "disk1.json"), []byte(s), 0o644) }
	note(`{"recheck":true,"alone_from":"sub-sde1"}`)
	if why := m.needTend(); why != "" {
		t.Fatalf("a disk missing, noted: %q", why)
	}
	// sdf1 plugged in again, the mirror's, while it is in use.
	w := func(p, s string) { os.MkdirAll(filepath.Dir(p), 0o755); os.WriteFile(p, []byte(s), 0o644) }
	w(filepath.Join(f.roots.Sys, "block/sdf/size"), "490733568")
	w(filepath.Join(f.roots.Sys, "block/sdf/dev"), "8:80")
	w(filepath.Join(f.roots.Sys, "block/sdf/sdf1/size"), "490731520")
	w(filepath.Join(f.roots.Sys, "block/sdf/sdf1/dev"), "8:81")
	w(filepath.Join(f.roots.Run, "udev/data/b8:81"), "E:ID_FS_TYPE=btrfs\nE:ID_FS_UUID="+brokerFS+"\nE:ID_FS_UUID_SUB=sub-sdf1\n")
	if why := m.needTend(); !strings.Contains(why, "plugged in") {
		t.Errorf("the disk back: %q", why)
	}
	note(`{"recheck":true,"alone_from":"sub-sde1","back":"sdf1"}`)
	if why := m.needTend(); why != "" {
		t.Errorf("the disk back, noted: %q", why)
	}
	st := f.call(t, "nas.state", map[string]any{})
	if b, _ := jsonOf(st["mounts"]); !strings.Contains(b, `"back":"sdf1"`) {
		t.Errorf("the page is not told it is back: %s", b)
	}
	// Both in again, after a start; the check started.
	f.btrfsDisk1(t, []string{"sde1", "sdf1"}, 0, 3, true)
	at := time.Now().Add(-time.Hour)
	note(fmt.Sprintf(`{"recheck":true,"recheck_at":%q,"work":"recheck","tries":1}`, at.UTC().Format(time.RFC3339)))
	scrub := filepath.Join(f.state, "scrub", "disk1.txt")
	os.MkdirAll(filepath.Dir(scrub), 0o755)
	os.WriteFile(scrub, nil, 0o644) // running
	if why := m.needTend(); why != "" {
		t.Errorf("a check running: %q", why)
	}
	os.WriteFile(scrub, []byte("Status: aborted\n  read_errors: 0\n  csum_errors: 0\n"), 0o644)
	if why := m.needTend(); !strings.Contains(why, "wants every file checked") {
		t.Errorf("a check cut short: %q", why)
	}
	os.WriteFile(scrub, []byte("Status: finished\n  read_errors: 0\n  csum_errors: 0\n"), 0o644)
	if why := m.needTend(); !strings.Contains(why, "is done") {
		t.Errorf("a check finished: %q", why)
	}
	// One finished before it started does not count.
	os.Chtimes(scrub, at.Add(-time.Hour), at.Add(-time.Hour))
	if why := m.needTend(); strings.Contains(why, "is done") {
		t.Errorf("an older check taken for it: %q", why)
	}
	// Stopped after three tries: not asked again, said, and tried again when asked.
	note(fmt.Sprintf(`{"recheck":true,"recheck_at":%q,"work":"recheck","tries":3,"stopped":"did not finish"}`, at.UTC().Format(time.RFC3339)))
	os.WriteFile(scrub, []byte("Status: aborted\n  read_errors: 0\n"), 0o644)
	if why := m.needTend(); why != "" {
		t.Errorf("asked again after giving up: %q", why)
	}
	got := f.call(t, "nas.tryagain", map[string]any{"name": "disk1"})
	if got["ok"] != true {
		t.Fatalf("try again: %v", got)
	}
	if j := f.wait(t); j.State != "done" || !strings.Contains(f.ops.said(), "tryagain disk1") {
		t.Errorf("the job: %+v; asked %s", j, f.ops.said())
	}
	// Use the disk here anyway: only when held, and typed.
	if got := f.call(t, "nas.unhold", map[string]any{"name": "disk1", "typed": "disk1"}); got["ok"] != false ||
		!strings.Contains(fmt.Sprint(got["problem"]), "not held") {
		t.Errorf("unheld when not held: %v", got)
	}
}

/* Asking for a mirror: refused here first, with the reason, when it would
 * not work; then a job, whose steps say what happens. */
func TestAMirrorIsAskedForThroughTheBroker(t *testing.T) {
	f := newNASFixture(t)
	f.btrfsDisk1(t, []string{"sde1"}, 1, 0, true)
	got := f.call(t, "nas.mirror", map[string]any{"name": "disk1", "target": "sdb", "typed": "sda"})
	if got["ok"] != false || !strings.Contains(got["problem"].(string), "does not match") {
		t.Fatalf("typed wrong: %v", got)
	}
	got = f.call(t, "nas.mirror", map[string]any{"name": "disk1", "target": "sdd", "typed": "sdd"})
	if got["ok"] != false || !strings.Contains(got["problem"].(string), "in use by dm-0") {
		t.Fatalf("an encrypted disk in use: %v", got)
	}
	got = f.call(t, "nas.mirror", map[string]any{"name": "disk1", "target": "sdb", "typed": "sdb"})
	if got["ok"] != true {
		t.Fatalf("mirroring onto the blank disk: %v", got)
	}
	j := f.wait(t)
	if j.State != "done" || !strings.Contains(f.ops.said(), "mirror disk1 sdb") || len(j.Steps) != 2 {
		t.Errorf("the job: %+v; asked %s", j, f.ops.said())
	}
	// The state: one disk, not a mirror; sdb offered as a second; sdd (in use) and sdg (tiny) not.
	os.MkdirAll(filepath.Join(f.roots.Sys, "block/sdg"), 0o755)
	os.WriteFile(filepath.Join(f.roots.Sys, "block/sdg/size"), []byte("2048"), 0o644)
	os.WriteFile(filepath.Join(f.roots.Sys, "block/sdg/dev"), []byte("8:96"), 0o644)
	st := f.call(t, "nas.state", map[string]any{})
	b, _ := jsonOf(st["mounts"])
	if !strings.Contains(b, `"mirror":false`) || !strings.Contains(b, `"disk":"sdb"`) || strings.Contains(b, `"disk":"sdd"`) || strings.Contains(b, `"disk":"sdg"`) ||
		strings.Contains(b, `"disk":"mmcblk0"`) {
		t.Errorf("the mounts: %s", b)
	}
}

/* A disk missing from a mirror is in the state as one missing, and the
 * disk left as its device. */
func TestAMirrorWithADiskMissingIsSaid(t *testing.T) {
	f := newNASFixture(t)
	f.btrfsDisk1(t, []string{"sde1", ""}, 0, 3, true)
	st := f.call(t, "nas.state", map[string]any{})
	b, _ := jsonOf(st["mounts"])
	if !strings.Contains(b, `"mirror":true`) || !strings.Contains(b, `"missing":1`) || !strings.Contains(b, `"part":"sde1"`) {
		t.Errorf("the mounts: %s", b)
	}
	// A disk being taken out is named by its partition now, not by the note's device UUID.
	os.MkdirAll(filepath.Join(f.state, "mirrors"), 0o755)
	os.WriteFile(filepath.Join(f.state, "mirrors", "disk1.json"), []byte(`{"unmirror":"sub:sub-sde1"}`), 0o644)
	st = f.call(t, "nas.state", map[string]any{})
	if b, _ = jsonOf(st["mounts"]); !strings.Contains(b, `"unmirror":"sde1"`) {
		t.Errorf("the disk being taken out: %s", b)
	}
	os.Remove(filepath.Join(f.state, "mirrors", "disk1.json"))
	// Ejecting it while busy is refused here.
	os.WriteFile(filepath.Join(f.roots.Sys, "fs/btrfs", brokerFS, "exclusive_operation"), []byte("device remove\n"), 0o644)
	got := f.call(t, "nas.eject", map[string]any{"name": "disk1"})
	if got["ok"] != false || !strings.Contains(got["problem"].(string), "busy") {
		t.Errorf("ejected while busy: %v", got)
	}
}

func jsonOf(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

/* An account for shares only comes with the others, marked; Samba knows it
 * as nas-<name> and the page says what it is (1.119.0). */
func TestAnAccountForSharesOnlyIsSambasToo(t *testing.T) {
	f := newSharesFixture(t)
	f.call(t, "nas.logins", map[string]any{"accounts": []map[string]any{
		{"username": "anna", "nt_hash": secret.NTHash("anna pw")},
		{"username": "tv", "nt_hash": secret.NTHash("tv pw"), "share_only": true}}})
	st := f.call(t, "nas.state", map[string]any{})
	if a := fmt.Sprint(st["accounts"]); !strings.Contains(a, "name:tv share_only:true share_password:true") ||
		!strings.Contains(a, "name:anna share_only:false") {
		t.Errorf("the accounts: %s", a)
	}
	got := f.call(t, "nas.share.set", map[string]any{"name": "Films", "path": "/srv/films/Films", "access": map[string]string{"tv": "read"}})
	if got["ok"] != true {
		t.Fatalf("sharing with tv: %v", got)
	}
	f.wait(t)
	if !strings.Contains(f.file(f.etc+"/passwd"), "nas-tv:") || !strings.Contains(f.file(filepath.Join(f.state, "smbpasswd")), "nas-tv:") {
		t.Errorf("Samba does not know tv:\n%s\n%s", f.file(f.etc+"/passwd"), f.file(filepath.Join(f.state, "smbpasswd")))
	}
}
