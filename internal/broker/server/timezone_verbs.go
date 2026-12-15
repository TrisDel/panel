package server

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/houseclock"
)

/* The machine's time zone (1.195.0; decision 388): the house's clock, which
 * the pause schedules and daily allowances are read in. A Raspberry Pi or
 * NanoPi from the panel's image ran in UTC -- nothing set it -- so a
 * bedtime of 21:00 began at 23:00 in the Netherlands. Set by timedatectl
 * where there is one (it asks systemd-timedated, which knows the zones),
 * else by linking /etc/localtime; run by systemd, outside the sandbox, as
 * the device's name is. The panel restarts afterwards (panel-api asks): Go
 * reads the zone once, when a program starts. */

/* timezoneScript sets $1 as the zone, which the machine must know. Fixed
 * text; the zone, checked for its shape, is its only argument. */
const timezoneScript = `set -e
z="$1"
if command -v timedatectl >/dev/null 2>&1; then
  timedatectl list-timezones | grep -qxF "$z" || { echo "$z is not a time zone this machine knows"; exit 3; }
  timedatectl set-timezone "$z"
else
  [ -f "/usr/share/zoneinfo/$z" ] || { echo "$z is not a time zone this machine knows"; exit 3; }
  ln -sf "/usr/share/zoneinfo/$z" /etc/localtime
  printf '%s\n' "$z" > /etc/timezone
fi`

// TimezoneConfig is where the zone is set; tests change it.
type TimezoneConfig struct {
	Shell   string // "/bin/sh"
	Current func() string
}

// RegisterTimezoneVerbs adds core.timezone.set.
func RegisterTimezoneVerbs(reg *Registry, cfg TimezoneConfig) {
	if cfg.Shell == "" {
		cfg.Shell = "/bin/sh"
	}
	if cfg.Current == nil {
		cfg.Current = func() string { return systemZone(cfg.Shell) }
	}
	type args struct {
		Zone string `json:"zone"`
	}
	parse := func(raw json.RawMessage) (args, error) {
		var a args
		if err := json.Unmarshal(raw, &a); err != nil || !houseclock.Valid(a.Zone) {
			return a, proto.Errorf(proto.CodeBadArgs, "that is not a time zone's name, such as Europe/Amsterdam")
		}
		return a, nil
	}
	reg.Add(&Verb{
		Name: "core.timezone.set", Module: "core", Mutates: true, CoreOnly: true,
		Summary: "Set the machine's time zone: the clock the pause schedules and daily internet time are read in.",
		Validate: func(raw json.RawMessage) error {
			_, err := parse(raw)
			return err
		},
		Detail: func(raw json.RawMessage) string {
			a, _ := parse(raw)
			return "the time zone " + a.Zone
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := parse(req.Args)
			if err != nil {
				return nil, err
			}
			was := cfg.Current()
			if houseclock.Normal(was) == houseclock.Normal(a.Zone) {
				return map[string]any{"ok": false, "problem": "the machine is in " + a.Zone + " already"}, nil
			}
			cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			argv := outside([]string{cfg.Shell, "-c", timezoneScript, "panel-timezone", a.Zone})
			if out, err := exec.CommandContext(cctx, argv[0], argv[1:]...).CombinedOutput(); err != nil {
				msg := strings.TrimSpace(string(out))
				if msg == "" {
					msg = err.Error()
				}
				return map[string]any{"ok": false, "problem": "the time zone could not be set: " + msg}, nil
			}
			if now := cfg.Current(); houseclock.Normal(now) != houseclock.Normal(a.Zone) {
				return map[string]any{"ok": false, "problem": "the time zone was set and the machine still says " + now}, nil
			}
			return map[string]any{"ok": true, "was": was, "zone": a.Zone}, nil
		},
	})
}

/* systemZone asks the system for its zone now, outside the sandbox (which
 * may not show /etc/localtime): timedatectl's word, else the link's. */
func systemZone(shell string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	argv := outside([]string{shell, "-c", `timedatectl show -p Timezone --value 2>/dev/null || readlink /etc/localtime || cat /etc/timezone`})
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).Output()
	z := strings.TrimSpace(string(out))
	if err != nil && z == "" {
		return houseclock.Detect()
	}
	if i := strings.Index(z, "zoneinfo/"); i >= 0 {
		z = z[i+len("zoneinfo/"):]
	}
	if z == "" {
		return "UTC"
	}
	return houseclock.Normal(z)
}
