package install

import (
	"os"
	"path/filepath"
	"testing"
)

// machine is a /proc, /sys and /run for a test: the disks named, the live medium on medium (a partition), or none.
func machine(t *testing.T, medium string, disks ...string) Roots {
	t.Helper()
	root := t.TempDir()
	r := Roots{Proc: filepath.Join(root, "proc"), Sys: filepath.Join(root, "sys"), Run: filepath.Join(root, "run")}
	for _, d := range []string{r.Proc, r.Run, filepath.Join(r.Sys, "class", "block")} {
		os.MkdirAll(d, 0o755)
	}
	for _, d := range disks {
		base := filepath.Join(r.Sys, "block", d)
		os.MkdirAll(filepath.Join(base, "device"), 0o755)
		os.WriteFile(filepath.Join(base, "size"), []byte("62500000\n"), 0o644) // 32 GB
		os.WriteFile(filepath.Join(base, "device", "model"), []byte("Model "+d+"\n"), 0o644)
		os.Symlink(base, filepath.Join(r.Sys, "class", "block", d))
		part := filepath.Join(base, d+"1")
		os.MkdirAll(part, 0o755)
		os.WriteFile(filepath.Join(part, "partition"), []byte("1\n"), 0o644)
		os.Symlink(part, filepath.Join(r.Sys, "class", "block", d+"1"))
	}
	mounts := "proc /proc proc rw 0 0\n"
	if medium != "" {
		mounts += "/dev/" + medium + " /run/live/medium iso9660 ro 0 0\n"
		os.MkdirAll(filepath.Join(r.Run, "live"), 0o755)
	}
	os.WriteFile(filepath.Join(r.Proc, "mounts"), []byte(mounts), 0o644)
	return r
}

/* The live medium's disk, from the partition it is mounted from (1.139.0):
 * the stick is sdb when sdb1 is mounted -- not sdb1, which matched no
 * disk on the operator's GK41, so nothing was marked. Marked among the
 * disks; an installed system is not live and has no medium. */
func TestTheLiveMediumIsItsDisk(t *testing.T) {
	r := machine(t, "sdb1", "nvme0n1", "sdb")
	if got := r.BootedFrom(); got != "sdb" {
		t.Errorf("booted from %q, want sdb", got)
	}
	s, err := r.Look()
	if err != nil {
		t.Fatal(err)
	}
	if !s.Live || s.Protected != "sdb" || !s.Marked || len(s.Disks) != 2 || s.Disks[1].Model != "Model sdb" {
		t.Errorf("the situation: %+v", s)
	}
	// The whole disk as the medium (an ISO written to a stick can be mounted so).
	if got := machine(t, "sdb", "nvme0n1", "sdb").BootedFrom(); got != "sdb" {
		t.Errorf("a whole-disk medium: %q", got)
	}
	// Installed: no medium, not live.
	inst := machine(t, "", "nvme0n1")
	if inst.BootedFrom() != "" || inst.Live() {
		t.Errorf("an installed system read as live")
	}
	// Live without a medium found: still live, and nothing marked -- said by Marked.
	odd := machine(t, "", "nvme0n1")
	os.MkdirAll(filepath.Join(odd.Run, "live"), 0o755)
	if s, _ := odd.Look(); !s.Live || s.Marked || s.Protected != "" {
		t.Errorf("live, medium not found: %+v", s)
	}
}

/* A live image run from a CD drive (1.187.1): the medium is sr0, which is
 * not a disk to install onto, so nothing listed can be it and nothing needs
 * excluding -- the install page must not refuse for it. A medium that is a
 * disk but is not listed still refuses. */
func TestALiveImageOnACDIsAccountedFor(t *testing.T) {
	s, err := machine(t, "sr0", "vda").Look()
	if err != nil {
		t.Fatal(err)
	}
	if !s.Live || s.Protected != "sr0" || !s.Marked {
		t.Errorf("live from a CD drive: %+v", s)
	}
	if s, _ := machine(t, "sdc1", "vda").Look(); s.Marked {
		t.Errorf("a medium that is an unlisted disk was accounted for: %+v", s)
	}
}
