package server

import (
	"sync"
	"sync/atomic"
	"time"
)

/* Work the broker hands to a goroutine once a change is settled
 * (1.138.1): a Router switch's own settling, the base firewall rendered
 * again after a firewall change, the gate told after a tunnel change.
 *
 * Counted, so a test can wait until nothing it started is still running
 * (quietAtEnd): the router's tests failed now and then under the whole
 * package's load, because that work was still writing into a test's
 * directory as it was taken away, or the next step of the test met "the
 * last Router switch is still being settled". The broker itself never
 * waits on it. */
var backgroundRunning atomic.Int64

// goBackground runs fn in its own goroutine, counted.
func goBackground(fn func()) {
	backgroundRunning.Add(1)
	go func() {
		defer backgroundRunning.Add(-1)
		fn()
	}()
}

// waitBackground waits until no counted work runs; false if it still does after d.
func waitBackground(d time.Duration) bool {
	for deadline := time.Now().Add(d); ; time.Sleep(5 * time.Millisecond) {
		if backgroundRunning.Load() == 0 {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
	}
}

/* The commit managers made, for tests (quietAtEnd): one whose window is
 * still open when its test ends would otherwise put its file back a minute
 * later, in the middle of some other test, into a directory that is gone,
 * and say so on the settlements another test is reading. Nil in the
 * broker. */
var onNewManager func(*CommitManager)

var managersMade struct {
	mu   sync.Mutex
	list []*CommitManager
}

// halt stops the manager's window timer: its pending change is left as it is. Tests'.
func (m *CommitManager) halt() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
}
