//go:build linux

package httpx

import "syscall"

// tcpUserTimeout is Linux's TCP_USER_TIMEOUT (linux/tcp.h), which package syscall does not name.
const tcpUserTimeout = 18

func setUserTimeout(fd uintptr, ms int) {
	_ = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, tcpUserTimeout, ms)
}

func userTimeout(fd uintptr) (int, error) {
	return syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, tcpUserTimeout)
}
