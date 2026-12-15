//go:build linux

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

/* The sandbox is tested by applying it, which can only be done once per
 * process -- Landlock is irreversible by design, and a test that applied
 * it would restrict every test after it in the same binary.
 *
 * So the enforcement tests re-exec the test binary as a child. The child
 * applies the sandbox and reports what it could and could not reach; the
 * parent checks the answers. Slower than calling a function, and the only
 * way to test a thing whose whole purpose is to be permanent.
 */

func TestLandlockIsAvailableHere(t *testing.T) {
	if v := abi(); v == 0 {
		t.Skip("this kernel has no Landlock; the enforcement tests cannot run")
	} else {
		t.Logf("landlock abi %d", v)
	}
}

func TestPermsMapToRights(t *testing.T) {
	/* The panel's call sites and every Verb.Needs speak unveil's
	 * vocabulary -- "r", "rw", "rwc", "x" -- so the translation is where a
	 * mistake would quietly grant or deny the wrong thing.
	 */
	if permsToAccess("r", false)&accessFSReadFile == 0 {
		t.Error(`"r" does not grant reading a file`)
	}
	if permsToAccess("r", true)&accessFSReadDir == 0 {
		t.Error(`"r" on a directory does not grant listing it -- unveil's "r" does`)
	}
	if permsToAccess("r", false)&accessFSWriteFile != 0 {
		t.Error(`"r" grants writing`)
	}
	if permsToAccess("rw", false)&accessFSWriteFile == 0 {
		t.Error(`"rw" does not grant writing`)
	}
	/* "c" is create-and-delete, which is several rights: a caller that
	 * said "c" on a state directory writes a temporary file, renames it
	 * and removes the old one. */
	c := permsToAccess("rwc", true)
	for name, bit := range map[string]uint64{
		"make a file":   accessFSMakeReg,
		"remove a file": accessFSRemoveFile,
		"rename":        accessFSRefer,
	} {
		if c&bit == 0 {
			t.Errorf(`"rwc" does not grant %s`, name)
		}
	}
	if permsToAccess("x", false)&accessFSExecute == 0 {
		t.Error(`"x" does not grant execution`)
	}
}

func TestHandledAccessGrowsWithTheABI(t *testing.T) {
	/* A right the running kernel does not know makes the whole call fail
	 * with EINVAL, so the set has to be gated by version -- and a right
	 * left out of the handled set is one the ruleset does not restrict at
	 * all, so it cannot simply be trimmed to the oldest ABI.
	 */
	if handledAccess(1)&accessFSRefer != 0 {
		t.Error("ABI 1 does not know Refer and naming it fails the whole ruleset")
	}
	if handledAccess(2)&accessFSRefer == 0 {
		t.Error("ABI 2 knows Refer and leaving it out would not restrict renames")
	}
	if handledAccess(3)&accessFSTruncate == 0 {
		t.Error("ABI 3 knows Truncate")
	}
	if handledAccess(4)&accessFSIoctlDev != 0 {
		t.Error("IoctlDev is ABI 5, not 4")
	}
}

// TestEnforcement runs in a child so the sandbox it applies dies with it.
func TestEnforcement(t *testing.T) {
	if abi() == 0 {
		t.Skip("no Landlock in this kernel")
	}
	if os.Getenv("PANEL_SANDBOX_CHILD") == "1" {
		enforcementChild()
		return
	}

	dir := t.TempDir()
	allowed := filepath.Join(dir, "allowed")
	denied := filepath.Join(dir, "denied")
	os.MkdirAll(allowed, 0o755)
	os.MkdirAll(denied, 0o755)
	os.WriteFile(filepath.Join(allowed, "f"), []byte("yes\n"), 0o600)
	os.WriteFile(filepath.Join(denied, "f"), []byte("no\n"), 0o600)

	cmd := exec.Command(os.Args[0], "-test.run=TestEnforcement", "-test.v")
	cmd.Env = append(os.Environ(),
		"PANEL_SANDBOX_CHILD=1",
		"PANEL_SANDBOX_ALLOWED="+allowed,
		"PANEL_SANDBOX_DENIED="+denied)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the child failed: %v\n%s", err, out)
	}
	got := string(out)

	for _, want := range []string{
		"granted:readable",
		"granted:writable",
		"ungranted:refused",
		"shadow:refused",
	} {
		if !contains(got, want) {
			t.Errorf("the sandbox did not report %q:\n%s", want, got)
		}
	}
}

func enforcementChild() {
	allowed := os.Getenv("PANEL_SANDBOX_ALLOWED")
	denied := os.Getenv("PANEL_SANDBOX_DENIED")

	if err := unveilLinux(allowed, "rwc"); err != nil {
		os.Stdout.WriteString("unveil-failed\n")
		return
	}
	if err := unveilBlockLinux(); err != nil {
		os.Stdout.WriteString("block-failed: " + err.Error() + "\n")
		return
	}

	if _, err := os.ReadFile(filepath.Join(allowed, "f")); err == nil {
		os.Stdout.WriteString("granted:readable\n")
	}
	if err := os.WriteFile(filepath.Join(allowed, "new"), []byte("x"), 0o600); err == nil {
		os.Stdout.WriteString("granted:writable\n")
	}
	/* The one that matters: a path never granted must be refused. If this
	 * line is missing from the output the sandbox did nothing at all. */
	if _, err := os.ReadFile(filepath.Join(denied, "f")); err != nil {
		os.Stdout.WriteString("ungranted:refused\n")
	}
	if _, err := os.ReadFile("/etc/shadow"); err != nil {
		os.Stdout.WriteString("shadow:refused\n")
	}
}

func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
