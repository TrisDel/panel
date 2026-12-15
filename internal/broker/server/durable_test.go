package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The point of all this is a machine that comes back from a power cut without
// a prompt on the console nobody can answer. These check the shape rather than
// pulling the plug: the failure only appears on real hardware losing power at
// one particular instant, so what is testable is that every step happens.

func TestInstalledFileHasItsContents(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pf.conf")
	if err := installFile(path, []byte("block all\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "block all\n" {
		t.Errorf("read back %q", got)
	}
	// And leaves nothing behind: a .tmp surviving would be read as a candidate
	// on the next start-up sweep.
	if entries, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(entries) != 0 {
		t.Errorf("left %v behind", entries)
	}
}

func TestInstalledFileReplacesWhatWasThere(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "unbound.conf")
	if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := installFile(path, []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "new\n" {
		t.Errorf("read back %q", got)
	}
}

func TestInstalledFileKeepsItsMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hostname.em1")
	if err := installFile(path, []byte("up\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o640 {
		t.Errorf("mode is %v; netstart(8) warns about a hostname.if it considers insecure", fi.Mode().Perm())
	}
}

// A write that cannot be made must not leave a half-written name in place of a
// good file.
func TestAFailedInstallLeavesTheOriginal(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "pf.conf")
	if err := installFile(path, []byte("x\n"), 0o600); err == nil {
		t.Fatal("writing into a directory that does not exist reported success")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("something was created anyway")
	}
}

func TestSyncDirReportsAMissingDirectory(t *testing.T) {
	if err := syncDir(filepath.Join(t.TempDir(), "nowhere")); err == nil {
		t.Error("syncing a directory that does not exist reported success")
	}
}

/* Every write on the commit path goes through these.
 *
 * Checked by reading the source, because the fault is an absence: a plain
 * os.WriteFile followed by os.Rename passes every functional test there is and
 * loses the file to a power cut at one particular instant. What can be asserted
 * is that nobody reintroduced the shape.
 */
func TestTheCommitPathWritesDurably(t *testing.T) {
	src, err := os.ReadFile("commit.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)

	if strings.Contains(body, "os.WriteFile(") {
		t.Error("commit.go writes a file without forcing it to disk; " +
			"use installFile or writeFileSync")
	}
	// Every rename into place is followed by a directory sync, since the name
	// is what a power cut loses.
	renames := strings.Count(body, "os.Rename(")
	syncs := strings.Count(body, "syncDir(")
	if syncs < renames {
		t.Errorf("%d rename(s) and only %d directory sync(s): rename(2) is atomic, not durable",
			renames, syncs)
	}
}
