package installer

import (
	"context"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/apps"
	"panel/internal/nas"
)

/* The NAS module's disk jobs (1.115.0). Formatting runs the real tools on
 * a real block device -- a loop device standing in for a USB disk, named
 * sdx in a /sys and /dev of the test's own -- where this machine allows
 * it. systemctl is a stand-in that records what it was asked and "mounts"
 * by writing the mount table, since a test may not mount for real. */

type diskBench struct {
	l     *Local
	cfg   DiskConfig
	root  string
	calls string
}

func newDiskBench(t *testing.T, dev string) *diskBench {
	t.Helper()
	root := t.TempDir()
	b := &diskBench{root: root, calls: filepath.Join(root, "calls")}
	sys := filepath.Join(root, "sys")
	proc := filepath.Join(root, "proc")
	run := filepath.Join(root, "run")
	devDir := filepath.Join(root, "dev")
	for _, d := range []string{filepath.Join(sys, "block/sdx"), filepath.Join(proc, "self"), filepath.Join(run, "udev/data"),
		devDir, filepath.Join(root, "units"), filepath.Join(root, "srv"), filepath.Join(root, "bin")} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(filepath.Join(sys, "block/sdx/size"), []byte("4194304"), 0o644) // 2 GiB, as /sys says it
	os.WriteFile(filepath.Join(sys, "block/sdx/dev"), []byte("8:240"), 0o644)
	os.WriteFile(filepath.Join(sys, "block/sdx/ro"), []byte("0"), 0o644)
	os.WriteFile(filepath.Join(proc, "self/mountinfo"), []byte("20 1 179:2 / / rw - ext4 /dev/mmcblk0p2 rw\n"), 0o644)
	if dev != "" {
		os.Symlink(dev, filepath.Join(devDir, "sdx"))
		os.Symlink(dev+"p1", filepath.Join(devDir, "sdx1"))
	}
	// systemctl: recorded; "enable --now srv-NAME.mount" mounts it in the table.
	sc := filepath.Join(root, "bin/systemctl")
	os.WriteFile(sc, []byte(`#!/bin/sh
echo "systemctl $*" >> `+b.calls+`
case "$*" in
"enable --now srv-"*) n=${3#srv-}; n=${n%.mount}; echo "99 1 8:241 / `+filepath.Join(root, "srv")+`/$n rw - btrfs /dev/sdx1 rw" >> `+filepath.Join(proc, "self/mountinfo")+`;;
"disable --now srv-"*) n=${3#srv-}; n=${n%.mount}; grep -v " `+filepath.Join(root, "srv")+`/$n " `+filepath.Join(proc, "self/mountinfo")+` > `+root+`/mi; cp `+root+`/mi `+filepath.Join(proc, "self/mountinfo")+`;;
esac
`), 0o755)
	b.cfg = DiskConfig{Roots: nas.Roots{Sys: sys, Proc: proc, Run: run}, Dev: devDir,
		UnitDir: filepath.Join(root, "units"), MountRoot: filepath.Join(root, "srv"), Systemctl: sc, Udevadm: "true"}
	b.l = NewLocal(Config{Disks: b.cfg, Apps: AppConfig{UnitDir: filepath.Join(root, "units"),
		Lookup: func(id string) (apps.App, bool) { return apps.App{ID: id, Name: "Jellyfin"}, true }},
		Logger: log.New(io.Discard, "", 0)})
	b.cfg = b.l.cfg.Disks
	return b
}

func TestADiskIsFormattedAndMounted(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("formatting a loop device needs root")
	}
	for _, tool := range []string{"losetup", "sgdisk", "mkfs.btrfs", "wipefs", "partprobe", "blkid"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " is not here")
		}
	}
	img := filepath.Join(t.TempDir(), "disk.img")
	os.WriteFile(img, nil, 0o644)
	os.Truncate(img, 400<<20)
	out, err := exec.Command("losetup", "-fP", "--show", img).Output()
	if err != nil {
		t.Skip("no loop device: " + err.Error())
	}
	loop := strings.TrimSpace(string(out))
	t.Cleanup(func() { exec.Command("losetup", "-d", loop).Run() })
	// Something on it already, which formatting must clear.
	exec.Command("mkfs.ext4", "-q", "-F", loop).Run()

	b := newDiskBench(t, loop)
	ctx := context.Background()
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "format", Disk: "sdx", Typed: "yes", Name: "films"}, nil); err == nil {
		t.Fatal("formatted with \"yes\" typed")
	}
	var steps []string
	msg, err := b.l.Disk(ctx, DiskRequest{Op: "format", Disk: "sdx", Typed: "sdx", Name: "films"},
		func(s string) { steps = append(steps, s) })
	if err != nil {
		t.Fatalf("formatting: %v (%s)", err, msg)
	}
	// A real btrfs on the first partition, labelled with the name.
	fs, _ := exec.Command("blkid", "-s", "TYPE", "-o", "value", loop+"p1").Output()
	label, _ := exec.Command("blkid", "-s", "LABEL", "-o", "value", loop+"p1").Output()
	if strings.TrimSpace(string(fs)) != "btrfs" || strings.TrimSpace(string(label)) != "films" {
		t.Errorf("the partition is %q labelled %q", fs, label)
	}
	// The unit that mounts it, by its UUID, at /srv/films; enabled.
	ms := nas.PanelMounts(b.cfg.UnitDir)
	uuid, _ := exec.Command("blkid", "-s", "UUID", "-o", "value", loop+"p1").Output()
	if len(ms) != 1 || ms[0].Name != "films" || ms[0].UUID != strings.TrimSpace(string(uuid)) || ms[0].FSType != "btrfs" {
		t.Errorf("the mount: %+v", ms)
	}
	calls, _ := os.ReadFile(b.calls)
	if !strings.Contains(string(calls), "systemctl enable --now srv-films.mount") {
		t.Errorf("systemctl was asked: %s", calls)
	}
	if len(steps) < 3 {
		t.Errorf("steps said: %v", steps)
	}
}

