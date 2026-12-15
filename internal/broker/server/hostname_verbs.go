package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"panel/internal/broker/proto"
)

/* The device's name (1.121.0; the operator's answer: changed on the Status
 * page, beside Name). One label, as a name on a network is: lower-case
 * letters, digits and inner hyphens, at most 63. Set by systemd's
 * hostnamectl where there is one, else in /etc/hostname, and the line for
 * 127.0.1.1 in /etc/hosts follows, so the machine still knows itself by
 * name (sudo complains without it). Run by systemd, outside the sandbox,
 * like the other writes to /etc a confined broker does not make itself.
 * The panel restarts afterwards (panel-api asks), so the fleet, its mDNS
 * and the shares announce the new name. */

var hostnameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// HostnameProblem is why a name cannot be the device's, or "".
func HostnameProblem(name string) string {
	switch {
	case name == "":
		return "type a name"
	case len(name) > 63:
		return "a name is at most 63 characters"
	case !hostnameRE.MatchString(name):
		return "a name is lower-case letters, digits and hyphens, not starting or ending with a hyphen"
	case strings.Trim(name, "0123456789") == "":
		return "a name is not only digits"
	case name == "localhost":
		return "localhost is every machine's name for itself"
	}
	return ""
}

/* hostnameScript sets $1 as the name. Fixed text; the name, checked, is
 * its only argument. */
const hostnameScript = `set -e
new="$1"
if command -v hostnamectl >/dev/null 2>&1 && hostnamectl set-hostname "$new" 2>/dev/null; then :
else printf '%s\n' "$new" > /etc/hostname; hostname "$new"; fi
if grep -q '^127\.0\.1\.1[[:space:]]' /etc/hosts; then
  sed -i "s/^127\.0\.1\.1[[:space:]].*/127.0.1.1	$new/" /etc/hosts
else printf '127.0.1.1\t%s\n' "$new" >> /etc/hosts; fi`

// HostnameConfig is where the name is set; tests change all of it.
type HostnameConfig struct {
	Shell     string // "/bin/sh"
	Systemctl string
	Current   func() string
}

// RegisterHostnameVerbs adds core.hostname.set.
func RegisterHostnameVerbs(reg *Registry, cfg HostnameConfig) {
	if cfg.Shell == "" {
		cfg.Shell = "/bin/sh"
	}
	if cfg.Systemctl == "" {
		cfg.Systemctl = "systemctl"
	}
	if cfg.Current == nil {
		cfg.Current = func() string { h, _ := os.Hostname(); return h }
	}
	type args struct {
		Name string `json:"name"`
	}
	parse := func(raw json.RawMessage) (args, error) {
		var a args
		if err := json.Unmarshal(raw, &a); err != nil {
			return a, proto.Errorf(proto.CodeBadArgs, "args must be a name")
		}
		if p := HostnameProblem(a.Name); p != "" {
			return a, proto.Errorf(proto.CodeBadArgs, "%s", p)
		}
		return a, nil
	}
	reg.Add(&Verb{
		Name: "core.hostname.set", Module: "core", Mutates: true,
		Summary: "Give the device a new name: its hostname, and its own line in /etc/hosts.",
		Validate: func(raw json.RawMessage) error {
			_, err := parse(raw)
			return err
		},
		Detail: func(raw json.RawMessage) string {
			a, _ := parse(raw)
			return "naming the device " + a.Name
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := parse(req.Args)
			if err != nil {
				return nil, err
			}
			was := cfg.Current()
			if was == a.Name {
				return map[string]any{"ok": false, "problem": "the device is called " + a.Name + " already"}, nil
			}
			cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			argv := outside([]string{cfg.Shell, "-c", hostnameScript, "panel-hostname", a.Name})
			if out, err := exec.CommandContext(cctx, argv[0], argv[1:]...).CombinedOutput(); err != nil {
				msg := strings.TrimSpace(string(out))
				if msg == "" {
					msg = err.Error()
				}
				return map[string]any{"ok": false, "problem": "the name could not be set: " + msg}, nil
			}
			if now := cfg.Current(); now != a.Name {
				return map[string]any{"ok": false, "problem": fmt.Sprintf("the name was set and the machine still says %q", now)}, nil
			}
			/* WS-Discovery reads the name once, at its start: Windows'
			 * Network would list the old one. try-restart: only if it runs. */
			exec.CommandContext(cctx, cfg.Systemctl, "try-restart", "wsdd2.service").Run()
			return map[string]any{"ok": true, "was": was, "name": a.Name}, nil
		},
	})
}
