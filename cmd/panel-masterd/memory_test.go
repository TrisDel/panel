package main

import (
	"os/exec"
	"strings"
	"testing"
)

/* Each child is told its own soft memory limit (1.188.0): the api and the
 * net module theirs, every other module the modules', the broker and the
 * installer theirs; and appended after the master's environment, the
 * child's is the one its program sees -- the unit gives the master one too. */
func TestEachChildIsToldItsMemoryLimit(t *testing.T) {
	for name, want := range map[string]string{
		"api": "GOMEMLIMIT=256MiB", "mod-net": "GOMEMLIMIT=128MiB", "mod-dns": "GOMEMLIMIT=64MiB",
		"mod-nas": "GOMEMLIMIT=64MiB", "brokerd": "GOMEMLIMIT=64MiB", "installd": "GOMEMLIMIT=64MiB",
	} {
		if got := strings.Join(memEnv(name), " "); got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if got := memEnv("redirect-0"); got != nil {
		t.Errorf("something that is not a child of ours told a limit: %v", got)
	}
	// The child's after the master's: the later one is what the program reads.
	cmd := exec.Command("/bin/sh", "-c", `printf %s "$GOMEMLIMIT"`)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin", "GOMEMLIMIT=48MiB"}, memEnv("api")...)
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("no /bin/sh here: %v", err)
	}
	if string(out) != "256MiB" {
		t.Errorf("the child read %q, not its own limit", out)
	}
}
