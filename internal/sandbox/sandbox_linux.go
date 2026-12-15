//go:build linux

package sandbox

/* On Linux the sandbox is Landlock: paths, and nothing else.
 *
 * Supported() answers whether this build *can* restrict itself, which is a
 * question about the binary rather than the kernel it happens to be
 * running on -- a Linux build always can, and Describe() says whether the
 * kernel in front of it actually offers Landlock.
 *
 * That split matters for the startup line. "Running unsandboxed" on a
 * machine whose kernel has no Landlock is true and worth saying; the same
 * words on a machine that does have it would be a lie.
 */

const supported = true

func unveil(path, perms string) error { return unveilLinux(path, perms) }
func unveilBlock() error              { return unveilBlockLinux() }

// Describe reports what the sandbox will do, before it is applied.
func Describe() string { return describe() }

// Applied reports what the kernel says is in force, after it is applied.
// Separate from Describe on purpose: a line printed from intent reports
// success whether or not anything happened.
func Applied() string { return applied() }
