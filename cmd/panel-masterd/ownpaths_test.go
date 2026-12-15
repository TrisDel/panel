package main

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

/* The panel fixing its own files.
 *
 * Both faults this guards against were found on an installed appliance and
 * both were reported to the operator as a chown to run by hand. One stopped
 * the panel; the other served the login page and refused the password,
 * which reads as a wrong password and is not one.
 */
func TestModesAreTightenedNeverLoosened(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	dir := t.TempDir()
	loose := filepath.Join(dir, "loose")
	tight := filepath.Join(dir, "tight")
	if err := os.WriteFile(loose, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tight, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	lg := log.New(&buf, "", 0)

	// 0644 holds bits 0640 does not allow: the world-readable bit goes.
	fixOne(pathRule{loose, "root", 0o640, "a loose file"}, 0, 0, lg)
	if fi, _ := os.Stat(loose); fi.Mode().Perm() != 0o640 {
		t.Errorf("loose file is %v, want 0640", fi.Mode().Perm())
	}
	/* An operator who deliberately made something MORE restrictive keeps
	 * it. A rule is a ceiling, not a target -- otherwise this would undo
	 * somebody's hardening every time the panel restarted. */
	fixOne(pathRule{tight, "root", 0o640, "a tight file"}, 0, 0, lg)
	if fi, _ := os.Stat(tight); fi.Mode().Perm() != 0o600 {
		t.Errorf("tight file became %v; 0600 should have been left alone",
			fi.Mode().Perm())
	}
}

func TestTheOwnerIsCorrected(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	path := filepath.Join(t.TempDir(), "panel.db")
	if err := os.WriteFile(path, []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	const wantUID, wantGID = 1, 1
	var buf bytes.Buffer
	lg := log.New(&buf, "", 0)
	fixOne(pathRule{path, "panel", 0o640, "the database"}, wantUID, wantGID, lg)

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Skip("no stat")
	}
	if int(st.Uid) != wantUID || int(st.Gid) != wantGID {
		t.Errorf("owner is %d:%d, want %d:%d", st.Uid, st.Gid, wantUID, wantGID)
	}
	// Silently rewriting permissions is worse than failing, so it says so.
	if !bytes.Contains(buf.Bytes(), []byte("fixed the owner")) {
		t.Errorf("the change was not logged: %q", buf.String())
	}
}

/* A symlink is left alone and reported.
 *
 * Chowning through one is how a privileged process is talked into changing
 * a file it never meant to -- point /var/db/panel/panel.db at /etc/shadow
 * and a helpful installer hands it over.
 */
func TestASymlinkIsRefused(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.WriteFile(real, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	fixOne(pathRule{link, "panel", 0o640, "a link"}, 1, 1, log.New(&buf, "", 0))

	fi, err := os.Lstat(real)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := fi.Sys().(*syscall.Stat_t)
	if st != nil && (st.Uid != 0 || st.Gid != 0) {
		t.Errorf("the target was chowned through the link: %d:%d", st.Uid, st.Gid)
	}
	if !bytes.Contains(buf.Bytes(), []byte("symlink")) {
		t.Errorf("no warning was logged: %q", buf.String())
	}
}

// A path that is not there is not this function's business.
func TestAMissingPathIsIgnored(t *testing.T) {
	var buf bytes.Buffer
	fixOne(pathRule{filepath.Join(t.TempDir(), "nope"), "panel", 0o640, "x"},
		1, 1, log.New(&buf, "", 0))
	if buf.Len() != 0 {
		t.Errorf("a missing path produced output: %q", buf.String())
	}
}

/* A DIRECTORY IS NEVER TOUCHED.
 *
 * The first version of ensureOwnPaths fixed the directories holding the
 * configuration and the database, which it inferred with filepath.Dir.
 * `make smoke` went red -- masterd chowned the test tree to the panel
 * group, tightened it to 0750, and could not then enter it to read its own
 * TLS key.
 *
 * That is the small half. The large half: an operator running
 * `panel-masterd -f /etc/panel.conf` would have had the whole of /etc
 * chowned and stripped of its world bits by a process running as root.
 */
func TestADirectoryIsNeverTouched(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	dir := t.TempDir()
	before, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	fixOne(pathRule{dir, "panel", 0o750, "a directory"}, 1, 1, log.New(&buf, "", 0))

	after, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if after.Mode().Perm() != before.Mode().Perm() {
		t.Errorf("the mode changed: %v -> %v", before.Mode().Perm(), after.Mode().Perm())
	}
	st, ok := after.Sys().(*syscall.Stat_t)
	if ok && (st.Uid != 0 || st.Gid != 0) {
		t.Errorf("the directory was chowned to %d:%d", st.Uid, st.Gid)
	}
	if !bytes.Contains(buf.Bytes(), []byte("directory")) {
		t.Errorf("it was not reported: %q", buf.String())
	}
}