/* Mounting refuses a name taken, and leaves nothing when it does not
 * mount; ejecting refuses while an app keeps its data there, and takes the
 * unit away when nothing does. */
func TestMountingAndEjecting(t *testing.T) {
	b := newDiskBench(t, "")
	ctx := context.Background()
	// An exFAT partition, as udev read it.
	os.MkdirAll(filepath.Join(b.cfg.Roots.Sys, "block/sdx/sdx1"), 0o755)
	os.WriteFile(filepath.Join(b.cfg.Roots.Sys, "block/sdx/sdx1/dev"), []byte("8:241"), 0o644)
	os.WriteFile(filepath.Join(b.cfg.Roots.Sys, "block/sdx/sdx1/size"), []byte("4194000"), 0o644)
	os.WriteFile(filepath.Join(b.cfg.Roots.Run, "udev/data/b8:241"), []byte("E:ID_FS_TYPE=exfat\nE:ID_FS_UUID=1234-5678\n"), 0o644)
	// Not over a unit of that name somebody else wrote, nor over a mount already there (review, 1.115.0).
	theirs := filepath.Join(b.cfg.UnitDir, "srv-films.mount")
	os.WriteFile(theirs, []byte("[Mount]\nWhat=/dev/sdz1\n"), 0o644)
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "mount", Part: "sdx1", Name: "films"}, nil); err == nil ||
		!strings.Contains(err.Error(), "did not write it") {
		t.Errorf("over somebody else's unit: %v", err)
	}
	if got, _ := os.ReadFile(theirs); string(got) != "[Mount]\nWhat=/dev/sdz1\n" {
		t.Errorf("their unit: %q", got)
	}
	os.Remove(theirs)
	mi := filepath.Join(b.cfg.Roots.Proc, "self/mountinfo")
	was, _ := os.ReadFile(mi)
	os.WriteFile(mi, append(append([]byte{}, was...), []byte("50 20 0:44 / "+filepath.Join(b.root, "srv", "films")+" rw - tmpfs tmpfs rw\n")...), 0o644)
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "mount", Part: "sdx1", Name: "films"}, nil); err == nil ||
		!strings.Contains(err.Error(), "already mounted") {
		t.Errorf("over a mount: %v", err)
	}
	os.WriteFile(mi, was, 0o644)
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "mount", Part: "sdx1", Name: "films"}, nil); err != nil {
		t.Fatalf("mounting: %v", err)
	}
	u, _ := os.ReadFile(filepath.Join(b.cfg.UnitDir, "srv-films.mount"))
	if !strings.Contains(string(u), "Type=exfat") || !strings.Contains(string(u), "fmask=0022") {
		t.Errorf("the unit: %s", u)
	}
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "mount", Part: "sdx1", Name: "films"}, nil); err == nil {
		t.Error("mounted twice")
	}
	// An app keeps its library there: not ejected.
	os.WriteFile(filepath.Join(b.cfg.UnitDir, "panel-jellyfin.service"),
		[]byte(apps.Marker+"\n# panel-app: jellyfin 12.1 img@sha256:x\n# panel-folder: media "+filepath.Join(b.root, "srv")+"/films/library\n"), 0o644)
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "eject", Name: "films"}, nil); err == nil || !strings.Contains(err.Error(), "Jellyfin") {
		t.Errorf("ejected under an app: %v", err)
	}
	os.Remove(filepath.Join(b.cfg.UnitDir, "panel-jellyfin.service"))
	if _, err := b.l.Disk(ctx, DiskRequest{Op: "eject", Name: "films"}, nil); err != nil {
		t.Fatalf("ejecting: %v", err)
	}
	if len(nas.PanelMounts(b.cfg.UnitDir)) != 0 {
		t.Error("the unit stayed after ejecting")
	}
}

// A mount that does not happen leaves no unit to boot into.
func TestAMountThatFailsLeavesNothing(t *testing.T) {
	b := newDiskBench(t, "")
	os.MkdirAll(filepath.Join(b.cfg.Roots.Sys, "block/sdx/sdx1"), 0o755)
	os.WriteFile(filepath.Join(b.cfg.Roots.Sys, "block/sdx/sdx1/dev"), []byte("8:241"), 0o644)
	os.WriteFile(filepath.Join(b.cfg.Roots.Run, "udev/data/b8:241"), []byte("E:ID_FS_TYPE=ext4\nE:ID_FS_UUID=abcd\n"), 0o644)
	b.l.cfg.Disks.Systemctl = "true" // says yes, mounts nothing
	if _, err := b.l.Disk(context.Background(), DiskRequest{Op: "mount", Part: "sdx1", Name: "films"}, nil); err == nil {
		t.Fatal("a mount that did not happen was reported done")
	}
	if len(nas.PanelMounts(b.cfg.UnitDir)) != 0 {
		t.Error("a unit was left that did not mount")
	}
}
