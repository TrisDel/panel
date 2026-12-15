//go:build linux

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

/* Like the Landlock tests, in a child: dropping capabilities is
 * irreversible within a process, so a test that dropped them would
 * restrict every test after it.
 */

func TestDropIsHarmlessWithoutPrivilege(t *testing.T) {
	/* An unprivileged daemon -- panel-api -- is already where this is
	 * trying to get to, and failing there would stop it starting for no
	 * reason. Only meaningful as a test when the test runs unprivileged;
	 * as root it is covered by the child below.
	 */
	held, err := Held()
	if err != nil {
		t.Skipf("capget unavailable: %v", err)
	}
	if held != 0 {
		t.Skip("running with capabilities; the unprivileged path is not exercised here")
	}
	if err := DropTo(CapNetAdmin); err != nil {
		t.Fatalf("dropping with nothing to drop should succeed: %v", err)
	}
}

func TestACapabilityOutsideTheFirstWordIsRefused(t *testing.T) {
	/* Capabilities above 31 live in a second word this does not handle.
	 * Silently ignoring one would leave a daemon believing it had dropped
	 * to something it had not.
	 */
	if err := DropTo(40); err == nil {
		t.Fatal("a capability outside the first word was accepted")
	}
}

func TestDroppingActuallyPrevents(t *testing.T) {
	/* The test that matters: not that a bitmask changed, but that the
	 * process can no longer do something it could do before.
	 *
	 * CAP_DAC_OVERRIDE is what lets root read a file it does not own with
	 * no permissions for anyone else. Dropping it has to take that away.
	 */
	if os.Geteuid() != 0 {
		t.Skip("not root; there are no capabilities to drop")
	}
	if os.Getenv("PANEL_CAPS_CHILD") == "1" {
		capsChild()
		return
	}

	dir := t.TempDir()
	secret := filepath.Join(dir, "private")
	if err := os.WriteFile(secret, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Owned by somebody else, so only DAC_OVERRIDE gets root in.
	if err := os.Chown(secret, 1000, 1000); err != nil {
		t.Skipf("cannot chown to another user here: %v", err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=TestDroppingActuallyPrevents", "-test.v")
	cmd.Env = append(os.Environ(), "PANEL_CAPS_CHILD=1", "PANEL_CAPS_FILE="+secret)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the child failed: %v\n%s", err, out)
	}
	got := string(out)
	if !contains(got, "before:readable") {
		t.Fatalf("root could not read the file even before dropping -- the test proves nothing:\n%s", got)
	}
	if !contains(got, "after:refused") {
		t.Errorf("dropping CAP_DAC_OVERRIDE did not prevent the read:\n%s", got)
	}
	if !contains(got, "kept:netadmin") {
		t.Errorf("the capability that was asked for was not kept:\n%s", got)
	}
}

func capsChild() {
	path := os.Getenv("PANEL_CAPS_FILE")
	if _, err := os.ReadFile(path); err == nil {
		os.Stdout.WriteString("before:readable\n")
	}
	if err := DropTo(CapNetAdmin); err != nil {
		os.Stdout.WriteString("drop-failed: " + err.Error() + "\n")
		return
	}
	if _, err := os.ReadFile(path); err != nil {
		os.Stdout.WriteString("after:refused\n")
	}
	if held, err := Held(); err == nil && held&(1<<CapNetAdmin) != 0 {
		os.Stdout.WriteString("kept:netadmin\n")
	}
	if held, err := Held(); err == nil && held&(1<<CapSysAdmin) == 0 {
		os.Stdout.WriteString("dropped:sysadmin\n")
	}
}

/* A daemon in its own account, handed CAP_NET_ADMIN and CAP_KILL ambient,
 * that keeps only CAP_NET_ADMIN: the one it keeps is still handed on to
 * what it runs, and the other is gone from both (1.147.0, decision 226:
 * the net module runs nft). As "nobody", from a copy of this test binary
 * it can reach. */
func TestAKeptCapabilityIsHandedOnAndTheRestAreNot(t *testing.T) {
	if os.Getenv("PANEL_CAPS_CHILD") == "ambient" {
		if err := DropTo(CapNetAdmin); err != nil {
			os.Stdout.WriteString("drop-failed: " + err.Error() + "\n")
			return
		}
		b, _ := os.ReadFile("/proc/self/status")
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(l, "CapEff:") || strings.HasPrefix(l, "CapAmb:") || strings.HasPrefix(l, "CapInh:") {
				os.Stdout.WriteString("self " + l + "\n")
			}
		}
		out, _ := exec.Command("/bin/sh", "-c", "grep ^CapEff /proc/self/status").Output()
		os.Stdout.WriteString("child " + string(out))
		return
	}
	if os.Geteuid() != 0 {
		t.Skip("not root")
	}
	setpriv, err := exec.LookPath("setpriv")
	if err != nil {
		t.Skip("no setpriv")
	}
	dir := t.TempDir()
	for d := dir; d != "/" && d != os.TempDir(); d = filepath.Dir(d) {
		os.Chmod(d, 0o755)
	}
	bin := filepath.Join(dir, "sandbox.test")
	b, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, b, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(setpriv, "--reuid=65534", "--regid=65534", "--clear-groups",
		"--inh-caps=+net_admin,+kill", "--ambient-caps=+net_admin,+kill",
		bin, "-test.run=^TestAKeptCapabilityIsHandedOnAndTheRestAreNot$")
	cmd.Env = append(os.Environ(), "PANEL_CAPS_CHILD=ambient")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, want := range []string{"self CapEff:\t0000000000001000", "self CapAmb:\t0000000000001000",
		"self CapInh:\t0000000000001000",
		"child CapEff:\t0000000000001000"} {
		if !strings.Contains(string(out), want+"\n") {
			t.Errorf("want %q in\n%s", want, out)
		}
	}
}
