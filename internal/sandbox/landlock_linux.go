//go:build linux

package sandbox

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

/* Landlock: the Linux counterpart to unveil(2).
 *
 * # WHAT IT IS AND IS NOT
 *
 * Landlock restricts which filesystem paths a process may touch. It is
 * applied by the process to itself, needs no privilege, is inherited by
 * children, and cannot be widened afterwards -- all of which match unveil.
 *
 * Two differences worth knowing rather than glossing:
 *
 *   - unveil hides a path that was not granted: it returns ENOENT, so a
 *     compromised process cannot even tell the file exists. Landlock
 *     returns EACCES, which says "there is something here you may not
 *     have". Weaker, and not something this code can change.
 *
 *   - unveil covers paths only, and so does this. It is not a syscall
 *     filter and the panel does not pretend otherwise -- see the note on
 *     pledge in sandbox.go and the section in README.md.
 *
 * # WHY THE SYSCALLS ARE CALLED DIRECTLY
 *
 * There is no wrapper in the standard library and the panel has no
 * dependencies. The three syscalls are stable and documented, and the
 * structures below are fixed by the kernel ABI rather than by any header
 * that could change under us.
 */

const (
	sysLandlockCreateRuleset = 444
	sysLandlockAddRule       = 445
	sysLandlockRestrictSelf  = 446
)

// Access rights, from include/uapi/linux/landlock.h. ABI 1 unless noted.
const (
	accessFSExecute    = 1 << 0
	accessFSWriteFile  = 1 << 1
	accessFSReadFile   = 1 << 2
	accessFSReadDir    = 1 << 3
	accessFSRemoveDir  = 1 << 4
	accessFSRemoveFile = 1 << 5
	accessFSMakeChar   = 1 << 6
	accessFSMakeDir    = 1 << 7
	accessFSMakeReg    = 1 << 8
	accessFSMakeSock   = 1 << 9
	accessFSMakeFifo   = 1 << 10
	accessFSMakeBlock  = 1 << 11
	accessFSMakeSym    = 1 << 12
	accessFSRefer      = 1 << 13 // ABI 2
	accessFSTruncate   = 1 << 14 // ABI 3
	accessFSIoctlDev   = 1 << 15 // ABI 5
)

// rulesetAttr is struct landlock_ruleset_attr.
type rulesetAttr struct {
	handledAccessFS  uint64
	handledAccessNet uint64 // ABI 4
}

// pathBeneathAttr is struct landlock_path_beneath_attr.
type pathBeneathAttr struct {
	allowedAccess uint64
	parentFd      int32
	_             [4]byte // padding to 8-byte alignment
}

const ruleTypePathBeneath = 1

/* abi reports the Landlock version the running kernel supports.
 *
 * 0 means Landlock is absent -- an older kernel, or one built without it.
 * That is a legitimate state and not an error: the panel says it is
 * unsandboxed and carries on, which is what it did before this existed.
 */
/* landlockABI is abi, replaceable in a test: this container's kernel has
 * Landlock, and the no-Landlock path is the one the operator's Pi takes. */
var landlockABI = abi

// Available reports whether this kernel offers Landlock.
func Available() bool { return landlockABI() > 0 }

func abi() int {
	r, _, _ := syscall.Syscall(sysLandlockCreateRuleset, 0, 0, 1)
	v := int(r)
	if v < 0 {
		return 0
	}
	return v
}

/* handledAccess returns the rights this ruleset will govern, for a given
 * ABI.
 *
 * Everything the kernel understands, because a right left out of this set
 * is a right the ruleset does not restrict at all -- Landlock only
 * controls what it is told to handle. The version gate is not caution,
 * it is necessity: naming a right the running kernel does not know makes
 * the whole call fail with EINVAL.
 */
func handledAccess(v int) uint64 {
	a := uint64(accessFSExecute | accessFSWriteFile | accessFSReadFile |
		accessFSReadDir | accessFSRemoveDir | accessFSRemoveFile |
		accessFSMakeChar | accessFSMakeDir | accessFSMakeReg |
		accessFSMakeSock | accessFSMakeFifo | accessFSMakeBlock |
		accessFSMakeSym)
	if v >= 2 {
		a |= accessFSRefer
	}
	if v >= 3 {
		a |= accessFSTruncate
	}
	if v >= 5 {
		a |= accessFSIoctlDev
	}
	return a
}

