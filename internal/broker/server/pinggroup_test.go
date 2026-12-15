package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

/* The net module's group may ping (1.145.1, decision 220; 1.147.0,
 * decision 226): Linux's own "1 0" becomes that group alone, now and after
 * a restart, and so does the panel's own earlier "0 0"; a range that
 * already has the group, or one somebody else set, is left as it is. */
func TestTheNetModulesGroupMayPing(t *testing.T) {
	const gid = 997
	for _, c := range []struct {
		had, now string
		ours     bool // the panel's file is there already
		file     bool
	}{
		{"1\t0\n", "997 997\n", false, true},                 // Linux's default: no group
		{"0\t2147483647\n", "0\t2147483647\n", false, false}, // systemd's: every group
		{"0 0\n", "997 997\n", true, true},                   // the panel's own, from 1.145.1
		{"0 0\n", "0 0\n", false, false},                     // somebody's choice
		{"997 997\n", "997 997\n", true, true},               // done already
		{"100 200\n", "100 200\n", false, false},
	} {
		dir := t.TempDir()
		proc := filepath.Join(dir, "ping_group_range")
		os.WriteFile(proc, []byte(c.had), 0o644)
		sysctl := filepath.Join(dir, "sysctl.d")
		if c.ours {
			os.MkdirAll(sysctl, 0o755)
			os.WriteFile(filepath.Join(sysctl, PingGroupFile), []byte("net.ipv4.ping_group_range = 0 0\n"), 0o644)
		}
		said, err := EnsurePingGroup(proc, sysctl, gid)
		if err != nil {
			t.Fatalf("%q: %v", c.had, err)
		}
		if b, _ := os.ReadFile(proc); string(b) != c.now {
			t.Errorf("%q: the kernel now %q", c.had, b)
		}
		b, err := os.ReadFile(filepath.Join(sysctl, PingGroupFile))
		changed := c.now != c.had
		if c.file != (err == nil) || (changed && !strings.Contains(string(b), "\nnet.ipv4.ping_group_range = 997 997\n")) {
			t.Errorf("%q: the file %v %q", c.had, err, b)
		}
		if changed != (said != "") {
			t.Errorf("%q: said %q", c.had, said)
		}
	}
	dir := t.TempDir()
	for _, bad := range []string{"", "1", "a b", "1 0 2"} {
		proc := filepath.Join(dir, "p")
		os.WriteFile(proc, []byte(bad), 0o644)
		if _, err := EnsurePingGroup(proc, dir, gid); err == nil {
			t.Errorf("%q read", bad)
		}
	}
	if _, err := EnsurePingGroup(filepath.Join(dir, "none"), dir, gid); err == nil {
		t.Error("no file read")
	}
}
