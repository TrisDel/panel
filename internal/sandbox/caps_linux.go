//go:build linux

package sandbox

import (
	"fmt"
	"syscall"
	"unsafe"
)

/* Dropping capabilities: the part of pledge's ground that Linux does
 * cover.
 *
 * Three of the panel's daemons run as root, and each needs root for
 * exactly one thing -- loading a ruleset, reading interface state,
 * signalling a resolver. Root holds about forty capabilities; a process
 * that keeps only the one it uses can no longer load a kernel module,
 * mount a filesystem, change any file's owner, or bypass file permissions
 * with CAP_DAC_OVERRIDE, even though it is still nominally root.
 *
 * This is closer in spirit to pledge than seccomp is: a short list of
 * named, coarse behaviours rather than three hundred syscalls. And it
 * fails the same way Landlock does -- at a syscall the panel made
 * deliberately, with EPERM -- rather than with a SIGSYS from inside the
 * runtime.
 *
 * # WHAT IT DOES NOT DO
 *
 * A process that keeps CAP_NET_ADMIN can still do everything
 * CAP_NET_ADMIN allows, which is a great deal of networking. The point is
 * not that the daemon becomes harmless; it is that a daemon compromised
 * through its own network code cannot then reach for the forty things it
 * never needed.
 */

// The capabilities the panel's daemons actually use.
const (
	// CAP_NET_ADMIN: nftables, interface configuration, wg-quick.
	CapNetAdmin = 12
	// CAP_NET_RAW: raw sockets. Not currently needed by anything here,
	// named because a ping or a DHCP client would want it.
	CapNetRaw = 13
	// CAP_KILL: signalling a process this daemon does not own -- dnsmasq,
	// for its statistics and to make it reread a blocklist.
	CapKill = 5
	// CAP_DAC_OVERRIDE: bypass file permission checks. Deliberately not in
	// any daemon's set: the broker writes root-owned files as root and
	// does not need to bypass anything to do it.
	CapDACOverride = 1
	/* CapDACReadSearch reads any file and searches any directory, and
	 * writes nothing: the master's, from 1.92.4. */
	CapDACReadSearch = 2
	// CAP_CHOWN, for the master setting ownership on sockets it hands to
	// module accounts.
	CapChown = 0
	// CAP_SETUID and CAP_SETGID, for the master dropping module daemons to
	// their own accounts.
	CapSetUID = 7
	CapSetGID = 6
	// CAP_SYS_PTRACE and CAP_SYS_ADMIN are named only to be excluded:
	// nothing here needs them and both are close to full root.
	CapSysPtrace = 19
	CapSysAdmin  = 21
)

// Linux capability header and data, for capset(2). Version 3.
const capVersion3 = 0x20080522

type capHeader struct {
	version uint32
	pid     int32
}

type capData struct {
	effective   uint32
	permitted   uint32
	inheritable uint32
}

/* DropTo reduces the process to the capabilities named and nothing else.
 *
 * Effective, permitted and inheritable are all set: keeping a capability
 * as permitted but not effective would let a compromised process raise it
 * again, which is most of the point of dropping it. Ambient follows
 * inheritable; see below.
 *
 * Returns nil for a process that has no capabilities to drop -- an
 * unprivileged daemon is already where this is trying to get to, and
 * failing there would stop panel-api from starting for no reason.
 */
func DropTo(caps ...int) error {
	var want uint32
	for _, c := range caps {
		if c >= 32 {
			/* Capabilities above 31 live in the second 32-bit word, which
			 * this does not handle. None of the panel's are up there, and
			 * silently ignoring one would be worse than refusing. */
			return fmt.Errorf("capability %d is outside the first word", c)
		}
		want |= 1 << uint(c)
	}

	hdr := capHeader{version: capVersion3, pid: 0}
	var cur [2]capData
	if _, _, errno := syscall.Syscall(syscall.SYS_CAPGET,
		uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&cur[0])), 0); errno != 0 {
		return fmt.Errorf("capget: %w", errno)
	}

	// Nothing held, nothing to drop. An unprivileged process is already
	// as restricted as this can make it.
	if cur[0].permitted == 0 && cur[1].permitted == 0 {
		return nil
	}

	/* Only what is already held. Asking for a capability the process does
	 * not have makes capset fail with EPERM, and a daemon listing one it
	 * turns out not to need should not fail to start over it. */
	var next [2]capData
	next[0].effective = cur[0].permitted & want
	next[0].permitted = cur[0].permitted & want
	/* Inheritable keeps only what is kept AND was inheritable already
	 * (1.147.0): a module daemon started in its own account with an
	 * ambient capability -- the net module's CAP_NET_ADMIN -- keeps it
	 * ambient, so the nft it runs has it too. Linux drops an ambient
	 * capability that stops being inheritable, so every other one goes. A
	 * process started as root has none inheritable, and gets none here. */
	next[0].inheritable = cur[0].inheritable & want
	// The second word is cleared entirely: nothing the panel uses is
	// there, so anything present is something to drop.
	next[1] = capData{}

	/* On every thread (1.92.3): capabilities are per thread, and a
	 * plain capset left all but the calling one holding everything the
	 * process started with. See landlock_linux.go. */
	if _, _, errno := syscall.AllThreadsSyscall(syscall.SYS_CAPSET,
		uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&next[0])), 0); errno != 0 {
		return allThreadsErr("capset", errno)
	}
	return nil
}

// Held reports the capabilities this process currently has, for logging
// and for a test to check that dropping did something.
func Held() (uint32, error) {
	hdr := capHeader{version: capVersion3, pid: 0}
	var cur [2]capData
	if _, _, errno := syscall.Syscall(syscall.SYS_CAPGET,
		uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&cur[0])), 0); errno != 0 {
		return 0, fmt.Errorf("capget: %w", errno)
	}
	return cur[0].permitted, nil
}
