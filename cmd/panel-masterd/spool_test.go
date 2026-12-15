package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

/* The upload spool has to be reachable by an unprivileged process.
 *
 * This has been got wrong three times in one day, each time differently:
 *
 *   1. the broker created it 0750 root:root -- the api could not write
 *   2. the chown was moved to the broker, which is forbidden from
 *      chowning at all and was refused by pledge_guard_test
 *   3. the master gave the spool to the api and left the PARENT 0750
 *      root:root -- a directory the api owns, inside one it cannot enter
 *
 * The third is the one worth a test. It looks correct in an `ls` of the
 * spool itself, and the failure is one directory up.
 *
 * Checked by actually writing as the account rather than by reading
 * modes, because reading modes is what produced two of the three wrong
 * answers.
 */
func TestTheUploadSpoolIsReachableByThePanelAccount(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("not root; cannot create directories for another account")
	}
	if _, err := exec.LookPath("su"); err != nil {
		t.Skip("no su to test with")
	}
	if err := exec.Command("id", "_panel").Run(); err != nil {
		t.Skip("no _panel account on this machine")
	}

	/* Not t.TempDir(): it returns <pattern>/001 and leaves <pattern> at
	 * 0700, so the walk fails one level above anything this creates and
	 * the test measures the temp directory rather than the master's work.
	 *
	 * Exactly the trap the selfcert tests hit this morning, noted there,
	 * and fallen into again here. */
	root, err := os.MkdirTemp("", "spool-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, "upgrade")
	// Exactly what the master does.
	if err := os.MkdirAll(base, 0o751); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0o751); err != nil {
		t.Fatal(err)
	}
	spool := filepath.Join(base, "spool")
	if err := makeOwned(spool, "_panel", "_panel"); err != nil {
		t.Fatalf("the master could not create the spool: %v", err)
	}

	target := filepath.Join(spool, "incoming.tar.gz")
	out, err2 := exec.Command("su", "-s", "/bin/sh", "_panel",
		"-c", "touch "+target).CombinedOutput()
	if err2 != nil {
		t.Fatalf("the panel account cannot write the upload: %v\n%s", err2, out)
	}

	/* And it must still not be able to read the rest: the staged release,
	 * the previous version and the marker live beside the spool and are
	 * none of the web tier's business. */
	out, err2 = exec.Command("su", "-s", "/bin/sh", "_panel",
		"-c", "ls "+base).CombinedOutput()
	if err2 == nil {
		t.Errorf("the panel account can list %s, which holds root's upgrade state:\n%s",
			base, out)
	}

	fi, err := os.Stat(base)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o001 == 0 {
		t.Errorf("%s is mode %o, which nothing unprivileged can traverse",
			base, fi.Mode().Perm())
	}
	st := fi.Sys().(*syscall.Stat_t)
	if st.Uid != 0 {
		t.Errorf("the upgrade directory should belong to root, not uid %d", st.Uid)
	}
}
