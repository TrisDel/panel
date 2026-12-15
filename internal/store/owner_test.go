package store

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

/* The database follows the directory that holds it.
 *
 * panel-api runs as an unprivileged account; panelctl is run by an
 * administrator as root. Whichever creates the file decides who owns it,
 * and on a fresh appliance that is panelctl -- so panel.db came out
 * root:root and signing in returned "attempt to write a readonly
 * database". Every page loaded; only the login failed, which reads as a
 * password problem and is not one.
 */
func TestTheDatabaseTakesTheOwnerOfItsDirectory(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to change ownership")
	}
	dir := t.TempDir()
	// gid 1 (daemon) exists on every Linux and stands in for _panel.
	const wantGID = 1
	if err := os.Chown(dir, 0, wantGID); err != nil {
		t.Skipf("cannot chown here: %v", err)
	}

	path := filepath.Join(dir, "panel.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		fi, err := os.Stat(p)
		if err != nil {
			continue // -wal and -shm need not exist yet
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			t.Skip("no stat available")
		}
		if int(st.Gid) != wantGID {
			t.Errorf("%s has gid %d, want %d -- the account the panel runs "+
				"as cannot write it", filepath.Base(p), st.Gid, wantGID)
		}
		if fi.Mode().Perm()&0o007 != 0 {
			t.Errorf("%s is world-readable (%v); it holds password hashes "+
				"and second-factor seeds", filepath.Base(p), fi.Mode().Perm())
		}
	}
}

// A database whose directory already matches is left alone, and one opened
// by a non-root process is never touched.
func TestAMatchingOwnerIsNotChanged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "panel.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	fst, ok1 := fi.Sys().(*syscall.Stat_t)
	dst, ok2 := di.Sys().(*syscall.Stat_t)
	if !ok1 || !ok2 {
		t.Skip("no stat available")
	}
	if fst.Uid != dst.Uid || fst.Gid != dst.Gid {
		t.Errorf("db is %d:%d but its directory is %d:%d",
			fst.Uid, fst.Gid, dst.Uid, dst.Gid)
	}
}
