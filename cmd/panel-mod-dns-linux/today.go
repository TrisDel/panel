package main

import (
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"panel/internal/dnslog"
	"panel/internal/dnsmasqleases"
)

/* Today, for the DNS page (1.158.0; design/appliances.md, decisions
 * 255-258): what was asked and blocked since the log was started -- at
 * midnight, or sooner when it passed 200 MB -- the names blocked most and
 * by whom, the devices asking most; and when the resolver started, for a
 * page saying what it answered when lookups are not logged. */

// The most of each the page is told.
const (
	todayTop    = 50
	todayAsking = 20
)

// device is a client address with what the leases call it.
type device struct {
	Client string `json:"client"`
	Name   string `json:"name,omitempty"`
	MAC    string `json:"mac,omitempty"`
	N      int    `json:"n"`
}

// leaseNames is address -> lease, from dnsmasq's lease file.
func leaseNames(leaseFile string) map[string]dnsmasqleases.Lease {
	out := map[string]dnsmasqleases.Lease{}
	b, err := os.ReadFile(leaseFile)
	if err != nil {
		return out
	}
	for _, l := range dnsmasqleases.Parse(string(b)) {
		out[l.Address] = l
	}
	return out
}

func devicesOf(cs []dnslog.ClientCount, leases map[string]dnsmasqleases.Lease) []device {
	out := make([]device, 0, len(cs))
	for _, c := range cs {
		l := leases[c.Client]
		out = append(out, device{Client: c.Client, Name: l.Hostname, MAC: l.MAC, N: c.N})
	}
	return out
}

/* today is GET /today. "since" is when the log began: the marker's time,
 * else nothing (a log from before the panel kept it, read from its first
 * line by the page as "first"). */
func today(r *dnslog.Reader, leaseFile string, resolverSince func() time.Time) map[string]any {
	out := map[string]any{}
	if t := resolverSince(); !t.IsZero() {
		out["resolver_since"] = t.Unix()
	}
	got, err := r.Look(todayTop, todayAsking)
	if err != nil {
		out["unavailable"] = "the resolver's log could not be read: " + err.Error()
		return out
	}
	leases := leaseNames(leaseFile)
	top := make([]map[string]any, 0, len(got.Top))
	for _, n := range got.Top {
		top = append(top, map[string]any{"name": n.Name, "n": n.N, "by": devicesOf(n.By, leases)})
	}
	out["questions"] = got.Questions
	out["blocked"] = got.Blocked
	out["top_blocked"] = top
	out["asking"] = devicesOf(got.Asking, leases)
	out["first"] = got.First
	if !got.Started.IsZero() {
		out["since"] = got.Started.Unix()
		out["why"] = got.Why
	}
	return out
}

func handleToday(r *dnslog.Reader, leaseFile string, resolverSince func() time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if !allowed(req, permRead) {
			deny(w, permRead)
			return
		}
		writeJSON(w, http.StatusOK, today(r, leaseFile, resolverSince))
	}
}

/* startedAt is when a process started: its start in clock ticks after
 * boot (/proc/<pid>/stat, field 22) and the boot time (/proc/stat btime).
 * Zero when either cannot be read. */
func startedAt(proc string, pid int) time.Time {
	b, err := os.ReadFile(proc + "/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return time.Time{}
	}
	// The command is in parentheses and may hold spaces: count after it.
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return time.Time{}
	}
	f := strings.Fields(s[i+1:])
	// After ")" the fields start at 3 (state); starttime is field 22.
	if len(f) < 20 {
		return time.Time{}
	}
	ticks, err := strconv.ParseInt(f[19], 10, 64)
	if err != nil {
		return time.Time{}
	}
	st, err := os.ReadFile(proc + "/stat")
	if err != nil {
		return time.Time{}
	}
	for _, line := range strings.Split(string(st), "\n") {
		if v, ok := strings.CutPrefix(line, "btime "); ok {
			boot, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil {
				return time.Time{}
			}
			// The clock's ticks are 100 a second on every Linux the panel runs on.
			return time.Unix(boot+ticks/100, 0)
		}
	}
	return time.Time{}
}

// resolverSince is when dnsmasq started, or zero.
func resolverSince() time.Time {
	pid, err := findDnsmasq()
	if err != nil {
		return time.Time{}
	}
	return startedAt("/proc", pid)
}
