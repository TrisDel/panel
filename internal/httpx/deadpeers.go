package httpx

import (
	"net"
	"time"
)

/* DeadPeers wraps a listener so that each TCP connection it accepts is
 * closed by the kernel once data sent on it has gone unacknowledged for
 * longer than d (1.188.1).
 *
 * A phone that leaves the Wi-Fi with the panel open does not close its
 * connection; it simply stops answering. Home's event stream goes on
 * writing to it, the kernel goes on taking the writes into its send buffer
 * -- at a kilobyte a second that takes tens of minutes to fill -- and
 * retransmits what is unacknowledged until it gives up, about fifteen
 * minutes on Linux. All that time the stream's goroutine, its queue of
 * events and its TLS buffers are held, and Home's cards go on being asked
 * of the modules for a page nobody is looking at. A write deadline cannot
 * see it: no write blocks until the buffer is full. TCP_USER_TIMEOUT is the
 * kernel's own answer: unacknowledged for d, the connection is ended, the
 * server's read on it fails, and the request's context ends with it.
 *
 * Not a limit on slow clients: a connection that is acknowledging, however
 * slowly, is never cut. */
func DeadPeers(ln net.Listener, d time.Duration) net.Listener {
	return deadPeers{Listener: ln, ms: int(d / time.Millisecond)}
}

type deadPeers struct {
	net.Listener
	ms int
}

func (l deadPeers) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return c, err
	}
	if tc, ok := c.(*net.TCPConn); ok {
		if rc, err := tc.SyscallConn(); err == nil {
			rc.Control(func(fd uintptr) { setUserTimeout(fd, l.ms) })
		}
	}
	return c, nil
}
