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
	"syscall"
	"testing"
	"unsafe"
)

/* EVERY THREAD, not the one that asked (1.92.3).
 *
 * landlock_restrict_self, capset and PR_SET_NO_NEW_PRIVS each act on the
 * calling thread. The sandbox issued them with syscall.Syscall, and a Go
 * program runs its goroutines on many threads -- so for three years of
 * releases the startup line "sandbox: applied" was true of one thread per
 * daemon. Measured at 1.92.0: 1 of 50 threads confined.
 *
 * The tests above passed throughout, because each checked from the thread
 * that had just applied it. This one applies the sandbox and then asks
 * from as many distinct threads as it can make, and fails on any that
 * escaped. It counts the threads it used and fails on too few, so it
 * cannot pass by asking from one.
 */
func TestTheSandboxHoldsOnEveryThread(t *testing.T) {
	if abi() == 0 {
		t.Skip("no Landlock in this kernel")
	}
	if os.Getenv("PANEL_THREADS_CHILD") == "1" {
		threadsChild()
		return
	}
	dir := t.TempDir()
	allowed := filepath.Join(dir, "allowed")
	denied := filepath.Join(dir, "denied")
	os.MkdirAll(allowed, 0o755)
	os.MkdirAll(denied, 0o755)
	os.WriteFile(filepath.Join(denied, "f"), []byte("no\n"), 0o644)

	cmd := exec.Command(os.Args[0], "-test.run=TestTheSandboxHoldsOnEveryThread", "-test.v")
	cmd.Env = append(os.Environ(), "PANEL_THREADS_CHILD=1",
		"PANEL_THREADS_ALLOWED="+allowed, "PANEL_THREADS_DENIED="+denied)
	out, err := cmd.CombinedOutput()
	got := string(out)
	if err != nil && !strings.Contains(got, "threads=") {
		t.Fatalf("the child failed: %v\n%s", err, got)
	}
	var threads, escapedFS, escapedNNP, escapedCaps int
	for _, l := range strings.Split(got, "\n") {
		if strings.HasPrefix(l, "threads=") {
			fmt.Sscanf(l, "threads=%d fs=%d nnp=%d caps=%d",
				&threads, &escapedFS, &escapedNNP, &escapedCaps)
		}
	}
	if threads < 8 {
		t.Fatalf("only %d distinct threads were tried; nothing was shown\n%s", threads, got)
	}
	if escapedFS > 0 {
		t.Errorf("%d of %d threads could read a path the sandbox never granted", escapedFS, threads)
	}
	if escapedNNP > 0 {
		t.Errorf("%d of %d threads do not have no_new_privs", escapedNNP, threads)
	}
	if escapedCaps > 0 {
		t.Errorf("%d of %d threads kept capabilities that were dropped", escapedCaps, threads)
	}
}

func threadsChild() {
	allowed := os.Getenv("PANEL_THREADS_ALLOWED")

	// Threads exist before the sandbox, as they do in a daemon that has
	// been running a while: park some, locked, so they are not reused.
	const early = 16
	release := make(chan struct{})
	var parked sync.WaitGroup
	for i := 0; i < early; i++ {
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

	unveil(allowed, "rwc")
	if err := unveilBlock(); err != nil {
		fmt.Println("block-failed:", err)
		os.Exit(1)
	}
	if err := DropTo(); err != nil {
		fmt.Println("drop-failed:", err)
		os.Exit(1)
	}
	threadsProbe()
}

// threadsProbe asks from 64 distinct threads and prints what escaped.
func threadsProbe() {
	denied := os.Getenv("PANEL_THREADS_DENIED")
	var mu sync.Mutex
	seen := map[int]bool{}
	fs, nnp, caps := 0, 0, 0
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runtime.LockOSThread() // never unlocked: the thread dies with it, so each is distinct
			tid := syscall.Gettid()
			_, readErr := os.ReadFile(filepath.Join(denied, "f"))
			n, _, _ := syscall.RawSyscall(syscall.SYS_PRCTL, 39 /* PR_GET_NO_NEW_PRIVS */, 0, 0)
			hdr := capHeader{version: capVersion3}
			var cur [2]capData
			syscall.RawSyscall(syscall.SYS_CAPGET, uintptr(unsafe.Pointer(&hdr)),
				uintptr(unsafe.Pointer(&cur[0])), 0)
			mu.Lock()
			defer mu.Unlock()
			if seen[tid] {
				return
			}
			seen[tid] = true
			if readErr == nil {
				fs++
			}
			if n != 1 {
				nnp++
			}
			if cur[0].permitted != 0 || cur[0].effective != 0 {
				caps++
			}
		}()
	}
	wg.Wait()
	fmt.Printf("threads=%d fs=%d nnp=%d caps=%d\n", len(seen), fs, nnp, caps)
}

/* The same property for a binary that cannot use AllThreadsSyscall:
 * panel-api links cgo for SQLite, so it confines one thread and execs
 * itself (ConfineAndReexec). The image that starts must be confined on
 * every thread it ever makes, and still reach what was granted. */
func TestAReexecConfinesEveryThread(t *testing.T) {
	if abi() == 0 {
		t.Skip("no Landlock in this kernel")
	}
	if Confined() {
		// The restarted image: confined from its first instruction.
		if os.WriteFile(filepath.Join(os.Getenv("PANEL_THREADS_ALLOWED"), "w"), []byte("x"), 0o600) != nil {
			fmt.Println("granted-path-refused")
		}
		threadsProbe()
		return
	}

	switch os.Getenv("PANEL_REEXEC_CHILD") {
	case "1":
		// Before: many threads exist, as in a real daemon at start.
		for i := 0; i < 16; i++ {
			go func() { runtime.LockOSThread(); select {} }()
		}
		unveil(os.Getenv("PANEL_THREADS_ALLOWED"), "rwc")
		err := ConfineAndReexec()
		fmt.Println("reexec-returned:", err) // only reached on failure
		os.Exit(1)
	}
	dir := t.TempDir()
	allowed := filepath.Join(dir, "allowed")
	denied := filepath.Join(dir, "denied")
	os.MkdirAll(allowed, 0o755)
	os.MkdirAll(denied, 0o755)
	os.WriteFile(filepath.Join(denied, "f"), []byte("no\n"), 0o644)
	cmd := exec.Command(os.Args[0], "-test.run=TestAReexecConfinesEveryThread", "-test.v")
	cmd.Env = append(os.Environ(), "PANEL_REEXEC_CHILD=1",
		"PANEL_THREADS_ALLOWED="+allowed, "PANEL_THREADS_DENIED="+denied)
	out, _ := cmd.CombinedOutput()
	got := string(out)
	if strings.Contains(got, "granted-path-refused") {
		t.Errorf("a granted path was refused after the re-exec\n%s", got)
	}
	var threads, fs, nnp, caps int
	for _, l := range strings.Split(got, "\n") {
		if strings.HasPrefix(l, "threads=") {
			fmt.Sscanf(l, "threads=%d fs=%d nnp=%d caps=%d", &threads, &fs, &nnp, &caps)
		}
	}
	if threads < 8 {
		t.Fatalf("the restarted image tried %d threads; nothing was shown\n%s", threads, got)
	}
	if fs > 0 || nnp > 0 {
		t.Errorf("after the re-exec, %d of %d threads read an ungranted path and %d lack no_new_privs",
			fs, threads, nnp)
	}
}
