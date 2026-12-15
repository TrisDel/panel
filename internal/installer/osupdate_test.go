package installer

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

/* A machine for Debian's updates (1.129.0): a fake apt-get that logs what
 * it was asked and answers a plan, an upgrade and an autoremove as apt
 * does; a /proc with a running kernel and processes; a /boot. */
type osMachine struct {
	l                   *Local
	log, proc, boot, rc string
}

const aptPlan = `NOTE: This is only a simulation!
Reading package lists...
Inst libc6 [2.41-12] (2.41-12+deb13u1 Debian-Security:13/stable-security [amd64]) []
Inst linux-image-6.12.57+deb13-amd64 (6.12.57-1 Debian:13.2/stable [amd64])
Inst linux-image-amd64 [6.12.48-1] (6.12.57-1 Debian:13.2/stable [amd64])
Conf libc6 (2.41-12+deb13u1 Debian-Security:13/stable-security [amd64])
`

const aptAutoremove = `Remv linux-image-6.12.38+deb13-amd64 [6.12.38-1]
Remv linux-image-6.12.48+deb13-amd64 [6.12.48-1]
Remv libfoo1 [1.0-1]
`

func newOSMachine(t *testing.T, plan string, failUpgrade bool) *osMachine {
	t.Helper()
	dir := t.TempDir()
	m := &osMachine{log: filepath.Join(dir, "apt.log"), proc: filepath.Join(dir, "proc"), boot: filepath.Join(dir, "boot"),
		rc: filepath.Join(dir, "policy-rc.d")}
	os.WriteFile(filepath.Join(dir, "plan"), []byte(plan), 0o644)
	os.WriteFile(filepath.Join(dir, "autoremove"), []byte(aptAutoremove), 0o644)
	fail := "exit 0"
	if failUpgrade {
		fail = "echo 'E: Sub-process /usr/bin/dpkg returned an error code (1)'; exit 100"
	}
	apt := filepath.Join(dir, "apt-get")
	os.WriteFile(apt, []byte(`#!/bin/sh
echo "$*" >> `+m.log+`
for a; do last=$a; done
case "$*" in
*" -s upgrade "*) cat `+dir+`/plan ;;
*" -y upgrade "*) `+fail+` ;;
*" -s autoremove"*) cat `+dir+`/autoremove ;;
esac
exit 0
`), 0o755)
	os.MkdirAll(filepath.Join(m.proc, "sys", "kernel"), 0o755)
	os.WriteFile(filepath.Join(m.proc, "sys", "kernel", "osrelease"), []byte("6.12.48+deb13-amd64\n"), 0o644)
	os.MkdirAll(m.boot, 0o755)
	for _, k := range []string{"6.12.38+deb13-amd64", "6.12.48+deb13-amd64"} {
		os.WriteFile(filepath.Join(m.boot, "vmlinuz-"+k), nil, 0o644)
	}
	m.process("1", "systemd", "7f00-7f01 r-xp 00000000 08:01 1234 /usr/lib/x86_64-linux-gnu/libc.so.6\n")
	m.l = NewLocal(Config{AptGet: apt, PolicyRcd: m.rc, OS: OSConfig{Proc: m.proc, Boot: m.boot}})
	return m
}

func (m *osMachine) process(pid, name, maps string) {
	os.MkdirAll(filepath.Join(m.proc, pid), 0o755)
	os.WriteFile(filepath.Join(m.proc, pid, "comm"), []byte(name+"\n"), 0o644)
	os.WriteFile(filepath.Join(m.proc, pid, "maps"), []byte(maps), 0o644)
}

func (m *osMachine) asked() []string {
	b, _ := os.ReadFile(m.log)
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l != "" {
			// Without the options every run carries.
			l = strings.TrimPrefix(l, "-q -o DPkg::Lock::Timeout=120 ")
			l = strings.TrimPrefix(l, "-o APT::Status-Fd=3 ")
			out = append(out, l)
		}
	}
	return out
}

