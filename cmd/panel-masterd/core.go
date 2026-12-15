package main

import "syscall"

// forbidCoreDumps stops the panel writing its memory to disk when something
// kills it.
//
// A dump of panel-brokerd holds ruleset contents and audit records; one of
// panel-api holds session tokens. Both are large -- the crash that prompted
// this wrote seventy megabytes to a root filesystem with four hundred to spare.
// Debugging value does not outweigh that on a machine doing a job, so it is off
// unless allow_core_dumps says otherwise.
//
// The limit is inherited across fork and exec, so setting it here covers every
// child the supervisor starts.
func forbidCoreDumps() error {
	return syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{Cur: 0, Max: 0})
}
