package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/install"
	"panel/internal/installer"
)

// machineOps is the installer's install onto a disk, as a test says it goes.
type machineOps struct {
	installer.Ops
	mu    sync.Mutex
	asked []string
	err   error
	hold  chan struct{}
}

func (o *machineOps) Machine(ctx context.Context, r installer.MachineRequest, progress func(string)) (string, error) {
	o.mu.Lock()
	o.asked = append(o.asked, r.Op+" "+r.Disk+" "+r.Confirm)
	hold, err := o.hold, o.err
	o.mu.Unlock()
	progress("copying the system -- this is the slow part, several minutes")
	if hold != nil {
		<-hold
	}
	if err != nil {
		return "The install did not finish.", err
	}
	return "Installed onto /dev/" + r.Disk + ".", nil
}

func (o *machineOps) said() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.Join(o.asked, "; ")
}

/* machineTree is a /proc, /sys and /run: disks by name with their model
 * and size in GB, and the live medium on a partition of one, or none. */
func machineTree(t *testing.T, live bool, medium string, disks map[string][2]string) install.Roots {
	t.Helper()
	root := t.TempDir()
	r := install.Roots{Proc: filepath.Join(root, "proc"), Sys: filepath.Join(root, "sys"), Run: filepath.Join(root, "run")}
	os.MkdirAll(r.Proc, 0o755)
	os.MkdirAll(filepath.Join(r.Sys, "class", "block"), 0o755)
	for name, mg := range disks {
		base := filepath.Join(r.Sys, "block", name)
		os.MkdirAll(filepath.Join(base, "device"), 0o755)
		var gb int64
		fmt.Sscan(mg[1], &gb)
		os.WriteFile(filepath.Join(base, "size"), []byte(fmt.Sprint(gb<<30/512)), 0o644)
		os.WriteFile(filepath.Join(base, "device", "model"), []byte(mg[0]+"   \n"), 0o644)
		part := filepath.Join(base, name+"1")
		os.MkdirAll(part, 0o755)
		os.WriteFile(filepath.Join(part, "partition"), []byte("1"), 0o644)
		os.Symlink(part, filepath.Join(r.Sys, "class", "block", name+"1"))
	}
	mounts := "proc /proc proc rw 0 0\n"
	if medium != "" {
		mounts += "/dev/" + medium + " /run/live/medium iso9660 ro 0 0\n"
	}
	if live {
		os.MkdirAll(filepath.Join(r.Run, "live"), 0o755)
	}
	os.WriteFile(filepath.Join(r.Proc, "mounts"), []byte(mounts), 0o644)
	return r
}

func newMachineFixture(t *testing.T, roots install.Roots) (*installFixture, *machineOps) {
	quietAtEnd(t)
	f := newInstallFixture(t)
	ops := &machineOps{Ops: f.in.Ops()}
	cfg := f.cfg
	cfg.Ops = ops
	f.in = NewInstaller(cfg, f.gate)
	f.reg = NewRegistry()
	RegisterInstallVerbs(f.reg, f.in)
	RegisterMachineVerbs(f.reg, MachineConfig{Roots: roots, Installer: f.in})
	return f, ops
}

/* Installing this machine from the browser (1.139.0, decisions 198-200):
 * the disks, the stick it runs from marked and refused, a small one
 * refused; confirmed by typing the disk's model (any case, any spacing)
 * or its name when it has none; run as a job of its own through the
 * installer, its lines the job's progress; only while live, only with
 * the stick found among the disks; one job at a time. */
