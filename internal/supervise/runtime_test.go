package supervise

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

/* Starting and stopping one child while the group runs (1.92.0) -- what
 * enabling and disabling a module does, without restarting the panel. */
func TestAChildCanBeStartedAndStoppedWhileTheGroupRuns(t *testing.T) {
	dir := t.TempDir()
	stay := filepath.Join(dir, "stay.sock")
	extra := filepath.Join(dir, "extra.sock")

	path, args, env := childCmd("serve")
	child := func(name, sock string) *Child {
		return &Child{
			Name: name, Path: path, Args: args, Env: env,
			Stdout: io.Discard, Stderr: io.Discard,
			Listeners: []*Listener{{Name: "sock", Net: "unix", Addr: sock, Mode: 0o660}},
		}
	}

	g := NewGroup(quietLogger())
	g.Add(child("stay", stay))
	if err := g.Open(); err != nil {
		t.Fatal(err)
	}
	stop := runGroup(t, g)
	dialUntil(t, stay, 5*time.Second)

	// Before Run has a context this is refused; once running it works.
	if err := g.Start(child("extra", extra)); err != nil {
		t.Fatalf("Start while running: %v", err)
	}
	first := dialUntil(t, extra, 5*time.Second)
	if !g.Has("extra") {
		t.Error("the started child is not listed")
	}
	if err := g.Start(child("extra", extra)); err == nil {
		t.Error("the same child was started twice")
	}

	if err := g.Stop("extra", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if g.Has("extra") {
		t.Error("a stopped child is still listed")
	}
	if _, err := os.Stat(extra); err == nil {
		t.Error("the stopped child's socket path is still there, reading as a daemon that does not answer")
	}
	if c, err := net.Dial("unix", extra); err == nil {
		c.Close()
		t.Error("something still answers on the stopped child's socket")
	}
	// Not restarted by its supervisor after being stopped.
	time.Sleep(MinBackoff + 500*time.Millisecond)
	if _, err := os.Stat(extra); err == nil {
		t.Error("the stopped child came back")
	}
	// The other child never noticed.
	dialUntil(t, stay, 2*time.Second)

	// And it can be started again, as a fresh process.
	if err := g.Start(child("extra", extra)); err != nil {
		t.Fatalf("starting again: %v", err)
	}
	second := dialUntil(t, extra, 5*time.Second)
	if pid := func(s string) string { return s[strings.Index(s, "pid="):] }; pid(first) == pid(second) {
		t.Errorf("started again, but the same process answered: %s", second)
	}

	stop()
	if err := g.Start(child("late", filepath.Join(dir, "late.sock"))); err == nil {
		t.Error("a child was started after shutdown")
	}
}

func TestStartBeforeRunIsRefused(t *testing.T) {
	g := NewGroup(quietLogger())
	path, args, env := childCmd("serve")
	err := g.Start(&Child{Name: "x", Path: path, Args: args, Env: env})
	if err == nil {
		t.Fatal("Start before Run was accepted")
	}
}
