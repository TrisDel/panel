package installer

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

/* An install onto a disk asked over the wire (1.139.0): its lines come
 * as progress, its answer back; a request naming something that is not a
 * disk, or confirmed as another, is refused before it reaches the job. */
func TestAMachineInstallIsAskedOverTheWire(t *testing.T) {
	ops := &fakeOps{}
	cl := serveFake(t, ops, anyone)
	var said []string
	out, err := cl.Machine(context.Background(), MachineRequest{Op: "install", Disk: "nvme0n1", Confirm: "nvme0n1"},
		func(s string) { said = append(said, s) })
	if err != nil || out != "Installed onto /dev/nvme0n1." || len(said) != 1 || !strings.Contains(said[0], "copying") {
		t.Errorf("install: %q %v %v", out, err, said)
	}
	for _, bad := range []MachineRequest{
		{Op: "install", Disk: "nvme0n1", Confirm: "sda"},
		{Op: "install", Disk: "/dev/sda", Confirm: "/dev/sda"},
		{Op: "install", Disk: "sda;rm", Confirm: "sda;rm"},
		{Op: "install", Disk: "-x", Confirm: "-x"},
		{Op: "erase", Disk: "sda", Confirm: "sda"},
	} {
		if _, err := cl.Machine(context.Background(), bad, nil); err == nil {
			t.Errorf("%+v taken", bad)
		}
	}
	ops.mu.Lock()
	defer ops.mu.Unlock()
	if strings.Join(ops.calls, ",") != "machine install nvme0n1" {
		t.Errorf("reached the job: %v", ops.calls)
	}
}

/* Run as panelctl install with the disk and its confirmation, its lines
 * passed on, the last ones the answer; a failure says its last line. */
func TestAMachineInstallRunsPanelctl(t *testing.T) {
	dir := t.TempDir()
	args := filepath.Join(dir, "args")
	fake := filepath.Join(dir, "panelctl")
	os.WriteFile(fake, []byte("#!/bin/sh\necho \"$@\" > "+args+"\necho '  writing -- do not switch the machine off'\necho\n"+
		"echo '    copying the system'\n[ \"$5\" = \"--confirm\" ] && [ \"$6\" = sda ] || { echo 'that does not match' >&2; exit 1; }\necho 'Installed onto /dev/sda.'\n"), 0o755)
	l := NewLocal(Config{Machine: MachineConfig{Panelctl: fake, Conf: "/etc/panel/panel.conf"}, Logger: log.New(io.Discard, "", 0)})
	var said []string
	out, err := l.Machine(context.Background(), MachineRequest{Op: "install", Disk: "sda", Confirm: "sda"}, func(s string) { said = append(said, s) })
	b, _ := os.ReadFile(args)
	if err != nil || strings.TrimSpace(string(b)) != "-f /etc/panel/panel.conf install /dev/sda --confirm sda" ||
		strings.Join(said, "|") != "writing -- do not switch the machine off|copying the system|Installed onto /dev/sda." ||
		!strings.HasSuffix(out, "Installed onto /dev/sda.") {
		t.Errorf("ran %q: %q %v %v", b, out, err, said)
	}
	os.WriteFile(fake, []byte("#!/bin/sh\necho 'that does not match /dev/sda, so nothing was done' >&2\nexit 1\n"), 0o755)
	if _, err := l.Machine(context.Background(), MachineRequest{Op: "install", Disk: "sda", Confirm: "sda"}, nil); err == nil ||
		!strings.Contains(err.Error(), "nothing was done") {
		t.Errorf("a failure: %v", err)
	}
}