func TestThisMachineIsInstalledFromThePage(t *testing.T) {
	disks := map[string][2]string{"nvme0n1": {"Samsung SSD 980", "500"}, "sdb": {"SanDisk Cruzer", "32"}, "sdc": {"Tiny", "2"},
		"mmcblk0": {"", "64"}, "sda": {"WDC  WD10EZEX", "1000"}}
	f, ops := newMachineFixture(t, machineTree(t, true, "sdb1", disks))

	st := f.call(t, "core.machine.state", map[string]any{})
	if st["live"] != true || st["marked"] != true {
		t.Fatalf("the state: %v", st)
	}
	by := map[string]map[string]any{}
	for _, d := range st["disks"].([]any) {
		m := d.(map[string]any)
		by[m["name"].(string)] = m
	}
	if d := by["nvme0n1"]; d["model"] != "Samsung SSD 980" || d["size"] != "500GB" || d["refused"] != "" || d["confirm"] != "Samsung SSD 980" || d["partitions"] != float64(1) {
		t.Errorf("the NVMe: %v", d)
	}
	if d := by["sdb"]; d["running_from"] != true || !strings.Contains(d["refused"].(string), "running from it") {
		t.Errorf("the stick: %v", d)
	}
	if d := by["sdc"]; !strings.Contains(d["refused"].(string), "too small") {
		t.Errorf("the small one: %v", d)
	}
	// A model the kernel pads inside is typed with single spaces.
	if d := by["sda"]; d["confirm"] != "WDC WD10EZEX" {
		t.Errorf("a padded model: %v", d)
	}
	if d := by["mmcblk0"]; d["confirm"] != "mmcblk0" {
		t.Errorf("one without a model is confirmed by its name: %v", d)
	}

	refused := func(args map[string]any, want string) {
		t.Helper()
		got := f.call(t, "core.machine.install", args)
		if got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), want) {
			t.Errorf("%v: %v (want %q)", args, got, want)
		}
	}
	refused(map[string]any{"disk": "sdb", "confirm": "SanDisk Cruzer"}, "booted from")
	refused(map[string]any{"disk": "sdc", "confirm": "Tiny"}, "needs at least")
	refused(map[string]any{"disk": "nvme0n1", "confirm": "nvme0n1"}, "type Samsung SSD 980")
	refused(map[string]any{"disk": "nvme0n1", "confirm": "Samsung"}, "type Samsung SSD 980")
	refused(map[string]any{"disk": "sdz", "confirm": "x"}, "no disk called")
	if ops.said() != "" {
		t.Fatalf("the installer was asked: %s", ops.said())
	}
	if v, _ := f.reg.Lookup("core.machine.install"); v.Validate([]byte(`{"disk":"/dev/sda","confirm":"x"}`)) == nil ||
		v.Validate([]byte(`{"disk":"sda;reboot"}`)) == nil {
		t.Error("a disk that is not a name was taken")
	}

	ops.hold = make(chan struct{})
	got := f.call(t, "core.machine.install", map[string]any{"disk": "nvme0n1", "confirm": "  samsung  ssd 980 "})
	if got["ok"] != true {
		t.Fatalf("install: %v", got)
	}
	// One job at a time.
	if again := f.call(t, "core.machine.install", map[string]any{"disk": "mmcblk0", "confirm": "mmcblk0"}); again["ok"] != false ||
		!strings.Contains(fmt.Sprint(again["problem"]), "already being installed") {
		t.Errorf("a second job: %v", again)
	}
	for i := 0; i < 100 && !strings.Contains(fmt.Sprint(f.call(t, "core.machine.state", map[string]any{})["job"]), "copying"); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if j := fmt.Sprint(f.call(t, "core.machine.state", map[string]any{})["job"]); !strings.Contains(j, "copying the system") ||
		!strings.Contains(j, "Installing onto Samsung SSD 980 (/dev/nvme0n1, 500GB)") || !strings.Contains(j, "running") {
		t.Errorf("the job while it runs: %s", j)
	}
	close(ops.hold)
	var j *Job
	for i := 0; i < 200; i++ {
		if j = f.in.Current(); j != nil && j.State != "running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if j == nil || j.State != "done" || j.Module != "machine" || j.Disk != "nvme0n1" || j.By != "robin" ||
		j.Steps[0].Detail != "Installed onto /dev/nvme0n1." {
		t.Errorf("the job: %+v", j)
	}
	if ops.said() != "install nvme0n1 nvme0n1" {
		t.Errorf("asked: %s", ops.said())
	}

	// A failure: the job says so.
	ops.err = fmt.Errorf("the install did not finish: rsync failed")
	f.call(t, "core.machine.install", map[string]any{"disk": "mmcblk0", "confirm": "MMCBLK0"})
	for i := 0; i < 200; i++ {
		if j = f.in.Current(); j != nil && j.Disk == "mmcblk0" && j.State != "running" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if j.State != "failed" || !strings.Contains(j.Problem, "rsync failed") {
		t.Errorf("a failed install: %+v", j)
	}
}

// Not live, or live with the stick not found among the disks: nothing from the page.
func TestThisMachineIsNotInstalledFromThePageWhenItCannotBe(t *testing.T) {
	disks := map[string][2]string{"nvme0n1": {"Samsung SSD 980", "500"}, "sda": {"WD Blue", "1000"}}
	f, ops := newMachineFixture(t, machineTree(t, false, "", disks))
	if st := f.call(t, "core.machine.state", map[string]any{}); st["live"] != false {
		t.Errorf("an installed machine read as live: %v", st)
	}
	if got := f.call(t, "core.machine.install", map[string]any{"disk": "sda", "confirm": "WD Blue"}); got["ok"] != false ||
		!strings.Contains(fmt.Sprint(got["problem"]), "installed already") {
		t.Errorf("installed: %v", got)
	}
	g, ops2 := newMachineFixture(t, machineTree(t, true, "", disks))
	if st := g.call(t, "core.machine.state", map[string]any{}); st["live"] != true || st["marked"] != false {
		t.Errorf("live, the stick not found: %v", st)
	}
	if got := g.call(t, "core.machine.install", map[string]any{"disk": "sda", "confirm": "WD Blue"}); got["ok"] != false ||
		!strings.Contains(fmt.Sprint(got["problem"]), "panelctl install") {
		t.Errorf("the stick not found: %v", got)
	}
	if ops.said() != "" || ops2.said() != "" {
		t.Errorf("the installer was asked: %q %q", ops.said(), ops2.said())
	}
}
