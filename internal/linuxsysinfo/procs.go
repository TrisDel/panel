package linuxsysinfo

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

/* What is using the machine (1.121.0; the operator's answer: by app and
 * service, on the Status page, read only). Every process in /proc, put in
 * the systemd unit it runs in -- read from its cgroup, which is where
 * systemd and podman put it: an app's container is below its
 * panel-<app>.service -- with the processor time it used since the last
 * look and the memory it holds. The kernel's own threads are one group,
 * and the sessions of people signed in (SSH) another. */

// Proc is one process, as the Status page shows it.
type Proc struct {
	PID     int     `json:"pid"`
	Command string  `json:"command"`
	User    string  `json:"user"`
	CPU     float64 `json:"cpu"` // percent of the whole machine
	Mem     int64   `json:"mem"` // resident, bytes
}

// Group is the processes of one unit.
type Group struct {
	Name  string  `json:"name"`
	Unit  string  `json:"unit,omitempty"`
	CPU   float64 `json:"cpu"`
	Mem   int64   `json:"mem"`
	Count int     `json:"count"`
	Procs []Proc  `json:"procs"`
}

/* Procs reads the process table and remembers the last look, so the
 * processor time is what was used between two looks. */
type Procs struct {
	Root string // "/proc"
	// Name is a unit's name in words ("Jellyfin" for panel-jellyfin.service), or "".
	Name func(unit string) string
	// User is a uid's name.
	User func(uid uint32) string
	NCPU int
	Hz   float64 // clock ticks a second: 100 on Linux

	mu    sync.Mutex
	last  map[string]uint64 // pid:start -> ticks
	lastT time.Time
	now   func() time.Time
}

type procRead struct {
	pid   int
	key   string
	comm  string
	uid   uint32
	ticks uint64
	rss   int64
	unit  string
}

func (p *Procs) defaults() {
	if p.Root == "" {
		p.Root = "/proc"
	}
	if p.NCPU <= 0 {
		p.NCPU = 1
	}
	if p.Hz <= 0 {
		p.Hz = 100
	}
	if p.now == nil {
		p.now = time.Now
	}
	if p.User == nil {
		p.User = func(uid uint32) string { return strconv.FormatUint(uint64(uid), 10) }
	}
}

// read is one look at every process.
func (p *Procs) read() []procRead {
	entries, _ := os.ReadDir(p.Root)
	page := int64(os.Getpagesize())
	var out []procRead
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		dir := filepath.Join(p.Root, e.Name())
		b, err := os.ReadFile(filepath.Join(dir, "stat"))
		if err != nil {
			continue // gone since the listing
		}
		r, ok := parseStat(string(b), page)
		if !ok {
			continue
		}
		r.pid = pid
		r.key = e.Name() + ":" + r.key
		if fi, err := os.Stat(dir); err == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				r.uid = st.Uid
			}
		}
		cg, _ := os.ReadFile(filepath.Join(dir, "cgroup"))
		r.unit = unitOf(string(cg))
		if r.unit == "" {
			// At the root: the kernel's own threads, or something nothing placed.
			r.unit = "other"
			if isKernelThread(dir) {
				r.unit = "kernel"
			}
		}
		out = append(out, r)
	}
	return out
}

/* parseStat reads /proc/<pid>/stat: the command is in parentheses and may
 * hold spaces and parentheses itself, so the fields are counted from the
 * last ")". key is the start time, so a pid used again is a new process. */
func parseStat(s string, page int64) (procRead, bool) {
	open, close := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open < 0 || close < open {
		return procRead{}, false
	}
	f := strings.Fields(s[close+1:])
	// f[0] is field 3 (state); utime 14, stime 15, starttime 22, rss 24.
	if len(f) < 22 {
		return procRead{}, false
	}
	ut, _ := strconv.ParseUint(f[11], 10, 64)
	st, _ := strconv.ParseUint(f[12], 10, 64)
	rss, _ := strconv.ParseInt(f[21], 10, 64)
	return procRead{comm: s[open+1 : close], ticks: ut + st, rss: rss * page, key: f[19]}, true
}

// isKernelThread: a kernel thread has no command line.
func isKernelThread(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "cmdline"))
	return err == nil && len(b) == 0
}

/* unitOf is the unit a process runs in, from its cgroup: the first
 * .service or .scope on its path ("0::/system.slice/panel-jellyfin.service/
 * libpod-payload-…" is panel-jellyfin.service); "session" for a person's
 * login (user.slice); "" at the root, where the kernel's threads are. */
