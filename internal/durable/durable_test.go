package durable

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

/* What can be tested here is that the write is correct and complete, not
 * that it survives a real power cut -- nothing in a container can pull the
 * plug. So these assert the properties that make survival possible: the
 * file is fully there afterwards, the old contents are intact if the write
 * fails, and no temporary file is left behind to be mistaken for state.
 */

func TestWriteFileReplacesAtomically(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "marker.json")

	if err := WriteFile(path, []byte("first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteFile(path, []byte("second\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "second\n" {
		t.Errorf("contents = %q", b)
	}
}

/* No .tmp left behind.
 *
 * It sits in the same directory as the marker and is named after it. A
 * leftover restore.json.tmp beside restore.json is the kind of thing
 * somebody reads as a second pending restore at exactly the moment they are
 * trying to work out what the machine is doing.
 */
func TestNoTemporaryFileIsLeftBehind(t *testing.T) {
	dir := t.TempDir()
	if err := WriteFile(filepath.Join(dir, "marker.json"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Errorf("left %s behind", e.Name())
		}
	}
	if len(entries) != 1 {
		t.Errorf("directory holds %d files, want 1", len(entries))
	}
}

func TestModeIsHonoured(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secret")
	if err := WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v; a marker readable by anything is a different bug", fi.Mode().Perm())
	}
}

/* A write into a directory that does not exist must fail and leave
 * nothing, rather than half-create something.
 */
func TestAnImpossibleWriteLeavesTheOldFileAlone(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "marker.json")
	if err := WriteFile(path, []byte("good\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A path whose parent is a file, not a directory.
	bad := filepath.Join(path, "child")
	if err := WriteFile(bad, []byte("bad\n"), 0o600); err == nil {
		t.Error("writing under a regular file should fail")
	}
	b, _ := os.ReadFile(path)
	if string(b) != "good\n" {
		t.Errorf("the existing file was damaged: %q", b)
	}
}

func TestSyncDirReportsAMissingDirectory(t *testing.T) {
	if err := SyncDir(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Error("a directory that cannot be synced is a disk in trouble and " +
			"must not be reported as success")
	}
}

/* THE REPLACEMENT MUST NOT NARROW ACCESS.
 *
 * This writes a new file and renames it over the old one, so without care
 * the result carries the identity of whoever is running rather than the
 * ownership the file had. That broke a real appliance: panel.conf is
 * root:_panel 0640 so panel-api can read it, `ifaces detect --apply`
 * rewrote it as root, and the panel could no longer read its own
 * configuration. Every process kept running except the one serving the web
 * interface.
 */
func TestTheModeOfAnExistingFileIsKept(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "panel.conf")
	if err := os.WriteFile(path, []byte("old\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	// A caller asking for 0600 is stating a default for a file that does
	// not exist yet, not an instruction to change one that does.
	if err := WriteFile(path, []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o640 {
		t.Errorf("mode became %v; the existing 0640 should have won", fi.Mode().Perm())
	}
}

func TestTheGroupOfAnExistingFileIsKept(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "panel.conf")
	if err := os.WriteFile(path, []byte("old\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	// Any group this process can reach that is not its own. Running as
	// root in the test container, gid 1 (daemon) exists everywhere.
	const otherGID = 1
	if err := os.Chown(path, 0, otherGID); err != nil {
		t.Skipf("cannot chown here: %v", err)
	}
	if err := WriteFile(path, []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Skip("no stat available")
	}
	if int(st.Gid) != otherGID {
		t.Errorf("group became %d; the existing %d should have been kept "+
			"-- this is the fault that stopped panel-api reading panel.conf",
			st.Gid, otherGID)
	}
	if fi.Mode().Perm() != 0o640 {
		t.Errorf("mode became %v, want 0640", fi.Mode().Perm())
	}
}

// A file that does not exist yet takes the mode the caller asked for.
func TestANewFileUsesTheRequestedMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fresh")
	if err := WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(path)
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", fi.Mode().Perm())
	}
}
