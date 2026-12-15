//go:build linux

package installer

import (
	"net"
	"syscall"
)

// peerCred is the pid and uid the kernel gives for the far end.
func peerCred(c *net.UnixConn) (int32, uint32, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, 0, err
	}
	var cred *syscall.Ucred
	var inner error
	if err := raw.Control(func(fd uintptr) {
		cred, inner = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return 0, 0, err
	}
	if inner != nil {
		return 0, 0, inner
	}
	return cred.Pid, cred.Uid, nil
}
