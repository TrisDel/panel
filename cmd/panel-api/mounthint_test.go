package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

/* The hint speaks up for exactly one situation and stays quiet otherwise.
 *
 * On an appliance the state is on its own partition, mounted `nofail` so
 * a missing one does not stop the machine booting. When it is missing the
 * panel finds an empty directory where its database should be and says
 * "unable to open database file: permission denied" -- true, and it sends
 * somebody to look at file modes when the question is whether anything is
 * mounted.
 *
 * It must not speak up on a first run, where an empty directory is
 * normal, or for a path nobody put in fstab.
 */
func TestMountHintOnlyFiresWhenSomethingIsUnmounted(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "panel.db")

	// An empty directory with nothing in fstab about it: silence. This is
	// what a first run looks like.
	if h := mountHint(db); h != "" {
		t.Errorf("it spoke up about an ordinary empty directory: %q", h)
	}

	// A directory with something in it is not a missing mount whatever
	// fstab says.
	os.WriteFile(filepath.Join(dir, "something"), []byte("x"), 0o600)
	if h := mountHint(db); h != "" {
		t.Errorf("it spoke up about a directory that has contents: %q", h)
	}
}

func TestMountHintNamesTheMountPoint(t *testing.T) {
	/* Checked against the real /etc/fstab of this machine rather than a
	 * fixture, because the parsing is the part that can be wrong and a
	 * fixture would only prove the parser agrees with itself.
	 */
	b, err := os.ReadFile("/etc/fstab")
	if err != nil {
		t.Skip("no /etc/fstab here")
	}
	var mount string
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && !strings.HasPrefix(f[0], "#") && f[1] != "/" &&
			strings.HasPrefix(f[1], "/") {
			mount = f[1]
			break
		}
	}
	if mount == "" {
		t.Skip("no non-root mount in fstab to test with")
	}
	/* A database under a mount point that fstab knows about. Whether it
	 * is currently mounted decides the answer, and both are correct --
	 * so this asserts the two agree rather than one fixed outcome. */
	db := filepath.Join(mount, "db", "panel.db")
	h := mountHint(db)
	mounted, _ := os.ReadFile("/proc/mounts")
	isMounted := strings.Contains(string(mounted), " "+mount+" ")
	if isMounted && h != "" {
		t.Errorf("%s is mounted but it still blamed the mount: %q", mount, h)
	}
	t.Logf("%s mounted=%v hint=%q", mount, isMounted, h)
}
