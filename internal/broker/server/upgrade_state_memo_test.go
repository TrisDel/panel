package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

/* core.upgrade.state is polled every five seconds by the band on every
 * page. The binaries it asks for their version are run once, and again
 * only when they change (1.92.4). */
func TestTheUpgradeStateRunsABinaryOnlyWhenItChanges(t *testing.T) {
	dir := t.TempDir()
	sbin := filepath.Join(dir, "sbin")
	os.MkdirAll(sbin, 0o755)
	count := filepath.Join(dir, "runs")
	write := func(version string) {
		p := filepath.Join(sbin, "panelctl")
		os.Remove(p) // a new file, as an upgrade writes one
		os.WriteFile(p, []byte("#!/bin/sh\necho x >> '"+count+"'\necho "+version+"\n"), 0o755)
	}
	write("1.0.0")

	reg := NewRegistry()
	if err := RegisterUpgradeVerbs(reg, UpgradeConfig{
		SbinDir: sbin, ShareDir: filepath.Join(dir, "share"),
		WorkDir: filepath.Join(dir, "work"), Version: "1.0.0",
	}); err != nil {
		t.Fatal(err)
	}
	runs := func() int {
		b, _ := os.ReadFile(count)
		return strings.Count(string(b), "x")
	}
	state := func() map[string]any { return run(t, reg, "core.upgrade.state", map[string]any{}) }

	for i := 0; i < 5; i++ {
		if got := state()["installed"]; got != "1.0.0" {
			t.Fatalf("installed = %v", got)
		}
	}
	if n := runs(); n != 1 {
		t.Errorf("five polls ran the binary %d times, want 1", n)
	}

	time.Sleep(10 * time.Millisecond)
	write("1.1.0")
	if got := state()["installed"]; got != "1.1.0" {
		t.Errorf("after the binary changed, installed = %v, want 1.1.0", got)
	}
	if n := runs(); n != 2 {
		t.Errorf("a changed binary was not run again: %d runs", n)
	}
}
