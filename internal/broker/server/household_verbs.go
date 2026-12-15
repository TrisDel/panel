package server

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"

	"panel/internal/broker/proto"
)

/* The household page's two restarts (1.125.0; design/appliances.md,
 * decisions 145-151, the operator's answers): the connection first, and
 * the router only when that did not help.
 *
 *   core.uplink.restart   the uplink taken down and up again (ifdown,
 *                         ifup): its DHCP lease let go and asked for
 *                         afresh, the link to the provider's box
 *                         re-made. About twenty seconds.
 *   core.system.reboot    the machine restarted, five seconds after the
 *                         answer has gone, so the page hears that it is.
 *
 * Both the web tier's alone (CoreOnly): who may, and how often, is decided
 * there (internal/api/household.go). Run by systemd, outside the sandbox,
 * like the other things a confined broker does not do itself. */

// HouseholdConfig is what the restarts run; tests change all of it.
type HouseholdConfig struct {
	Shell      string // "/bin/sh"
	Ifdown     string
	Ifup       string
	SystemdRun string
	Systemctl  string
	Roles      *NetRoles
	// Uplink is the uplink now, when Roles names none: the default route's.
	Uplink func(ctx context.Context) string
}

// uplinkScript takes $1 down and up again. Fixed text; the interface,
// checked, is its only argument. Down may fail (it was never up): up is
// what matters.
const uplinkScript = `ifdown="$2"; ifup="$3"
"$ifdown" "$1" >/dev/null 2>&1 || true
sleep 2
"$ifup" "$1"`

// RegisterHouseholdVerbs adds core.uplink.restart and core.system.reboot.
func RegisterHouseholdVerbs(reg *Registry, cfg HouseholdConfig) {
	if cfg.Shell == "" {
		cfg.Shell = "/bin/sh"
	}
	if cfg.Ifdown == "" {
		cfg.Ifdown = "ifdown"
	}
	if cfg.Ifup == "" {
		cfg.Ifup = "ifup"
	}
	if cfg.SystemdRun == "" {
		cfg.SystemdRun = "systemd-run"
	}
	if cfg.Systemctl == "" {
		cfg.Systemctl = "systemctl"
	}
	if cfg.Uplink == nil {
		cfg.Uplink = currentWAN
	}
	uplink := func(ctx context.Context) string {
		if cfg.Roles != nil {
			if w := cfg.Roles.Wan(); w != "" {
				return w
			}
		}
		return cfg.Uplink(ctx)
	}
	noArgs := func(raw json.RawMessage) error {
		s := strings.TrimSpace(string(raw))
		if s == "" || s == "null" || s == "{}" {
			return nil
		}
		return proto.Errorf(proto.CodeBadArgs, "takes no arguments")
	}

	reg.Add(&Verb{
		Name: "core.uplink.restart", Module: "core", CoreOnly: true, Mutates: true,
		Summary:  "Restart the connection to the internet: the uplink taken down and up again, its address asked for afresh.",
		Validate: noArgs,
		Detail:   func(json.RawMessage) string { return "restarting the internet connection" },
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			iface := uplink(ctx)
			if iface == "" || !validIfaceForShell(iface) {
				return map[string]any{"ok": false, "problem": "there is no uplink to restart: no interface faces the internet"}, nil
			}
			cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
			defer cancel()
			argv := outside([]string{cfg.Shell, "-c", uplinkScript, "panel-uplink", iface, cfg.Ifdown, cfg.Ifup})
			if out, err := exec.CommandContext(cctx, argv[0], argv[1:]...).CombinedOutput(); err != nil {
				msg := strings.TrimSpace(string(out))
				if msg == "" {
					msg = err.Error()
				}
				return map[string]any{"ok": false, "iface": iface, "problem": iface + " did not come back up: " + msg}, nil
			}
			return map[string]any{"ok": true, "iface": iface}, nil
		},
	})

	reg.Add(&Verb{
		Name: "core.system.reboot", Module: "core", CoreOnly: true, Mutates: true,
		Summary:  "Restart the machine, five seconds from now.",
		Validate: noArgs,
		Detail:   func(json.RawMessage) string { return "restarting the machine" },
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			/* A timer of systemd's own, not a sleep here: the answer goes
			 * back first, and the restart happens whatever becomes of this
			 * process meanwhile. */
			cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			out, err := exec.CommandContext(cctx, cfg.SystemdRun, "--on-active=5", "--collect", "--quiet",
				"--description=panel: restart the machine", cfg.Systemctl, "reboot").CombinedOutput()
			if err != nil {
				msg := strings.TrimSpace(string(out))
				if msg == "" {
					msg = err.Error()
				}
				return map[string]any{"ok": false, "problem": "the restart could not be started: " + msg}, nil
			}
			return map[string]any{"ok": true, "in_seconds": 5}, nil
		},
	})
}
