// Package sandbox is where a process restricts itself.
//
// # WHAT THIS DOES AND DOES NOT DO
//
// On Linux it restricts **which paths a process may touch**, using
// Landlock, and sets no_new_privs so neither the process nor any child can
// gain privilege through a setuid binary. It is **not a syscall filter**.
// A compromised daemon still cannot read files outside its granted paths,
// and still can open sockets.
//
// That asymmetry is deliberate and is stated here, in README.md and in the
// startup log rather than left for somebody to discover.
//
// # WHY UNVEIL AND NOT PLEDGE
//
// The API was OpenBSD's, where pledge(2) and unveil(2) are complementary:
// one limits what a process may do, the other what it may reach. Landlock
// is a genuine counterpart to unveil -- self-applied, inherited,
// irreversible, path-scoped.
//
// There is no counterpart to pledge. seccomp-bpf filters individual
// syscalls, and Go's runtime makes syscalls on its own schedule for
// garbage collection and scheduling; a filter that is wrong kills the
// process with SIGSYS at an arbitrary later moment, in a call the program
// did not make itself. A Pledge() implemented over seccomp would be
// guesswork wearing a familiar name, so Pledge is gone rather than
// reimplemented -- a function that reads as protection and provides none
// is worse than an absent one.
//
// What covers part of pledge's ground on Linux is capability dropping:
// a root daemon that keeps only CAP_NET_ADMIN can no longer load a kernel
// module or read arbitrary files. See DropTo in caps_linux.go.
package sandbox

import "time"

// Supported reports whether this build can actually restrict itself.
func Supported() bool { return supported }

// PreloadTimezone forces Go to read the timezone database now.
//
// It is loaded lazily on first use, and under unveil the first use is often
// after /usr/share/zoneinfo has been shut away. The failure is silent: the
// process quietly decides it is in UTC, and every local time it computes is
// wrong by the offset. Call this before applying the sandbox.
func PreloadTimezone() string {
	name, _ := time.Now().Local().Zone()
	return name
}

// Unveil exposes path with the given permissions ("r", "rw", "rwc", "x", ...).
func Unveil(path, perms string) error { return unveil(path, perms) }

// UnveilBlock drops the ability to add further unveil entries.
func UnveilBlock() error { return unveilBlock() }
