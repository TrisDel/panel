// Package testns runs a package's tests where they cannot change the machine
// running them (1.145.7; HANDOVER, open item 7).
//
// The broker's firewall tests load rulesets with the real nft(8), delete
// tables named "filter" and "nat", and switch IPv4 forwarding; podman's run
// containers whose network does the same. Run as root on a development
// machine, that was the machine's own firewall -- and on one using those
// table names, deleted it. So:
//
//	func TestMain(m *testing.M) { testns.Main(m) }
//
// re-runs the test binary through netns.sh -- the script `make smoke` uses
// too -- in a network namespace of its own and a mount namespace hiding
// /etc/sysctl.d. Where that cannot be made, the tests run as they are, and
// scripts/leaves-nothing.sh, around `go test ./...`, says what they left.
package testns

import (
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Env is set inside: the tests are in their own namespaces.
const Env = "PANEL_TESTNS"

//go:embed netns.sh
var script []byte

// Inside says whether the tests are in a namespace of their own.
func Inside() bool { return os.Getenv(Env) == "1" }

// Main runs m in namespaces of its own where it can, else as it is.
func Main(m *testing.M) {
	if Inside() || os.Geteuid() != 0 {
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("", "testns")
	if err != nil {
		os.Exit(m.Run())
	}
	sh := filepath.Join(dir, "netns.sh")
	if err := os.WriteFile(sh, script, 0o700); err != nil {
		os.RemoveAll(dir)
		os.Exit(m.Run())
	}
	cmd := exec.Command("sh", append([]string{sh, os.Args[0]}, os.Args[1:]...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = cmd.Run()
	os.RemoveAll(dir)
	if ee, ok := err.(*exec.ExitError); ok {
		if ee.ExitCode() == 125 {
			fmt.Fprintln(os.Stderr, "testns: running here")
			os.Exit(m.Run())
		}
		os.Exit(ee.ExitCode())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "testns:", err)
		os.Exit(1)
	}
	os.Exit(0)
}