/* permsToAccess turns the panel's own permission strings into rights.
 *
 * The strings are unveil's -- "r", "rw", "rwc", "x" -- because that is
 * what every call site and every Verb.Needs already says. Translating
 * here rather than rewriting them all keeps one vocabulary in the panel
 * and confines the platform difference to this file.
 *
 * A directory granted "r" gets ReadDir as well as ReadFile: unveil's "r"
 * on a directory means the tree under it is readable, and a caller that
 * said "r" on /etc expects to list it.
 */
func permsToAccess(perms string, isDir bool) uint64 {
	var a uint64
	for _, c := range perms {
		switch c {
		case 'r':
			a |= accessFSReadFile
			if isDir {
				a |= accessFSReadDir
			}
		case 'w':
			a |= accessFSWriteFile | accessFSTruncate
		case 'c':
			/* "c" is unveil's create-and-delete. Everything that makes or
			 * removes a name, because a caller that said "c" on a state
			 * directory expects to write a temporary file, rename it and
			 * remove the old one -- which is three different rights. */
			a |= accessFSMakeReg | accessFSMakeDir | accessFSRemoveFile |
				accessFSRemoveDir | accessFSMakeSym | accessFSMakeSock |
				accessFSMakeFifo | accessFSRefer
		case 'x':
			a |= accessFSExecute
		}
	}
	return a
}

// landlocker accumulates paths and applies them in one step.
//
// Landlock has no incremental mode: a ruleset is built, then enforced, and
// enforcing twice stacks a second ruleset rather than replacing the first.
// So the panel's Unveil calls are collected and applied at UnveilBlock,
// which is where the call sites already lock the sandbox.
type landlocker struct {
	paths []pendingPath
	// reexeced: this image was started confined; see ConfineAndReexec.
	reexeced bool
	// applied guards against a second enforcement, which would stack
	// rulesets rather than replace them and confuse anybody reading
	// /proc/self/status.
	applied bool
}

type pendingPath struct {
	path  string
	perms string
}

var current landlocker

func unveilLinux(path, perms string) error {
	if current.applied {
		return errors.New("the sandbox is already applied")
	}
	current.paths = append(current.paths, pendingPath{path, perms})
	return nil
}

/* unveilBlockLinux builds the ruleset and enforces it.
 *
 * Returns nil where Landlock is unavailable. The caller has already
 * logged that the process is unsandboxed -- see Supported() -- and failing
 * here would stop a daemon from starting on a kernel that simply does not
 * have the feature.
 */
func unveilBlockLinux() error {
	/* Confined before this image started (ConfineAndReexec): the ruleset
	 * is already in force on every thread, and a second one built now
	 * could only be applied to some of them. */
	if current.reexeced {
		current.applied = true
		return nil
	}
	if current.applied {
		return errors.New("the sandbox is already applied")
	}
	v := landlockABI()
	if v == 0 {
		/* No Landlock in this kernel -- the operator's Pi: the Raspberry
		 * Pi kernel is built without it (1.92.4). no_new_privs is still
		 * worth having on its own: a tool this daemon runs cannot get back
		 * a capability it dropped. Every thread, as below. */
		if err := setNoNewPrivs(); err != nil {
			return err
		}
		current.applied = true
		return nil
	}

	rulesetFD, err := buildRuleset()
	if err != nil {
		return err
	}
	defer syscall.Close(rulesetFD)

	/* no_new_privs, which Landlock requires of an unprivileged process and
	 * which is worth having on its own: after it, neither this process nor
	 * any child can gain privilege through a setuid binary or file
	 * capabilities. */
	if err := setNoNewPrivs(); err != nil {
		return err
	}

	/* On EVERY thread (1.92.3). landlock_restrict_self confines the
	 * calling thread and threads it creates afterwards; the others keep
	 * running unconfined. It was a plain Syscall here, and a probe at
	 * 1.92.0 found 49 of 50 threads free. AllThreadsSyscall has the Go
	 * runtime issue it on each thread in turn. */
	if _, _, errno := syscall.AllThreadsSyscall(sysLandlockRestrictSelf,
		uintptr(rulesetFD), 0, 0); errno != 0 {
		return allThreadsErr("landlock_restrict_self", errno)
	}
	current.applied = true
	return nil
}

/* ErrNotEveryThread is what a binary linked with cgo gets: the runtime
 * cannot reach threads C may have made, so it refuses to confine any
 * rather than confine some. Build the daemon with CGO_ENABLED=0 -- the
 * Makefile does for every one that does not need SQLite. */
var ErrNotEveryThread = errors.New("this binary links cgo, so the sandbox cannot be " +
	"applied to every thread; it was not applied at all")

func allThreadsErr(what string, errno syscall.Errno) error {
	if errno == syscall.ENOTSUP {
		return ErrNotEveryThread
	}
	return fmt.Errorf("%s: %w", what, errno)
}

