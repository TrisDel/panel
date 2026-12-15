package server

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"

	"panel/internal/dnsmasqconf"

	"panel/internal/broker/proto"
)

// BlocklistConfig configures the blocklist verbs.
type BlocklistConfig struct {
	// Dir is where panel-api writes the lists, one file per list (x.conf;
	// x.conf.paused while the household page lets ads through).
	Dir string
	// File is the one file dnsmasq reads them from (servers-file), put
	// together here from Dir (1.126.0). Empty: the dnsmasqconf default.
	File string
	// DnsmasqPath is the binary, for the reload signal's sanity check.
	DnsmasqPath string
	Logger      *log.Logger
	Auditor     *Auditor
	/* Upstream is the plain servers to put in File beside the blocked
	 * names (1.127.0): encrypted DNS's fallback while it does not answer.
	 * Nil, or empty: none. */
	Upstream func() []string
	/* Lists, when Unbound answers DNS (1.201.0), has it read the blocked
	 * names instead of signalling dnsmasq. */
	Lists func(ctx context.Context) (int, error)
}

// upstreamOf is cfg.Upstream's answer, or none.
func (cfg BlocklistConfig) upstreamOf() []string {
	if cfg.Upstream == nil {
		return nil
	}
	return cfg.Upstream()
}

/* ReloadBlocklists puts File together again and signals dnsmasq: what the
 * reload verb does, and encrypted DNS when it changes over (1.127.0). */
func ReloadBlocklists(cfg BlocklistConfig) (int, error) {
	if cfg.Dir == "" {
		return 0, fmt.Errorf("no blocklist directory is configured")
	}
	if cfg.File == "" {
		cfg.File = dnsmasqconf.Default("", "").BlocklistFile
	}
	n, err := AssembleServers(cfg.Dir, cfg.File, cfg.upstreamOf())
	if err != nil {
		return 0, fmt.Errorf("the blocked names could not be written: %w", err)
	}
	if BehindUnbound() && cfg.Lists != nil {
		return cfg.Lists(context.Background())
	}
	/* Every dnsmasq, not one (1.200.1). Since 1.198.0 there are two --
	 * the home's and the Isolated and Guest networks' -- both reading this
	 * file, and both parents. This took whichever /proc listed first: a
	 * list switched on, or encrypted DNS's fallback put in, reached the
	 * networks' resolver half the time and the home's never, until the
	 * next change happened to land on it. */
	pids, err := findDnsmasqParents("/proc")
	if err != nil {
		return n, err
	}
	for _, pid := range pids {
		if err := syscall.Kill(pid, syscall.SIGHUP); err != nil {
			return n, fmt.Errorf("could not signal dnsmasq (%d): %w", pid, err)
		}
	}
	return n, nil
}

/* RegisterBlocklistVerbs adds the one blocklist operation that needs
 * privilege: asking dnsmasq to re-read its lists.
 *
 * # WHY THERE IS ONLY ONE VERB HERE
 *
 * 1.15.2 added three -- write, remove and reload -- on the reasoning that
 * the blocklist files live somewhere only root can write. That was wrong:
 * they live under /var/db/panel, which `_panel` owns, and panel-api writes
 * them directly. The write and remove verbs were called by nothing and are
 * gone; leaving them would have been a second, unused way to do something
 * the api already does, which is how two paths come to disagree.
 *
 * Signalling dnsmasq is different. The daemon runs as root, panel-api does
 * not, and a signal is not a file -- so this is the one part of the job
 * that has to cross the tier boundary, and the only part left here.
 *
 * # WHY THIS IS NOT ON COMMIT-CONFIRM
 *
 * A blocklist change cannot cut somebody off from the panel. The worst it
 * does is block a name that should not be blocked, which is visible and
 * reversible from the same page -- unlike a firewall rule, where the
 * failure removes the means of undoing it. Same reasoning as connection
 * sharing at 1.12.1.
 */
func RegisterBlocklistVerbs(reg *Registry, cfg BlocklistConfig) error {
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	if cfg.File == "" {
		cfg.File = dnsmasqconf.Default("", "").BlocklistFile
	}
	/* Put together at start, so the file is there -- and current -- for
	 * the dnsmasq that a model render (re)starts. */
	/* Only where dnsmasq's directory is: a machine that is not a router
	 * may have no dnsmasq at all, and a /etc/dnsmasq.d made here would
	 * read as one being installed. */
	if _, statErr := os.Stat(filepath.Dir(cfg.File)); cfg.Dir != "" && statErr == nil {
		if n, err := AssembleServers(cfg.Dir, cfg.File, cfg.upstreamOf()); err != nil {
			cfg.Logger.Printf("WARNING: the blocked names could not be put together for dnsmasq: %v", err)
		} else {
			cfg.Logger.Printf("blocklists: %d names for dnsmasq in %s", n, cfg.File)
		}
	}
	/* Put the lists together and ask dnsmasq to re-read them.
	 *
	 * SIGHUP re-reads a servers-file and clears the cache; it does NOT
	 * re-read conf-dir, which is where the lists were until 1.126.0 (see
	 * dnsmasqconf's BlocklistFile: 1.12.0's note said otherwise, and a
	 * list switched off stayed blocked until dnsmasq restarted). No
	 * restart, so DHCP keeps answering and nothing is interrupted.
	 *
	 * The cache clear is wanted here rather than tolerated: a name that
	 * has just been blocked would otherwise keep resolving from cache
	 * until its TTL expired.
	 */
	reg.Add(&Verb{
		Name:    "dns.blocklist.reload",
		Module:  "dns",
		Summary: "Ask the resolver to re-read the blocklists.",
		Mutates: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			n, err := ReloadBlocklists(cfg)
			if err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			return map[string]any{"ok": true, "names": n}, nil
		},
	})

	return nil
}

