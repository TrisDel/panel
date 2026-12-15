//go:build linux

package whois

import (
	"net"
	"os"
	"syscall"
	"testing"
)

func pair(t *testing.T) (*net.UnixConn, *net.UnixConn) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	conn := func(fd int) *net.UnixConn {
		f := os.NewFile(uintptr(fd), "p")
		c, err := net.FileConn(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		return c.(*net.UnixConn)
	}
	return conn(fds[0]), conn(fds[1])
}

/* The master names the daemons it started; any other pid is nobody; and
 * a line that is gone says so rather than answering. */
func TestTheMasterNamesItsDaemons(t *testing.T) {
	master, broker := pair(t)
	known := map[int32]string{100: "mod-net", 200: "api"}
	go ServeConn(master, func(pid int32) (string, bool) { n, ok := known[pid]; return n, ok })
	c := NewClient(broker)
	for pid, want := range map[int32]string{100: "mod-net", 200: "api", 999: "", 0: "", -1: ""} {
		if n, err := c.Who(pid); err != nil || n != want {
			t.Errorf("%d: %q %v", pid, n, err)
		}
	}
	master.Close()
	if _, err := c.Who(100); err != ErrUnreachable {
		t.Errorf("a line that is gone: %v", err)
	}
}