// setNoNewPrivs sets PR_SET_NO_NEW_PRIVS, on every thread -- see above.
func setNoNewPrivs() error {
	const prSetNoNewPrivs = 38
	if _, _, errno := syscall.AllThreadsSyscall6(syscall.SYS_PRCTL,
		prSetNoNewPrivs, 1, 0, 0, 0, 0); errno != 0 {
		return allThreadsErr("prctl(PR_SET_NO_NEW_PRIVS)", errno)
	}
	return nil
}

// describe reports what the sandbox will do, for the startup log.
func describe() string {
	v := abi()
	if v == 0 {
		return "no landlock in this kernel"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "landlock abi %d", v)
	if len(current.paths) > 0 {
		fmt.Fprintf(&b, ", %d paths", len(current.paths))
	}
	return b.String()
}

/* applied reports what the kernel says is in force, not what was asked
 * for.
 *
 * Describe() reports intent and is useful before the sandbox is applied.
 * This is the check afterwards, and the two are deliberately different
 * functions: a log line printed from intent claims success whether or not
 * anything happened, which is worse than no line at all.
 *
 * It reads /proc/self/status, which means it only works where /proc was
 * granted -- and where it was not, it says so rather than implying the
 * sandbox failed.
 */
func applied() string {
	/* Every thread's own status, not the process's (1.92.3).
	 * /proc/self/status is the main thread's alone, which is how this
	 * line said "no_new_privs=1" for three years while every other
	 * thread had none. */
	tasks, err := os.ReadDir("/proc/self/task")
	if err != nil {
		return "applied, but /proc is not readable so it cannot be confirmed here"
	}
	threads, nnp := 0, 0
	var capsMin, capsMax = -1, 0
	for _, task := range tasks {
		b, err := os.ReadFile("/proc/self/task/" + task.Name() + "/status")
		if err != nil {
			continue
		}
		threads++
		var capPrm uint64
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "NoNewPrivs:") &&
				strings.TrimSpace(strings.TrimPrefix(line, "NoNewPrivs:")) == "1" {
				nnp++
			}
			if strings.HasPrefix(line, "CapPrm:") {
				fmt.Sscanf(strings.TrimSpace(strings.TrimPrefix(line, "CapPrm:")), "%x", &capPrm)
			}
		}
		held := 0
		for v := capPrm; v != 0; v &= v - 1 {
			held++
		}
		if capsMin < 0 || held < capsMin {
			capsMin = held
		}
		if held > capsMax {
			capsMax = held
		}
	}
	if threads == 0 {
		return "applied, but /proc is not readable so it cannot be confirmed here"
	}
	caps := fmt.Sprintf("%d capabilities", capsMax)
	if capsMin != capsMax {
		caps = fmt.Sprintf("%d to %d capabilities (threads differ!)", capsMin, capsMax)
	}
	/* Said plainly when there is no Landlock (1.92.4): "landlock abi 0,
	 * 13 paths" read as thirteen paths confined, on a Pi whose kernel has
	 * no Landlock at all. */
	/* A process that never applied the sandbox -- the master, by design
	 * -- says that, not a reason from the kernel (1.92.4): on the Pi its
	 * line read "no landlock in this kernel, so no paths are confined",
	 * which suggests a kernel with Landlock would confine it. */
	if !current.applied {
		return fmt.Sprintf("not confined; no_new_privs on %d of %d threads, %s", nnp, threads, caps)
	}
	if landlockABI() == 0 {
		return fmt.Sprintf("no landlock in this kernel, so no paths are confined; "+
			"no_new_privs on %d of %d threads, %s", nnp, threads, caps)
	}
	return fmt.Sprintf("landlock abi %d, %d paths, no_new_privs on %d of %d threads, %s",
		abi(), len(current.paths), nnp, threads, caps)
}

/* buildRuleset makes the Landlock ruleset from the paths unveiled so far.
 * The caller enforces it and closes it. */
