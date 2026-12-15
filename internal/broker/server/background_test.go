package server

import (
	"sync"
	"testing"
	"time"
)

/* quietAtEnd has a test, once it ends, stop the windows of the commit
 * managers it made and wait for the work it handed to goroutines
 * (1.138.1) -- before its directories go: it asks for one itself first,
 * so the removal is registered before this and runs after it. Called by
 * the fixtures; once per test. */
var quietFor sync.Map

func quietAtEnd(t testing.TB) {
	t.Helper()
	if _, dup := quietFor.LoadOrStore(t, true); dup {
		return
	}
	t.TempDir()
	managersMade.mu.Lock()
	from := len(managersMade.list)
	managersMade.mu.Unlock()
	t.Cleanup(func() {
		quietFor.Delete(t)
		halt := func() {
			managersMade.mu.Lock()
			made := append([]*CommitManager(nil), managersMade.list[min(from, len(managersMade.list)):]...)
			managersMade.mu.Unlock()
			for _, m := range made {
				m.halt()
			}
		}
		halt()
		if !waitBackground(15 * time.Second) {
			t.Errorf("work handed to the background was still running 15 s after the test")
		}
		halt()
	})
}

func init() {
	onNewManager = func(m *CommitManager) {
		managersMade.mu.Lock()
		managersMade.list = append(managersMade.list, m)
		managersMade.mu.Unlock()
	}
}

// The counter goes up and down with the work, and the wait follows it.
func TestBackgroundWorkIsWaitedFor(t *testing.T) {
	release := make(chan struct{})
	done := false
	goBackground(func() { <-release; time.Sleep(20 * time.Millisecond); done = true })
	if waitBackground(50 * time.Millisecond) {
		t.Fatal("waited for nothing while work ran")
	}
	close(release)
	if !waitBackground(2*time.Second) || !done {
		t.Fatal("the wait returned before the work ended")
	}
}

// A manager halted keeps its change pending and never puts the file back by itself.
func TestAHaltedWindowDoesNotFire(t *testing.T) {
	m, _ := newManager(t, &fakePfctl{})
	if _, err := m.Commit("new", 50*time.Millisecond, "tester", "a change"); err != nil {
		t.Fatal(err)
	}
	m.halt()
	time.Sleep(150 * time.Millisecond)
	if m.Pending() == nil {
		t.Error("the window ran out after the manager was halted")
	}
}