// The updates: lists read, a plan, the upgrade, old kernels (and only those) removed.
func TestDebiansUpdatesAreInstalled(t *testing.T) {
	m := newOSMachine(t, aptPlan, false)
	os.WriteFile(m.rc, []byte("#!/bin/sh\n"+PolicyMarker+"\nexit 101\n"), 0o755)
	var said []string
	res, out, err := m.l.OS(context.Background(), "install", func(s string) { said = append(said, s) })
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want := []string{
		"update",
		"-s upgrade --with-new-pkgs -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold",
		"-y upgrade --with-new-pkgs -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold",
		"-s autoremove",
		"-y remove --purge -- linux-image-6.12.38+deb13-amd64",
	}
	if got := m.asked(); !reflect.DeepEqual(got, want) {
		t.Errorf("apt was asked:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !reflect.DeepEqual(res.Installed, []OSPackage{
		{Name: "libc6", From: "2.41-12", To: "2.41-12+deb13u1"},
		{Name: "linux-image-6.12.57+deb13-amd64", To: "6.12.57-1"},
		{Name: "linux-image-amd64", From: "6.12.48-1", To: "6.12.57-1"},
	}) {
		t.Errorf("installed: %+v", res.Installed)
	}
	if len(res.Removed) != 1 || res.Removed[0].Name != "linux-image-6.12.38+deb13-amd64" {
		t.Errorf("removed: %+v (the running kernel's, and anything but a kernel, stay)", res.Removed)
	}
	if _, err := os.Stat(m.rc); !os.IsNotExist(err) {
		t.Error("a hold an interrupted install left still keeps services from restarting")
	}
	if !strings.Contains(strings.Join(said, "|"), "Installing 3 updates") || out != "3 updates installed; 1 old kernel packages removed" {
		t.Errorf("said %v; %q", said, out)
	}
}

// Nothing offered: no upgrade run, nothing removed.
func TestNothingToUpdateRunsNoUpgrade(t *testing.T) {
	m := newOSMachine(t, "NOTE: This is only a simulation!\n", false)
	res, out, err := m.l.OS(context.Background(), "install", nil)
	if err != nil || len(res.Installed) != 0 || out != "nothing to update" {
		t.Fatalf("%+v %q %v", res, out, err)
	}
	if got := m.asked(); len(got) != 2 {
		t.Errorf("apt was asked %v", got)
	}
}

// An upgrade that fails says apt's last words and is an error.
func TestAFailedUpgradeSaysWhy(t *testing.T) {
	m := newOSMachine(t, aptPlan, true)
	_, _, err := m.l.OS(context.Background(), "install", nil)
	if err == nil || !strings.Contains(err.Error(), "dpkg returned an error code") {
		t.Fatalf("%v", err)
	}
}

/* A restart is needed for a newer kernel than the one running, or for
 * programs running a library an update replaced; not otherwise. */
func TestARestartIsNeededWhenItIs(t *testing.T) {
	m := newOSMachine(t, "", false)
	ctx := context.Background()
	if res, _, _ := m.l.OS(ctx, "check", nil); res.Restart.Needed || res.Restart.Running != "6.12.48+deb13-amd64" {
		t.Errorf("nothing new: %+v", res.Restart)
	}
	if got := m.asked(); len(got) != 0 {
		t.Errorf("a check ran apt: %v", got)
	}
	os.WriteFile(filepath.Join(m.boot, "vmlinuz-6.12.57+deb13-amd64"), nil, 0o644)
	if res, _, _ := m.l.OS(ctx, "check", nil); !res.Restart.Needed || res.Restart.Kernel != "6.12.57+deb13-amd64" {
		t.Errorf("a new kernel: %+v", res.Restart)
	}
	os.Remove(filepath.Join(m.boot, "vmlinuz-6.12.57+deb13-amd64"))
	/* Another flavour beside it, newer or not -- a Raspberry Pi's Pi 5
	 * kernel beside the Pi 4's it runs (1.141.1) -- is not this machine's. */
	os.WriteFile(filepath.Join(m.boot, "vmlinuz-6.12.57+deb13-rt-amd64"), nil, 0o644)
	os.WriteFile(filepath.Join(m.boot, "vmlinuz-6.12.48+deb13-cloud-amd64"), nil, 0o644)
	if res, _, _ := m.l.OS(ctx, "check", nil); res.Restart.Needed {
		t.Errorf("another flavour's kernel: %+v", res.Restart)
	}
	os.Remove(filepath.Join(m.boot, "vmlinuz-6.12.57+deb13-rt-amd64"))
	os.Remove(filepath.Join(m.boot, "vmlinuz-6.12.48+deb13-cloud-amd64"))
	m.process("812", "sshd", "7f00-7f01 r-xp 00000000 08:01 99 /usr/lib/x86_64-linux-gnu/libc.so.6 (deleted)\n")
	m.process("813", "app", "7f00-7f01 rw-s 00000000 00:01 7 /dev/shm/x (deleted)\n7f00-7f01 rw-p 00000000 00:00 0 \n")
	m.process("815", "localedef", "7f00-7f01 r--p 00000000 08:01 97 /usr/lib/locale/locale-archive (deleted)\n")
	m.process("814", "sshd", "7f00-7f01 r-xp 00000000 08:01 98 /lib/x86_64-linux-gnu/libssl.so.3 (deleted)\n")
	if res, _, _ := m.l.OS(ctx, "check", nil); !res.Restart.Needed || res.Restart.Kernel != "" ||
		!reflect.DeepEqual(res.Restart.Programs, []string{"sshd"}) {
		t.Errorf("an old library: %+v", res.Restart)
	}
	if _, _, err := m.l.OS(ctx, "reboot", nil); err == nil {
		t.Error("an op it does not do was taken")
	}
}