var assembleMu sync.Mutex

// blockName is a name as a servers-file may carry it: nothing that ends a
// line or a directive.
var blockName = regexp.MustCompile(`^[A-Za-z0-9_](?:[A-Za-z0-9_.-]{0,252}[A-Za-z0-9_])?$`)

/* AssembleBlocklists writes every list in dir (x.conf -- not x.conf.paused,
 * which the household page has set aside) into file as one sorted set of
 * `server=/name/` lines, each name once. Written beside and renamed into
 * place, world-readable: dnsmasq reads it on SIGHUP as its own account.
 * A missing dir is no lists. Returns how many names. */
func AssembleBlocklists(dir, file string) (int, error) { return AssembleServers(dir, file, nil) }

// upstreamRE is a plain server as dnsmasq takes it: an address, maybe a port.
var upstreamRE = regexp.MustCompile(`^[0-9A-Fa-f.:]{2,45}(#[0-9]{1,5})?$`)

/* AssembleServers is AssembleBlocklists with plain servers first (1.127.0):
 * `server=<address>` for each of upstream, which dnsmasq asks besides
 * those in its configuration until the file is written without them. */
func AssembleServers(dir, file string, upstream []string) (int, error) {
	seen := map[string]bool{}
	lists, err := filepath.Glob(filepath.Join(dir, "*.conf"))
	if err != nil {
		return 0, err
	}
	for _, l := range lists {
		f, err := os.Open(l)
		if err != nil {
			return 0, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 64*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			// panel-api writes address=/name/; server=/name/ is taken too.
			rest, ok := strings.CutPrefix(line, "address=/")
			if !ok {
				rest, ok = strings.CutPrefix(line, "server=/")
			}
			if !ok {
				continue
			}
			name, tail, closed := strings.Cut(rest, "/")
			if !closed || tail != "" || !blockName.MatchString(name) {
				continue
			}
			seen[strings.ToLower(name)] = true
		}
		err = sc.Err()
		f.Close()
		if err != nil {
			return 0, fmt.Errorf("%s: %w", filepath.Base(l), err)
		}
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)

	/* Its mode given at creation (0644; the broker's umask is systemd's
	 * 022), never changed after: the broker may not chmod (pledge). One
	 * at a time, so the neighbour's name can be fixed. */
	assembleMu.Lock()
	defer assembleMu.Unlock()
	next := filepath.Join(filepath.Dir(file), ".panel-blocked.new")
	os.Remove(next)
	tmp, err := os.OpenFile(next, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return 0, err
	}
	defer os.Remove(next)
	w := bufio.NewWriter(tmp)
	fmt.Fprintf(w, "# Blocked names, %d, put together by the panel from its lists. Replaced on every change.\n", len(names))
	for _, u := range upstream {
		if !upstreamRE.MatchString(u) {
			continue
		}
		fmt.Fprintf(w, "# Encrypted DNS is not answering: the plain servers meanwhile.\nserver=%s\n", u)
	}
	for _, n := range names {
		fmt.Fprintf(w, "server=/%s/\n", n)
	}
	if err := w.Flush(); err != nil {
		tmp.Close()
		return 0, err
	}
	if err := tmp.Close(); err != nil {
		return 0, err
	}
	if err := os.Rename(tmp.Name(), file); err != nil {
		return 0, err
	}
	return len(names), nil
}

/* findDnsmasqParents finds every parent dnsmasq: one per instance.
 *
 * The same problem the DNS module solved at 1.10.0 and for the same
 * reason: there is no pid file it can rely on, and dnsmasq runs more
 * than one process -- signalling a child does nothing, silently. A parent
 * is one whose own parent is not also dnsmasq. Since 1.198.0 there are two
 * instances (the networks' runs as panel-networks-dns), and both read the
 * blocked names. Sorted, so the order is the same every time.
 */
func findDnsmasqParents(proc string) ([]int, error) {
	entries, err := os.ReadDir(proc)
	if err != nil {
		return nil, err
	}
	pids := map[int]bool{}
	ppids := map[int]int{}
	for _, e := range entries {
		var pid int
		if _, err := fmt.Sscanf(e.Name(), "%d", &pid); err != nil {
			continue
		}
		comm, err := os.ReadFile(filepath.Join(proc, e.Name(), "comm"))
		if err != nil || strings.TrimSpace(string(comm)) != "dnsmasq" {
			continue
		}
		pids[pid] = true
		ppids[pid] = parentPIDIn(proc, pid)
	}
	if len(pids) == 0 {
		return nil, fmt.Errorf("dnsmasq is not running")
	}
	var out []int
	for pid := range pids {
		if !pids[ppids[pid]] {
			out = append(out, pid)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("could not tell which dnsmasq process is the parent")
	}
	sort.Ints(out)
	return out, nil
}

// parentPID reads a process's ppid, searching back from the last ')'
// because the executable name is bracketed and may contain spaces.
func parentPID(pid int) int { return parentPIDIn("/proc", pid) }

func parentPIDIn(proc string, pid int) int {
	b, err := os.ReadFile(filepath.Join(proc, fmt.Sprint(pid), "stat"))
	if err != nil {
		return 0
	}
	s := string(b)
	close := strings.LastIndex(s, ")")
	if close < 0 || close+2 >= len(s) {
		return 0
	}
	fields := strings.Fields(s[close+2:])
	if len(fields) < 2 {
		return 0
	}
	var n int
	fmt.Sscanf(fields[1], "%d", &n)
	return n
}