func buildRuleset() (int, error) {
	v := abi()
	attr := rulesetAttr{handledAccessFS: handledAccess(v)}
	fd, _, errno := syscall.Syscall(sysLandlockCreateRuleset,
		uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0)
	if errno != 0 {
		return -1, fmt.Errorf("landlock_create_ruleset: %w", errno)
	}
	rulesetFD := int(fd)

	for _, p := range current.paths {
		/* A directory the process may create in is made now if it is not
		 * there (1.92.3). Every "c" grant in this tree names a directory,
		 * and a directory first made AFTER the ruleset is outside it: the
		 * broker's restore directory, and panel-api's blocklist directory
		 * on a fresh machine, were both refused the moment the sandbox
		 * really applied. */
		if strings.Contains(p.perms, "c") {
			if _, err := os.Stat(p.path); errors.Is(err, os.ErrNotExist) {
				os.MkdirAll(p.path, 0o750)
			}
		}
		/* A path that is not there is skipped, not fatal.
		 *
		 * Call sites already unveil paths that may not exist yet -- a
		 * database before the first account, a config before the first
		 * commit. unveil tolerated that and the panel relies on it.
		 * Skipping means the path stays denied, which is the safe
		 * direction: a file created later is outside the sandbox rather
		 * than silently inside it.
		 */
		st, err := os.Stat(p.path)
		if err != nil {
			continue
		}
		access := permsToAccess(p.perms, st.IsDir())
		if access == 0 {
			continue
		}
		// Rights the running kernel does not know make add_rule fail.
		access &= handledAccess(v)

		// O_PATH is not in Go's syscall package; the value is stable.
		const oPath = 0x200000
		dirFD, err := syscall.Open(p.path, oPath|syscall.O_CLOEXEC, 0)
		if err != nil {
			continue
		}
		rule := pathBeneathAttr{allowedAccess: access, parentFd: int32(dirFD)}
		_, _, errno := syscall.Syscall6(sysLandlockAddRule,
			uintptr(rulesetFD), ruleTypePathBeneath,
			uintptr(unsafe.Pointer(&rule)), 0, 0, 0)
		syscall.Close(dirFD)
		if errno != 0 {
			syscall.Close(rulesetFD)
			return -1, fmt.Errorf("landlock_add_rule %s: %w", p.path, errno)
		}
	}

	return rulesetFD, nil
}

/* --- confining a binary that links cgo ----------------------------------
 *
 * AllThreadsSyscall refuses in a binary linked with cgo, and panel-api has
 * to link it for SQLite. The way round is the one property of execve that
 * matters here: Landlock and no_new_privs survive it, and afterwards the
 * process has exactly ONE thread, which every later thread is made from.
 *
 * So the sandbox is applied to the calling thread -- locked, so it stays
 * the thread that execs -- and the binary is started again in place. The
 * new image begins confined, and so does everything it creates (1.92.3).
 *
 * The ruleset has to let the exec happen: the binary itself, and for a
 * dynamically linked one the loader and its libraries. Those are added
 * here rather than asked of the caller.
 */

const reexecEnv = "PANEL_SANDBOX_CONFINED"

// reexeced is set in the image that ConfineAndReexec started.
func init() {
	if os.Getenv(reexecEnv) == "1" {
		current.reexeced = true
	}
}

// Confined reports whether this image was started already confined.
func Confined() bool { return current.reexeced }

/* ConfineAndReexec confines this process as the Unveil calls so far
 * describe, and restarts the binary under it. It returns only on failure.
 *
 * In the restarted image it returns nil at once, having checked that the
 * image really is confined: the variable saying so is set by this function,
 * but a variable is a claim, and no_new_privs is the kernel's answer.
 */
func ConfineAndReexec(extraEnv ...string) error {
	if current.reexeced {
		n, _, _ := syscall.RawSyscall(syscall.SYS_PRCTL, 39 /* PR_GET_NO_NEW_PRIVS */, 0, 0)
		if n != 1 {
			return errors.New(reexecEnv + " is set but this process is not confined")
		}
		return nil
	}
	if landlockABI() == 0 {
		// Nothing to apply; Describe says so and the caller carries on.
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	current.paths = append(current.paths, pendingPath{exe, "rx"})
	for _, lib := range []string{"/lib", "/lib64", "/usr/lib", "/usr/lib64"} {
		current.paths = append(current.paths, pendingPath{lib, "rx"})
	}
	current.paths = append(current.paths,
		pendingPath{"/etc/ld.so.cache", "r"}, pendingPath{"/etc/ld.so.conf", "r"},
		pendingPath{"/etc/ld.so.conf.d", "r"})

	runtime.LockOSThread() // never unlocked: this thread is the one that execs
	fd, err := buildRuleset()
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	const prSetNoNewPrivs = 38
	if _, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("prctl(PR_SET_NO_NEW_PRIVS): %w", errno)
	}
	if _, _, errno := syscall.Syscall(sysLandlockRestrictSelf, uintptr(fd), 0, 0); errno != 0 {
		return fmt.Errorf("landlock_restrict_self: %w", errno)
	}
	env := append(os.Environ(), reexecEnv+"=1")
	env = append(env, extraEnv...)
	return syscall.Exec(exe, os.Args, env)
}