/* The operator's Pi 4 (1.141.1): "a new kernel (6.18.50+rpt-rpi-2712,
 * running 6.18.50+rpt-rpi-v8)" after every restart -- the Pi 5's kernel,
 * installed beside it, taken for a newer one. */
func TestAPisOtherKernelIsNotNewer(t *testing.T) {
	boot := t.TempDir()
	for _, rel := range []string{"6.18.50+rpt-rpi-v8", "6.18.50+rpt-rpi-2712", "6.18.47+rpt-rpi-v8"} {
		os.WriteFile(filepath.Join(boot, "vmlinuz-"+rel), nil, 0o644)
	}
	if got := newestKernel(boot, "6.18.50+rpt-rpi-v8"); got != "6.18.50+rpt-rpi-v8" {
		t.Errorf("a Pi 4: %q", got)
	}
	if got := newestKernel(boot, "6.18.50+rpt-rpi-2712"); got != "6.18.50+rpt-rpi-2712" {
		t.Errorf("a Pi 5: %q", got)
	}
	os.WriteFile(filepath.Join(boot, "vmlinuz-6.18.52+rpt-rpi-v8"), nil, 0o644)
	if got := newestKernel(boot, "6.18.50+rpt-rpi-v8"); got != "6.18.52+rpt-rpi-v8" {
		t.Errorf("a Pi 4's newer one: %q", got)
	}
	if v, fl := splitKernel("6.1.0-18-rt-amd64"); v != "6.1.0-18" || fl != "rt-amd64" {
		t.Errorf("split: %q %q", v, fl)
	}
}

func TestKernelsAreOrderedByTheirNumbers(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"6.12.57+deb13-amd64", "6.12.48+deb13-amd64", 1},
		{"6.12.9+deb13-arm64", "6.12.10+deb13-arm64", -1},
		{"6.12.48+deb13-amd64", "6.12.48+deb13-amd64", 0},
		{"6.12.48+deb13u1-amd64", "6.12.48+deb13-amd64", 1},
		{"6.18.50+rpt-rpi-2712", "6.18.50+rpt-rpi-v8", -1}, // the same version; flavours by name, not as numbers
		{"6.18.51+rpt-rpi-v8", "6.18.50+rpt-rpi-v8", 1},
		{"6.1.0-18-amd64", "6.1.0-9-amd64", 1},
	} {
		if got := compareKernel(c.a, c.b); got != c.want {
			t.Errorf("%s vs %s: %d", c.a, c.b, got)
		}
	}
}

// Over the wire, as the broker asks.
func TestTheBrokerAsksForDebiansUpdates(t *testing.T) {
	ops := &fakeOps{}
	cl := serveFake(t, ops, anyone)
	var seen []string
	res, out, err := cl.OS(context.Background(), "install", func(s string) { seen = append(seen, s) })
	if err != nil || out != "1 update installed; a restart is needed" || len(res.Installed) != 1 || !res.Restart.Needed ||
		!reflect.DeepEqual(seen, []string{"Reading Debian's lists"}) {
		t.Errorf("%+v %q %v %v", res, out, err, seen)
	}
	if _, _, err := cl.OS(context.Background(), "upgrade-everything", nil); err == nil || !strings.Contains(err.Error(), "does not") {
		t.Errorf("an op it does not do: %v", err)
	}
}
