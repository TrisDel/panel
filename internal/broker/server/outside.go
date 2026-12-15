package server

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
)

/* Starting something long-lived from a confined broker (1.104.0;
 * design/appliances.md, decision 56).
 *
 * Whatever a process confined with Landlock starts is confined with it, for
 * as long as it runs, and has no_new_privs besides. Services are not a
 * problem: `systemctl` asks systemd, and systemd starts them. ifup is:
 * it starts dhclient itself, which would then run confined until the
 * next reboot; and wg-quick runs resolvconf's hook scripts, which a
 * confined broker may not run, and on a kernel without WireGuard leaves
 * wireguard-go running. So once the broker is confined, ifup, ifdown and
 * wg-quick are run through `systemd-run`, which has systemd start them in
 * a unit of their own, outside the sandbox, and waits for them
 * (CommitConfig.Outside, and the direct calls).
 *
 * KillMode=process: the unit ends when ifup does, and dhclient, which ifup
 * leaves running, must not be stopped with it. */

var outsideSandbox atomic.Bool

// SetOutsideSandbox says whether tools that start daemons go through
// systemd-run: the broker is confined and systemd runs the machine.
func SetOutsideSandbox(v bool) { outsideSandbox.Store(v) }

/* systemd-run --wait and --pipe talk to systemd over the system bus
 * (D-Bus), never over systemd's private socket: systemd's own run.c says
 * so. A machine without the dbus package has no bus, and every command
 * sent outside failed with systemd's "Failed to connect to system scope
 * bus via local transport: No such file or directory" -- adding an SSH
 * login, starting an app, switching Containers on (1.111.1: the Pi card
 * of 1.110.0 had no dbus). Said in the panel's words instead. */
var systemBus = "/run/dbus/system_bus_socket"

// NoBusMessage is what a command sent outside says when there is no bus.
const NoBusMessage = "this machine has no system bus (the dbus package is not installed), " +
	"and the panel starts programs through it"

// outside is argv, run through systemd-run when the broker is confined.
func outside(argv []string) []string {
	if !outsideSandbox.Load() || len(argv) == 0 {
		return argv
	}
	if _, err := os.Stat(systemBus); err != nil {
		return []string{"/bin/sh", "-c", `echo "$1" >&2; exit 1`, "sh", NoBusMessage}
	}
	return append([]string{"systemd-run", "--wait", "--collect", "--quiet", "--pipe",
		"--service-type=oneshot", "-p", "KillMode=process",
		"--description=panel: " + strings.Join(argv, " "), "--"}, argv...)
}

// RunOutside runs argv as root, outside the sandbox when the broker is confined; its output.
func RunOutside(ctx context.Context, argv []string) (string, error) {
	a := outside(argv)
	out, err := exec.CommandContext(ctx, a[0], a[1:]...).CombinedOutput()
	return string(out), err
}
