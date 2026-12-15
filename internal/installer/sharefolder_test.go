package installer

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"panel/internal/nas"
)

// A folder made ready to share (1.116.0).
func TestAFolderIsMadeReadyToShare(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: chown")
	}
	b := newDiskBench(t, "")
	b.l.cfg.Disks.ShareAccount = "nobody"
	ctx := context.Background()
	srv := filepath.Join(b.root, "srv")
	for name, fs := range map[string]string{"films": "btrfs", "stick": "exfat"} {
		os.WriteFile(filepath.Join(b.cfg.UnitDir, nas.UnitName(name)), []byte(nas.MountUnit(name, filepath.Join(srv, name), "u-"+name, fs)), 0o644)
		os.MkdirAll(filepath.Join(srv, name), 0o755)
	}
	mi := filepath.Join(b.cfg.Roots.Proc, "self/mountinfo")
	was, _ := os.ReadFile(mi)
	os.WriteFile(mi, append(was, []byte("30 20 8:1 / "+srv+"/films rw - btrfs /dev/sda1 rw\n31 20 8:17 / "+srv+"/stick rw - exfat /dev/sdb1 rw\n")...), 0o644)
	folder := func(p string, write bool) (string, error) {
		return b.l.Disk(ctx, DiskRequest{Op: "folder", Path: p, Write: write}, nil)
	}

	// The unit 1.116.0 wrote for wsdd, which Debian 13 does not have: taken away (1.116.2).
	os.WriteFile(filepath.Join(b.cfg.UnitDir, nas.OldWsddUnit), []byte("[Service]\nExecStart=/usr/bin/wsdd\n"), 0o644)
	// Made: the share account's, open to its group.
	owner, err := folder(filepath.Join(srv, "films", "Films"), true)
	if err != nil || owner != "nobody" {
		t.Fatalf("made: %q %v", owner, err)
	}
	fi, _ := os.Stat(filepath.Join(srv, "films", "Films"))
	if st := fi.Sys().(*syscall.Stat_t); st.Uid != 65534 || fi.Mode()&os.ModeSetgid == 0 {
		t.Errorf("the folder: uid %d mode %v", st.Uid, fi.Mode())
	}
	// And the announcer for Windows has its unit, which systemd was told of.
	if got, _ := os.ReadFile(filepath.Join(b.cfg.UnitDir, nas.WsddDropIn)); string(got) != nas.WsddDropInFile {
		t.Errorf("wsdd2's drop-in: %q", got)
	}
	if _, err := os.Stat(filepath.Join(b.cfg.UnitDir, nas.OldWsddUnit)); err == nil {
		t.Error("1.116.0's wsdd unit is still there")
	}
	if calls, _ := os.ReadFile(b.calls); !strings.Contains(string(calls), "systemctl daemon-reload") {
		t.Errorf("systemctl: %s", calls)
	}
	// Root's and to be written: made the share account's, all of it.
	old := filepath.Join(srv, "films", "Old")
	os.MkdirAll(filepath.Join(old, "deep"), 0o755)
	os.WriteFile(filepath.Join(old, "deep", "a.txt"), []byte("x"), 0o644)
	if owner, err := folder(old, false); err != nil || owner != "" {
		t.Errorf("root's, read only: %q %v", owner, err)
	}
	if fi, _ := os.Stat(filepath.Join(old, "deep", "a.txt")); fi.Sys().(*syscall.Stat_t).Uid != 0 {
		t.Error("changed for a share only read")
	}
	if owner, err := folder(old, true); err != nil || owner != "nobody" {
		t.Errorf("root's, to write: %q %v", owner, err)
	}
	if fi, _ := os.Stat(filepath.Join(old, "deep", "a.txt")); fi.Sys().(*syscall.Stat_t).Uid != 65534 {
		t.Error("not made the share account's")
	}
	// Somebody else's: theirs, as it is.
	theirs := filepath.Join(srv, "films", "Sync")
	os.MkdirAll(theirs, 0o755)
	os.Chown(theirs, 1, 1) // daemon
	if owner, err := folder(theirs, true); err != nil || owner != "daemon" {
		t.Errorf("another's: %q %v", owner, err)
	}
	// exFAT: as it is, read.
	os.MkdirAll(filepath.Join(srv, "stick", "Photos"), 0o755)
	if owner, err := folder(filepath.Join(srv, "stick", "Photos"), true); err != nil || owner != "" {
		t.Errorf("exFAT: %q %v", owner, err)
	}
	for p, want := range map[string]string{
		filepath.Join(srv, "films", "panel-apps", "x"): "apps keep their own data",
		filepath.Join(b.root, "elsewhere"):             "not on a disk the panel mounts",
		filepath.Join(srv, "stick", "New"):             "made on another computer",
	} {
		if _, err := folder(p, true); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", p, err)
		}
	}
	/* The whole disk (1.215.0): read, nothing changes; to write, its top
	 * folder alone becomes the shares' -- what is in it keeps its owner. */
	kept := filepath.Join(srv, "films", "Kept")
	os.MkdirAll(kept, 0o755)
	os.MkdirAll(filepath.Join(srv, "films", "panel-apps", "jellyfin"), 0o755)
	if owner, err := folder(filepath.Join(srv, "films"), false); err != nil || owner != "" {
		t.Errorf("the whole disk, read: %q %v", owner, err)
	}
	if owner, err := folder(filepath.Join(srv, "films"), true); err != nil || owner != "nobody" {
		t.Errorf("the whole disk, to write: %q %v", owner, err)
	}
	for p, uid := range map[string]uint32{"": 65534, "Kept": 0, "Sync": 1, "panel-apps/jellyfin": 0} {
		if fi, err := os.Stat(filepath.Join(srv, "films", p)); err != nil || fi.Sys().(*syscall.Stat_t).Uid != uid {
			t.Errorf("the whole disk shared, %q: %v want uid %d", p, err, uid)
		}
	}
	os.Symlink("/etc", filepath.Join(srv, "films", "link"))
	if _, err := folder(filepath.Join(srv, "films", "link"), true); err == nil {
		t.Error("a link to /etc was shared")
	}
	// A disk is not ejected under a share.
	// Its directory made after it is the test's (1.145.7): before, it was /var/db/panel/nas.
	b.l.cfg.Disks.SharesFile = filepath.Join(b.root, "shares.json")
	os.MkdirAll(filepath.Dir(b.l.cfg.Disks.SharesFile), 0o755)
	os.WriteFile(b.l.cfg.Disks.SharesFile, []byte(`{"shares":[{"name":"Films","path":"`+filepath.Join(srv, "films", "Films")+`"}]}`), 0o644)
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "eject", Name: "films"}, nil); err == nil || !strings.Contains(err.Error(), "share Films") {
		t.Errorf("ejected under a share: %v", err)
	}
}
