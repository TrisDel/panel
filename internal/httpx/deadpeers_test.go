package httpx

import (
	"net"
	"runtime"
	"testing"
	"time"
)

/* A connection the wrapped listener accepts carries TCP_USER_TIMEOUT, so
 * the kernel ends it when what it was sent goes unacknowledged (1.188.1). */
func TestAcceptedConnectionsEndWhenThePeerIsGone(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("TCP_USER_TIMEOUT is Linux's")
	}
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback here: %v", err)
	}
	ln := DeadPeers(raw, 45*time.Second)
	defer ln.Close()
	go func() {
		if c, err := net.Dial("tcp", raw.Addr().String()); err == nil {
			time.Sleep(time.Second)
			c.Close()
		}
	}()
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	rc, err := c.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var got int
	var gerr error
	rc.Control(func(fd uintptr) { got, gerr = userTimeout(fd) })
	if gerr != nil || got != 45000 {
		t.Errorf("TCP_USER_TIMEOUT on the accepted connection: %d ms (%v), want 45000", got, gerr)
	}
}