func unitOf(cgroup string) string {
	path := ""
	for _, line := range strings.Split(cgroup, "\n") {
		if p, ok := strings.CutPrefix(line, "0::"); ok {
			path = p
			break
		}
	}
	if path == "" || path == "/" {
		return ""
	}
	if strings.HasPrefix(path, "/user.slice") {
		return "session"
	}
	for _, part := range strings.Split(path, "/") {
		if strings.HasSuffix(part, ".service") || strings.HasSuffix(part, ".scope") {
			return part
		}
	}
	return "other"
}

// Read looks at every process, and says what each unit uses.
func (p *Procs) Read() []Group {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.defaults()
	now := p.now()
	/* Nothing to compare with, or a look too old to mean anything now: a
	 * second look half a second on. */
	if p.last == nil || now.Sub(p.lastT) > time.Minute {
		p.remember(p.read(), now)
		time.Sleep(500 * time.Millisecond)
		now = p.now()
	}
	cur := p.read()
	span := now.Sub(p.lastT).Seconds() * p.Hz * float64(p.NCPU)
	groups := map[string]*Group{}
	for _, r := range cur {
		g := groups[r.unit]
		if g == nil {
			g = &Group{Unit: r.unit, Name: p.groupName(r.unit)}
			groups[r.unit] = g
		}
		cpu := 0.0
		if was, ok := p.last[r.key]; ok && r.ticks >= was && span > 0 {
			cpu = float64(r.ticks-was) / span * 100
		}
		g.CPU += cpu
		g.Mem += r.rss
		g.Count++
		g.Procs = append(g.Procs, Proc{PID: r.pid, Command: r.comm, User: p.User(r.uid), CPU: round1(cpu), Mem: r.rss})
	}
	p.remember(cur, now)
	out := make([]Group, 0, len(groups))
	for _, g := range groups {
		g.CPU = round1(g.CPU)
		sort.Slice(g.Procs, func(i, j int) bool {
			if g.Procs[i].CPU != g.Procs[j].CPU {
				return g.Procs[i].CPU > g.Procs[j].CPU
			}
			return g.Procs[i].Mem > g.Procs[j].Mem
		})
		if len(g.Procs) > 20 {
			g.Procs = g.Procs[:20]
		}
		if g.Unit == "kernel" || g.Unit == "session" || g.Unit == "other" {
			g.Unit = ""
		}
		out = append(out, *g)
	}
	// Busiest first; then by memory, then by name, so the order holds still.
	sort.Slice(out, func(i, j int) bool {
		if out[i].CPU != out[j].CPU {
			return out[i].CPU > out[j].CPU
		}
		if out[i].Mem != out[j].Mem {
			return out[i].Mem > out[j].Mem
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > 30 {
		out = out[:30]
	}
	return out
}

func (p *Procs) remember(rs []procRead, at time.Time) {
	p.last = make(map[string]uint64, len(rs))
	for _, r := range rs {
		p.last[r.key] = r.ticks
	}
	p.lastT = at
}

func round1(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }

// knownUnits are the system's services, in words.
var knownUnits = map[string]string{
	"panel.service":             "The panel",
	"smbd.service":              "Shares (Samba)",
	"nmbd.service":              "Shares, names (Samba)",
	"wsdd2.service":             "Found by Windows (wsdd2)",
	"dnsmasq.service":           "DNS and DHCP (dnsmasq)",
	"ssh.service":               "SSH",
	"systemd-journald.service":  "The system's log (journald)",
	"systemd-udevd.service":     "Devices (udev)",
	"systemd-logind.service":    "Sign-ins (logind)",
	"systemd-timesyncd.service": "The clock (timesyncd)",
	"dbus.service":              "The system bus (dbus)",
	"cron.service":              "Scheduled jobs (cron)",
	"hostapd.service":           "Wi-Fi (hostapd)",
	"init.scope":                "systemd",
}

func (p *Procs) groupName(unit string) string {
	switch unit {
	case "kernel":
		return "The kernel"
	case "session":
		return "People signed in (SSH)"
	case "other":
		return "Other"
	}
	if p.Name != nil {
		if n := p.Name(unit); n != "" {
			return n
		}
	}
	if n, ok := knownUnits[unit]; ok {
		return n
	}
	switch {
	case strings.HasPrefix(unit, "panel-scrub@"):
		return "A disk's monthly check"
	case strings.HasPrefix(unit, "panel-nas-"):
		return "A disk's mirror work"
	case strings.HasPrefix(unit, "wg-quick@"):
		return "The VPN tunnel"
	case strings.HasPrefix(unit, "ifup@"):
		return "A network port (ifup)"
	}
	return strings.TrimSuffix(unit, ".service")
}
