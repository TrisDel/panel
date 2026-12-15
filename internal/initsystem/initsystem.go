// Package initsystem works out how to restart a service on the machine the
// panel is actually running on.
//
// # WHY THIS EXISTS
//
// Two places in the panel restart a service: the panel restarting itself
// after an upgrade, and dnsmasq being reloaded after a DHCP or DNS change.
// Both were already configurable -- `panel_service_cmd` and
// `dnsmasq_restart` in panel.conf -- with a comment saying a machine that
// runs the panel some other way should say so rather than have the code
// guess.
//
// The default was once `rc-service`, a guess about Alpine, and a wrong
// default is worse than none here: the panel would appear to work and fail
// only at the moment it tried to restart itself, which is after an upgrade
// has already replaced the binaries.
//
// So the default is detected: systemd when it is running, and nothing
// otherwise (OpenRC, Alpine's, until 1.145.10). The configuration key still
// wins, because a machine doing something unusual should say so.
package initsystem

import (
	"os"
	"path/filepath"
)

// Kind is which init is running.
type Kind string

const (
	Systemd Kind = "systemd"
	Unknown Kind = "unknown"
)

/* Detect reads the filesystem markers each init leaves behind.
 *
 * `/run/systemd/system` is the check systemd's own documentation gives for
 * "am I running under systemd" -- it exists only when systemd is PID 1, not
 * merely when systemd is installed. That distinction matters: a Debian
 * container or a chroot can have all of systemd on disk and be run by
 * something else entirely, and the packages being present is not the
 * question being asked.
 *
 * root is the filesystem root so this can be tested against a directory.
 */
func Detect(root string) Kind {
	if _, err := os.Stat(filepath.Join(root, "run", "systemd", "system")); err == nil {
		return Systemd
	}
	return Unknown
}

/* RestartCmd is how to restart a named service under a given init.
 *
 * Unknown returns nil rather than a guess. The caller then has nothing to
 * run and must say so, naming the panel.conf key -- which is the honest
 * outcome, and much better than a command that fails at the one moment it
 * is needed. A panel that cannot work out how to restart itself should
 * refuse to promise it can.
 */
func RestartCmd(k Kind, service string) []string {
	switch k {
	case Systemd:
		return []string{"systemctl", "restart", service}
	default:
		return nil
	}
}

/* OnCmds starts a service and has it start at boot; OffCmds stops it and
 * keeps it stopped at boot (1.96.0: dnsmasq goes with Router). Run in
 * order; nil when the init is not known. */
func OnCmds(k Kind, service string) [][]string {
	switch k {
	case Systemd:
		return [][]string{{"systemctl", "enable", "--now", service}}
	}
	return nil
}

func OffCmds(k Kind, service string) [][]string {
	switch k {
	case Systemd:
		return [][]string{{"systemctl", "disable", "--now", service}}
	}
	return nil
}
