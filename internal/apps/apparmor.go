package apps

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

/* The apps' own AppArmor profile (1.192.1; design/appliances.md, decision
 * 382). Jellyfin died with status 139 whenever its page was opened, on a
 * Debian 13 machine: the kernel's log had AppArmor refusing .NET's own
 * signals between its threads -- rtmin+2, the garbage collector stopping
 * the others; then abort, refused too; glibc's abort then halts, which
 * faults: 139.
 *
 * Why: Debian 13 (AppArmor 4.1, as Ubuntu 24.04) gives crun a profile of
 * its own. A container started with no-new-privileges -- the panel's are
 * -- cannot leave it, so its processes run under podman's profile stacked
 * on crun's, "containers-default-0.62.2//&crun" -- or, under the panel's,
 * "crun//&panel-app": the kernel names a stack in its own order, which
 * 1.192.1 did not foresee (1.192.2) -- and podman's profile lets
 * them signal only its own label, unstacked. A program that signals
 * itself (.NET, always; Go, for preemption, which it does without) is
 * refused. TetronIO/JIM#1953 found the same, with the same chain.
 *
 * Not fixed by running unconfined, nor by dropping no-new-privileges: each
 * takes away a wall. Instead the panel's apps run under a profile of the
 * panel's -- podman's own, line for line, as podman 4.9 writes it, with
 * the stacked label allowed too -- written to /etc/apparmor.d (so it is
 * loaded again at every start, before the apps) and loaded by the
 * installer before it writes an app's unit. A machine without AppArmor
 * runs as before: no profile named. */

// AppArmorName is the profile the apps run under.
const AppArmorName = "panel-app"

/* AppArmorRev is the profile's revision, said in each unit beside its
 * name: a unit of an older one is set up again, which loads the profile
 * as it is now (1.192.2: 1.192.1's missed the stack named the other way
 * round, and nothing would have loaded the new one). */
const AppArmorRev = "r2"

// AppArmorFile is where it is written.
const AppArmorFile = "/etc/apparmor.d/panel-app"

/* AppArmorProfile is its text: podman's containers-default (podman 4.9,
 * containers/common's template), named panel-app, with the lines marked
 * "panel" added. */
const AppArmorProfile = `# Written by the panel (the Apps module, panel-installd): the profile its
# apps run under. Podman's own, with signals and ptrace allowed within the
# app also when crun's profile is stacked on it (Debian 13, Ubuntu 24.04).
# Changes made here are lost.
#include <tunables/global>

profile panel-app flags=(attach_disconnected,mediate_deleted) {
  #include <abstractions/base>

  network,
  capability,
  file,
  umount,

  # Allow signals from privileged profiles and from within the same profile
  signal (receive) peer=unconfined,
  signal (send,receive) peer=panel-app,
  # panel: and within it when an OCI runtime's profile is stacked on it --
  # the kernel names the stack either way round: Debian 13 says crun//&panel-app
  signal (send,receive) peer=panel-app//&{crun,runc,podman},
  signal (send,receive) peer={crun,runc,podman}//&panel-app,
  # Allow certain signals from OCI runtimes (podman, runc and crun)
  signal (receive) peer={/usr/bin/,/usr/sbin/,}runc,
  signal (receive) peer={/usr/bin/,/usr/sbin/,}crun,
  signal (receive) set=(int, quit, kill, term) peer={/usr/bin/,/usr/sbin/,}podman,

  deny @{PROC}/* w,   # deny write for all files directly in /proc (not in a subdir)
  # deny write to files not in /proc/<number>/** or /proc/sys/**
  deny @{PROC}/{[^1-9],[^1-9][^0-9],[^1-9s][^0-9y][^0-9s],[^1-9][^0-9][^0-9][^0-9]*}/** w,
  deny @{PROC}/sys/[^k]** w,  # deny /proc/sys except /proc/sys/k* (effectively /proc/sys/kernel)
  deny @{PROC}/sys/kernel/{?,??,[^s][^h][^m]**} w,  # deny everything except shm* in /proc/sys/kernel/
  deny @{PROC}/sysrq-trigger rwklx,
  deny @{PROC}/kcore rwklx,

  deny mount,

  deny /sys/[^f]*/** wklx,
  deny /sys/f[^s]*/** wklx,
  deny /sys/fs/[^c]*/** wklx,
  deny /sys/fs/c[^g]*/** wklx,
  deny /sys/fs/cg[^r]*/** wklx,
  deny /sys/firmware/** rwklx,
  deny /sys/kernel/security/** rwklx,

  # suppress ptrace denials when using 'ps' inside a container
  ptrace (trace,read) peer=panel-app,
  # panel: and when an OCI runtime's profile is stacked on it, either way round
  ptrace (trace,read) peer=panel-app//&{crun,runc,podman},
  ptrace (trace,read) peer={crun,runc,podman}//&panel-app,
}
`

/* AppArmorOn says whether the machine enforces AppArmor: its module
 * loaded and enabled. sys is /sys, or a test's. */
func AppArmorOn(sys string) bool {
	b, err := os.ReadFile(filepath.Join(sys, "module", "apparmor", "parameters", "enabled"))
	return err == nil && strings.HasPrefix(strings.TrimSpace(string(b)), "Y")
}

// ErrNoParser is a machine with AppArmor on and no apparmor_parser to load a profile with.
var ErrNoParser = errors.New("AppArmor is on and apparmor_parser is not installed (apt install apparmor)")

/* EnsureAppArmor writes the apps' profile and loads it, where AppArmor is
 * on: the name to run them under, or "" where it is off. sys is /sys,
 * file AppArmorFile, parser apparmor_parser (each a test's otherwise).
 * Loaded with -r: a profile already loaded is replaced, the apps running
 * under it keep running under the new one. */
func EnsureAppArmor(ctx context.Context, sys, file, parser string) (string, error) {
	if !AppArmorOn(sys) {
		return "", nil
	}
	p, err := exec.LookPath(parser)
	if err != nil {
		for _, alt := range []string{"/sbin/apparmor_parser", "/usr/sbin/apparmor_parser"} {
			if _, e := os.Stat(alt); e == nil && parser == "apparmor_parser" {
				p, err = alt, nil
				break
			}
		}
		if err != nil {
			return "", ErrNoParser
		}
	}
	if cur, err := os.ReadFile(file); err != nil || !bytes.Equal(cur, []byte(AppArmorProfile)) {
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return "", err
		}
		tmp := file + ".new"
		if err := os.WriteFile(tmp, []byte(AppArmorProfile), 0o644); err != nil {
			return "", err
		}
		if err := os.Rename(tmp, file); err != nil {
			os.Remove(tmp)
			return "", err
		}
	}
	out, err := exec.CommandContext(ctx, p, "-r", "-W", file).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("loading the apps' AppArmor profile: %s", strings.TrimSpace(string(out)+" "+err.Error()))
	}
	return AppArmorName, nil
}
