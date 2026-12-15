//go:build linux

package server

import (
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
)

/* peerIdentity returns who is on the far end of a unix socket: the uid,
 * and the executable that process is running.
 *
 * The uid alone does not distinguish the modules. All six run as root, so
 * one uid maps to every module id -- which is why the audit log has said
 * `"module":"sys,net,fw"` since the beginning, and why a compromised
 * firewall module could invoke a VPN verb.
 *
 * SO_PEERCRED carries the pid as well, and /proc/<pid>/exe is a symlink
 * the kernel maintains to the running binary. A process cannot change
 * what it points at; it can only exec something else, and then it *is*
 * that something else.
 *
 * # WHAT THIS DOES NOT SURVIVE
 *
 * A root process can exec another module's binary -- but it then becomes
 * that module, with that module's grants, which is the same outcome as
 * that module being compromised rather than a way around the boundary.
 *
 * A root process can also ptrace another and make it call verbs on its
 * behalf. **No in-process scheme survives that.** Separate accounts per
 * module are the real answer and this does not block them; it moves the
 * bar from "no boundary at all" to "must exec or ptrace", which is worth
 * having in the meantime and is stated rather than implied.
 */
func peerIdentity(c *net.UnixConn, readExe bool) (uid uint32, pid int32, exe string, err error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, 0, "", err
	}
	var (
		cred  *syscall.Ucred
		inner error
	)
	err = raw.Control(func(fd uintptr) {
		cred, inner = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	})
	if err != nil {
		return 0, 0, "", err
	}
	if inner != nil {
		return 0, 0, "", fmt.Errorf("peer credentials unavailable: %w", inner)
	}
	if !readExe {
		return cred.Uid, cred.Pid, "", nil
	}

	/* The binary, if it can be read.
	 *
	 * Not fatal when it cannot: /proc may not be mounted, the process may
	 * have exited between connecting and this call, and on a kernel
	 * without /proc the panel should still work. The caller decides what
	 * an unknown binary means -- and it refuses only where a binary was
	 * declared, so a machine that cannot answer the question behaves as
	 * it did before this existed.
	 */
	if link, lerr := os.Readlink(fmt.Sprintf("/proc/%d/exe", cred.Pid)); lerr == nil {
		exe = callerExe(link)
	}
	return cred.Uid, cred.Pid, exe, nil
}

/* callerExe is the path a caller was started from, as /proc gives it.
 *
 * Without the " (deleted)" the kernel appends when that file has since
 * been replaced (1.92.4). An upgrade installs new binaries a few seconds
 * before it restarts the panel, and in that window the running panel-api
 * reads as "/usr/local/sbin/panel-api (deleted)". The operator's Pi
 * refused it as an unknown binary, so the upgrade page's poll failed
 * right as the upgrade was being applied.
 *
 * Accepting it gives nothing away: the process is still the one started
 * from that path -- execve is the only thing that changes /proc/<pid>/exe
 * -- and only root can replace a file in /usr/local/sbin.
 */
func callerExe(link string) string {
	return strings.TrimSuffix(link, " (deleted)")
}

// peerUID returns the uid of the process on the far end of a unix socket.
func peerUID(c *net.UnixConn) (uint32, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	var (
		cred  *syscall.Ucred
		inner error
	)
	err = raw.Control(func(fd uintptr) {
		cred, inner = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	})
	if err != nil {
		return 0, err
	}
	if inner != nil {
		return 0, fmt.Errorf("peer credentials unavailable: %w", inner)
	}
	return cred.Uid, nil
}
