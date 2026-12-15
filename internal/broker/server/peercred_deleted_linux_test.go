//go:build linux

package server

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

/* A caller whose binary an upgrade has just replaced (1.92.4).
 *
 * The operator's Pi logged, mid-upgrade: "refusing connection from uid
 * 107 running /usr/local/sbin/panel-api (deleted): not a registered
 * caller". This starts a real process, deletes its binary, and asks
 * what the broker makes of it. */
func TestACallerWhoseBinaryWasReplacedIsStillKnown(t *testing.T) {
	src, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep here")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "panel-api")
	in, _ := os.Open(src)
	out, _ := os.OpenFile(bin, os.O_CREATE|os.O_WRONLY, 0o755)
	io.Copy(out, in)
	in.Close()
	out.Close()

	cmd := exec.Command(bin, "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	time.Sleep(50 * time.Millisecond)
	os.Remove(bin)

	link, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", cmd.Process.Pid))
	if err != nil {
		t.Skip("cannot read /proc here")
	}
	if link == bin {
		t.Fatalf("the kernel did not mark the binary deleted (%q), so this tests nothing", link)
	}
	if got := callerExe(link); got != bin {
		t.Errorf("a caller whose binary was replaced reads as %q, not %q, and would be refused", got, bin)
	}
}
