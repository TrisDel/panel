package server

/* The panel's own services, watched (1.207.0): the operator's Isolated
 * network's DHCP restarted every three seconds for three and a half hours,
 * 4,220 times, and nothing said so. core.services.state reads systemd's
 * account of each -- whether it runs, how often it has been restarted --
 * and, of one not running, its last line in the journal; core's health
 * check says one that keeps failing (internal/api/health.go). */

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"panel/internal/broker/proto"
)

// WatchedServices are the services watched, and what they are in words.
var WatchedServices = []struct{ Unit, Words string }{
	{"dnsmasq.service", "The home network's addresses (DHCP)"},
	{"unbound.service", "DNS (Unbound)"},
	{"panel-networks-dns.service", "The Isolated and Guest networks' addresses (DHCP)"},
}

// ServiceState is one service as systemd has it.
type ServiceState struct {
	Unit     string `json:"unit"`
	Words    string `json:"words"`
	Loaded   bool   `json:"loaded"`
	Active   string `json:"active"` // active, activating, failed, inactive
	Sub      string `json:"sub"`    // running, auto-restart, dead
	Enabled  string `json:"enabled,omitempty"`
	Restarts int    `json:"restarts"`
	Last     string `json:"last,omitempty"` // its last line in the journal, when not running
}

// ParseSystemctlShow reads `systemctl show -p ...` of several units: blocks between blank lines.
func ParseSystemctlShow(out string) []map[string]string {
	var all []map[string]string
	cur := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			if len(cur) > 0 {
				all = append(all, cur)
				cur = map[string]string{}
			}
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			cur[k] = v
		}
	}
	if len(cur) > 0 {
		all = append(all, cur)
	}
	return all
}

// ServicesConfig: the tools, for tests.
type ServicesConfig struct {
	Systemctl, Journalctl string
}

// RegisterServicesVerbs adds core.services.state.
func RegisterServicesVerbs(reg *Registry, cfg ServicesConfig) {
	if cfg.Systemctl == "" {
		cfg.Systemctl = "systemctl"
	}
	if cfg.Journalctl == "" {
		cfg.Journalctl = "journalctl"
	}
	reg.Add(&Verb{
		Name: "core.services.state", Module: "core", CoreOnly: true, HighVolume: true,
		Summary:  "The panel's own services: whether each runs, and how often it has been restarted.",
		Validate: osNoArgs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return ReadServices(ctx, cfg), nil
		},
	})
}

// ReadServices is each watched service as systemd has it; none when systemd can't be asked.
func ReadServices(ctx context.Context, cfg ServicesConfig) map[string]any {
	units := make([]string, len(WatchedServices))
	words := map[string]string{}
	for i, w := range WatchedServices {
		units[i] = w.Unit
		words[w.Unit] = w.Words
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	args := append([]string{"show", "--no-pager", "-p", "Id,LoadState,ActiveState,SubState,NRestarts,UnitFileState"}, units...)
	out, err := exec.CommandContext(cctx, cfg.Systemctl, args...).Output()
	if err != nil && len(out) == 0 {
		return map[string]any{"unavailable": "systemd could not be asked: " + err.Error()}
	}
	var list []ServiceState
	for _, m := range ParseSystemctlShow(string(out)) {
		id := m["Id"]
		if words[id] == "" {
			continue
		}
		n, _ := strconv.Atoi(m["NRestarts"])
		st := ServiceState{Unit: id, Words: words[id], Loaded: m["LoadState"] == "loaded", Active: m["ActiveState"],
			Sub: m["SubState"], Enabled: m["UnitFileState"], Restarts: n}
		if st.Loaded && st.Active != "active" && (st.Active == "failed" || st.Sub == "auto-restart") {
			jctx, jcancel := context.WithTimeout(ctx, 3*time.Second)
			last, _ := exec.CommandContext(jctx, cfg.Journalctl, "-u", id, "-n", "1", "-o", "cat", "--no-pager").Output()
			jcancel()
			st.Last = strings.TrimSpace(string(last))
		}
		list = append(list, st)
	}
	return map[string]any{"services": list}
}
