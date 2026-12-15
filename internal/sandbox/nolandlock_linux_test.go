//go:build linux

package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

/* A kernel with no Landlock (1.92.4).
 *
 * The operator's Pi runs a Raspberry Pi kernel built without it. Until
 * 1.92.4 the sandbox returned early there without setting no_new_privs,
 * and the startup line said "landlock abi 0, 13 paths" -- thirteen paths
 * that nothing confined. This runs as a child with the ABI forced to 0,
 * so it holds on a kernel that does have Landlock, and asks: is
 * no_new_privs on every thread, and does the line say no path is confined?
 */
func TestWithoutLandlockNoNewPrivsStillHoldsOnEveryThread(t *testing.T) {
	if os.Getenv("PANEL_NOLANDLOCK_CHILD") == "1" {
		noLandlockChild()
		return
	}
	dir := t.TempDir()
	denied := filepath.Join(dir, "denied")
	os.MkdirAll(denied, 0o755)
	os.WriteFile(filepath.Join(denied, "f"), []byte("readable\n"), 0o644)

	cmd := exec.Command(os.Args[0], "-test.run=TestWithoutLandlockNoNewPrivsStillHoldsOnEveryThread", "-test.v")
	cmd.Env = append(os.Environ(), "PANEL_NOLANDLOCK_CHILD=1",
		"PANEL_THREADS_ALLOWED="+filepath.Join(dir, "allowed"), "PANEL_THREADS_DENIED="+denied)
	out, err := cmd.CombinedOutput()
	got := string(out)
	if err != nil && !strings.Contains(got, "threads=") {
		t.Fatalf("the child failed: %v\n%s", err, got)
	}
	var threads, fs, nnp, caps int
	var report string
	for _, l := range strings.Split(got, "\n") {
		if strings.HasPrefix(l, "threads=") {
			fmt.Sscanf(l, "threads=%d fs=%d nnp=%d caps=%d", &threads, &fs, &nnp, &caps)
		}
		if strings.HasPrefix(l, "report: ") {
			report = strings.TrimPrefix(l, "report: ")
		}
	}
	if threads < 8 {
		t.Fatalf("only %d distinct threads were tried\n%s", threads, got)
	}
	if nnp > 0 {
		t.Errorf("without Landlock, %d of %d threads lack no_new_privs", nnp, threads)
	}
	if fs == 0 {
		t.Errorf("no thread could read an ungranted path, so the ABI was not forced to 0\n%s", got)
	}
	if !strings.HasPrefix(report, "no landlock in this kernel, so no paths are confined") {
		t.Errorf("the startup line reads %q; it must say no path is confined", report)
	}
}

func noLandlockChild() {
	landlockABI = func() int { return 0 }
	release := make(chan struct{})
	var parked sync.WaitGroup
	for i := 0; i < 16; i++ {
		parked.Add(1)
		go func() {
			runtime.LockOSThread()
			parked.Done()
			<-release
			runtime.UnlockOSThread()
		}()
	}
	parked.Wait()
	close(release)

	unveil(os.Getenv("PANEL_THREADS_ALLOWED"), "rwc")
	if err := unveilBlock(); err != nil {
		fmt.Println("block-failed:", err)
		os.Exit(1)
	}
	fmt.Println("report: " + applied())
	threadsProbe()
}

/* A process that never applied the sandbox says so, whatever the kernel
 * (1.92.4): the master's line on the Pi blamed the kernel. */
func TestAnUnconfinedProcessSaysSoRatherThanBlameTheKernel(t *testing.T) {
	if os.Getenv("PANEL_UNCONFINED_CHILD") == "1" {
		landlockABI = func() int { return 0 }
		fmt.Println("report: " + applied())
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=TestAnUnconfinedProcessSaysSoRatherThanBlameTheKernel", "-test.v")
	cmd.Env = append(os.Environ(), "PANEL_UNCONFINED_CHILD=1")
	out, _ := cmd.CombinedOutput()
	var report string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(l, "report: ") {
			report = strings.TrimPrefix(l, "report: ")
		}
	}
	if !strings.HasPrefix(report, "not confined;") {
		t.Errorf("an unconfined process reports %q", report)
	}
}
