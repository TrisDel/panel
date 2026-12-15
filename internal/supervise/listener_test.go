package supervise

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// A master on its way out must not delete the socket its replacement is
// serving on.
//
// "rcctl restart" signals the old master and starts the new one without waiting
// for the old to exit, so both exist for a moment. Close() used to remove the
// socket path, which meant the dying process unlinked the path the live one
// had just bound. What that leaves is every process up and listening with every
// socket path missing -- the panel reporting "broker unreachable: no such file
// or directory" about a broker running perfectly well, nothing in any log, and
// a second restart curing it.
//
// The overlap is made deterministic here rather than raced: two listeners on
// one path, closed in the order the restart produces.
func TestClosingDoesNotRemoveASocketAnotherProcessIsServing(t *testing.T) {
	dir := t.TempDir()
	addr := filepath.Join(dir, "broker.sock")

	old := &Listener{Name: "broker", Net: "unix", Addr: addr}
	if err := old.Open(); err != nil {
		t.Fatalf("first listener: %v", err)
	}

	// The replacement binds the same path. Open() removes the stale socket
	// and makes its own, which is what a restart does.
	fresh := &Listener{Name: "broker", Net: "unix", Addr: addr}
	if err := fresh.Open(); err != nil {
		t.Fatalf("replacement listener: %v", err)
	}
	defer fresh.Close()

	// And now the old one finishes exiting.
	old.Close()

	if _, err := os.Stat(addr); err != nil {
		t.Fatalf("the replacement's socket was removed by the process it replaced: %v", err)
	}

	// And it still answers, so the path is not merely a leftover file.
	c, err := net.Dial("unix", addr)
	if err != nil {
		t.Fatalf("nothing is listening on the path that survived: %v", err)
	}
	c.Close()
}

// A stale socket from an unclean shutdown must not stop the next start, which
// is what made removing on close look necessary.
func TestAStaleSocketDoesNotBlockTheNextStart(t *testing.T) {
	dir := t.TempDir()
	addr := filepath.Join(dir, "broker.sock")

	first := &Listener{Name: "broker", Net: "unix", Addr: addr}
	if err := first.Open(); err != nil {
		t.Fatal(err)
	}
	first.Close()

	// The path is deliberately still there.
	if _, err := os.Stat(addr); err != nil {
		t.Fatalf("the socket should be left behind: %v", err)
	}

	second := &Listener{Name: "broker", Net: "unix", Addr: addr}
	if err := second.Open(); err != nil {
		t.Fatalf("a leftover socket blocked the next start: %v", err)
	}
	defer second.Close()

	c, err := net.Dial("unix", addr)
	if err != nil {
		t.Fatalf("the new listener is not answering: %v", err)
	}
	c.Close()
}
