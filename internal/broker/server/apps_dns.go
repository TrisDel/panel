package server

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"panel/internal/apps"
)

/* An app's name servers followed (1.137.0; design/appliances.md, decision
 * 194).
 *
 * An app runs on the machine's own network, and its container takes a
 * copy of /etc/resolv.conf as it starts. Plex on the operator's media box
 * started at boot before its DHCP port ("allow-hotplug", which boot does
 * not wait for) had given the machine a name server: its copy was empty,
 * it could not reach plex.tv, and it could not be claimed -- until it was
 * restarted. Each unit now waits for a name server at its start
 * (apps.DNSWait); this is the other half: when the machine's name servers
 * change -- or come at all -- every running app started before that is
 * restarted, so its copy is the machine's again.
 *
 * Compared by their nameserver lines, not the file's time: a DHCP renewal
 * that writes the same servers again restarts nothing. At its first look
 * the broker cannot know what changed before it started, so it goes by
 * the file's time then: an app started before the file was last written
 * is restarted, once. */

type dnsFollow struct {
	seen bool
	last string
}

// nameServers is a resolv.conf's nameserver addresses, in order, one per line.
func nameServers(b []byte) string {
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && f[0] == "nameserver" {
			out = append(out, f[1])
		}
	}
	return strings.Join(out, "\n")
}

/* startedAt is when systemd last started the app's unit; ok false when it
 * cannot say (not running, a test's stand-in). */
func (m *appsModule) startedAt(ctx context.Context, a apps.App) (time.Time, bool) {
	if m.cfg.StartedAt != nil {
		return m.cfg.StartedAt(a)
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	argv := append(append([]string{}, m.cfg.Systemctl...), "show", "--timestamp=unix", "-p", "ActiveEnterTimestamp", "--value", a.Unit())
	out, err := exec.CommandContext(cctx, argv[0], argv[1:]...).Output()
	if err != nil {
		return time.Time{}, false
	}
	s := strings.TrimPrefix(strings.TrimSpace(string(out)), "@")
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}, false
	}
	return time.Unix(n, 0), true
}

/* followDNS is one look: the machine's name servers now, and the running
 * apps restarted that started before they last changed. Says which. */
func (m *appsModule) followDNS(ctx context.Context, f *dnsFollow) []string {
	b, _ := os.ReadFile(m.cfg.ResolvConf)
	ns := nameServers(b)
	var since time.Time
	switch {
	case ns == "":
		// None to give an app: nothing to do but notice when they come.
		f.seen, f.last = true, ""
		return nil
	case !f.seen:
		fi, err := os.Stat(m.cfg.ResolvConf)
		if err != nil {
			return nil
		}
		since = fi.ModTime()
	case ns != f.last:
		since = time.Now()
	default:
		return nil
	}
	f.seen, f.last = true, ns
	var restarted []string
	for _, a := range m.installedApps() {
		if !m.isOn(a.ID) || m.busy(a) != "" || m.unitState(ctx, a) != "active" {
			continue
		}
		at, ok := m.startedAt(ctx, a)
		if !ok || !at.Before(since) {
			continue
		}
		if err := m.systemctl(ctx, "try-restart", a.Unit()); err != nil {
			m.cfg.Logger.Printf("apps: %s could not be restarted for the machine's name servers: %v", a.Name, err)
			continue
		}
		servers := strings.ReplaceAll(ns, "\n", ", ")
		m.cfg.Logger.Printf("apps: restarted %s for the machine's name servers (%s)", a.Name, servers)
		settled.add(Settlement{Subject: "apps", Scope: a.ID, Outcome: "restarted", Actor: "the panel",
			Reason: a.Name + " restarted to use the network's name servers (" + servers + ")"})
		restarted = append(restarted, a.ID)
	}
	return restarted
}

// runFollowDNS looks every DNSEvery, for as long as the broker runs.
func (m *appsModule) runFollowDNS() {
	f := &dnsFollow{}
	for {
		m.followDNS(context.Background(), f)
		time.Sleep(m.cfg.DNSEvery)
	}
}
