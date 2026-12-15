//go:build !linux

package sandbox

// No sandbox on platforms other than Linux.
//
// The tree builds only for Linux today; this exists so that `go build` for
// anything else fails at the network code rather than here, and so the
// seam's shape does not depend on which platform is in front of it.

const supported = false

func unveil(string, string) error { return nil }
func unveilBlock() error          { return nil }

// Describe reports what the sandbox will do, which here is nothing.
func Describe() string { return "no sandbox on this platform" }

// Applied reports what is in force, which here is nothing.
func Applied() string { return "no sandbox on this platform" }

// ConfineAndReexec does nothing where there is no sandbox.
func ConfineAndReexec(...string) error { return nil }

// Confined is false where there is no sandbox.
func Confined() bool { return false }

// Available is false where there is no sandbox.
func Available() bool { return false }
