package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/dnsmasqconf"
	"panel/internal/netzones"
	"panel/internal/unboundconf"
)

/* Unbound in front of dnsmasq (1.201.0; internal/unboundconf, decisions
 * 410-415). Where Unbound is installed and Router is on, Unbound answers
 * the networks' DNS and blocks; dnsmasq hands out addresses and answers the
 * home's names behind it, on unboundconf.BackPort; the Isolated and Guest
 * networks' dnsmasq only hands out addresses.
 *
 * Switching over is the one moment both want port 53, so it is done in an
 * order: dnsmasq leaves it, then Unbound takes it, and is asked once it
 * says it is up. If it does not answer, everything goes back -- dnsmasq on
 * 53 as before -- and the panel tries again in half an hour. Going back the
 * other way (Router off, Unbound removed, panel.conf's dns_resolver =
 * dnsmasq) is the same steps reversed.
 *
 * Unbound runs as Debian's own service. The panel writes its part of the
 * configuration (/etc/unbound/unbound.conf.d/panel.conf) and the blocked
 * names (/etc/unbound/panel-blocked.rpz) through commands run outside the
 * broker's sandbox, which does not reach /etc/unbound. */

// behindUnbound is whether Unbound answers DNS now: dnsmasq on BackPort, the networks' DHCP only.
var behindUnbound atomic.Bool

// BehindUnbound says whether Unbound answers DNS now.
func BehindUnbound() bool { return behindUnbound.Load() }

/* UnboundWasOn sets where things stand at start, before anything renders
 * dnsmasq: the panel's file is there, so it was on when the machine
 * stopped and Unbound has started with it. The resolver checks again. */
func UnboundWasOn(confPath string, want bool) {
	b, err := os.ReadFile(confPath)
	behindUnbound.Store(want && err == nil && bytes.Contains(b, []byte("Written by the panel")))
}

// ResolverConfig is what the resolver works with. Tests replace all of it.
type ResolverConfig struct {
	// Want: panel.conf lets it, and Unbound is installed.
	Want func() bool
	// Routing: Router is on.
	Routing func() bool
	// Model is the DNS settings.
	Model func() (dnsmasqconf.Config, error)
	// Home is the home network: the router's address on it and its prefix.
	Home func() (netip.Addr, netip.Prefix, bool)
	// Networks are the Isolated and Guest networks on.
	Networks func() []netzones.Network
	// LeaseFiles are dnsmasq's leases (the home's, the networks'), to find the devices let through.
	LeaseFiles []string
	// SelfNames are this machine's own names ("panel" and its hostname).
	SelfNames []string
	// BlocklistDir is where the lists are (x.conf, x.conf.paused).
	BlocklistDir string
	// StateDir is where files are made before they are put in place.
	StateDir                   string
	ConfPath, RPZPath, LogPath string
	// LogGroup is the DNS module's account, which reads the log.
	LogGroup string
	// DnsmasqChanged renders dnsmasq again (on or off BackPort) and restarts it when it changed.
	DnsmasqChanged func() error
	// NetworksChanged renders the networks' resolver again.
	NetworksChanged func(ctx context.Context)
	// Run runs a command as root, outside the sandbox; its output.
	Run func(ctx context.Context, argv []string) (string, error)
	// Probe asks Unbound one question on 127.0.0.1; nil: an answer came.
	Probe   func(ctx context.Context) error
	Threads int
	// CertBundle is the CA file for DoT ("" Unbound's own way to the system's).
	CertBundle string
	Every      time.Duration
	Logger     *log.Logger
	Now        func() time.Time
}

// Resolver keeps Unbound as the settings say.
type Resolver struct {
	cfg  ResolverConfig
	mu   sync.Mutex // one reconcile at a time
	kick chan struct{}

	applied  string // the configuration in place, without its header
	rpzSum   [32]byte
	rpzNames int
	paused   *bool // the RPZ switched off, as last told
	failedAt time.Time
	problem  string
	since    time.Time
	quieted  bool            // an Unbound the panel does not use has been stopped
	unknown  map[string]bool // optional keywords this Unbound refused, left out since
	anchorOK bool            // the root key is in place, so DNSSEC can be checked
	anchorAt time.Time       // when it was last looked for, while missing
}

/* The root key (1.201.3). Debian's unbound reads it from
 * /var/lib/unbound/root.key, which its unit's helper copies from
 * dns-root-data -- a package unbound only Recommends, and panel installs
 * without recommends. Without the key the validator won't load and
 * Unbound won't start ("fatal error: failed to init modules"), so the key
 * is put in place before a switch, and where it can't be, DNSSEC goes
 * unchecked rather than DNS going without Unbound. */
const (
	rootKey       = "/var/lib/unbound/root.key"
	rootKeySource = "/usr/share/dns/root.key"
)

// anchorReady puts the root key in place if it can; whether it is there. Looked for again every ten minutes while missing.
func (r *Resolver) anchorReady(ctx context.Context) bool {
	if r.anchorOK {
		return true
	}
	if !r.anchorAt.IsZero() && r.cfg.Now().Sub(r.anchorAt) < 10*time.Minute {
		return false
	}
	r.anchorAt = r.cfg.Now()
	script := strings.Join([]string{
		"k=" + rootKey,
		"if [ ! -s \"$k\" ] && [ -s " + rootKeySource + " ]; then install -D -m 0644 -o unbound -g unbound " + rootKeySource + " \"$k\"; fi",
		"test -s \"$k\"",
	}, "\n")
	if _, err := r.cfg.Run(ctx, []string{"/bin/sh", "-c", script}); err != nil {
		r.cfg.Logger.Printf("WARNING: Unbound has no root key (%s, from the dns-root-data package), so it doesn't check DNSSEC for now", rootKey)
		return false
	}
	r.anchorOK = true
	return true
}

// withAnchor is c, with DNSSEC checked only where the root key is there.
func (r *Resolver) withAnchor(ctx context.Context, c unboundconf.Config) unboundconf.Config {
	if c.Validate && !r.anchorReady(ctx) {
		c.Validate = false
	}
	return c
}

// startError is what Unbound itself said when it stopped: it writes to its own file once it has its ports, not to the journal.
func (r *Resolver) startError(ctx context.Context) string {
	out, err := r.cfg.Run(ctx, []string{"/bin/sh", "-c", "tail -n 300 " + netzones.Shell(r.cfg.LogPath) + " 2>/dev/null | grep -E 'fatal error:|error:' | tail -n 3"})
	if err != nil {
		return ""
	}
	var said []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if _, rest, ok := strings.Cut(l, "] "); ok {
			l = rest
		}
		if l = strings.TrimSpace(l); l != "" {
			said = append(said, l)
		}
	}
	return strings.Join(said, "; ")
}

// retryAfter is how long after a failed switch it is tried again.
const retryAfter = 30 * time.Minute

// NewResolver makes it; Run keeps it.
func NewResolver(cfg ResolverConfig) *Resolver {
	if cfg.Every == 0 {
		cfg.Every = 30 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.ConfPath == "" {
		cfg.ConfPath = unboundconf.ConfPath
	}
	if cfg.RPZPath == "" {
		cfg.RPZPath = unboundconf.RPZPath
	}
	if cfg.LogPath == "" {
		cfg.LogPath = unboundconf.LogPath
	}
	if cfg.Probe == nil {
		cfg.Probe = func(ctx context.Context) error { return probeAnswers(ctx, "127.0.0.1:53") }
	}
	if cfg.Threads == 0 {
		cfg.Threads = 1
	}
	return &Resolver{cfg: cfg, kick: make(chan struct{}, 1), since: cfg.Now()}
}

// Kick has it look now rather than at the next tick.
func (r *Resolver) Kick() {
	if r == nil {
		return
	}
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// Run looks every Every, and when kicked, until ctx ends.
func (r *Resolver) Run(ctx context.Context) {
	t := time.NewTicker(r.cfg.Every)
	defer t.Stop()
	for {
		r.Reconcile(ctx)
		/* The networks' resolver checked on each look too (1.207.0): its
		 * file as Unbound's being on or off says, made again if not. */
		if r.cfg.NetworksChanged != nil {
			r.cfg.NetworksChanged(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-r.kick:
		}
	}
}

// Reconcile makes Unbound as the settings say: switched over, kept up to date, or switched back.
func (r *Resolver) Reconcile(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	want := r.cfg.Want() && r.cfg.Routing()
	if want && !BehindUnbound() && !r.failedAt.IsZero() && r.cfg.Now().Sub(r.failedAt) < retryAfter {
		want = false
	}
	if !want {
		if BehindUnbound() {
			r.switchBack(ctx, "")
		} else if !r.quieted {
			/* Installed and not used -- Router off, or not switched over
			 * yet: Debian starts it at boot on loopback's port 53, which
			 * dnsmasq wants when Router is switched on. */
			r.cfg.Run(ctx, []string{"systemctl", "disable", "--now", "unbound"})
			r.quieted = true
		}
		return
	}
	r.quieted = false
	conf, err := r.config()
	if err != nil {
		r.say("Unbound could not be set up: %v", err)
		return
	}
	if BehindUnbound() {
		if err := r.update(ctx, conf); err != nil {
			r.say("Unbound could not be brought up to date: %v", err)
		}
		return
	}
	r.switchOver(ctx, conf)
}

func (r *Resolver) say(f string, a ...any) {
	msg := fmt.Sprintf(f, a...)
	if msg != r.problem {
		r.cfg.Logger.Printf("WARNING: %s", msg)
	}
	r.problem = msg
}

// config is Unbound's part for the settings and the networks as they are now.
func (r *Resolver) config() (unboundconf.Config, error) {
	m, err := r.cfg.Model()
	if err != nil {
		return unboundconf.Config{}, err
	}
	addr, prefix, ok := r.cfg.Home()
	if !ok {
		return unboundconf.Config{}, errors.New("the home network's address is not known yet")
	}
	c := unboundconf.Config{
		Networks:    []unboundconf.Network{{ID: "home", Addr: addr, Prefix: prefix, Home: true}},
		HomeDomain:  m.HomeDomain(),
		LogQueries:  m.LogQueries,
		MinCacheTTL: m.MinCacheTTLSeconds(),
		RPZFile:     r.cfg.RPZPath,
		LogFile:     r.cfg.LogPath,
		Threads:     r.cfg.Threads,
		CertBundle:  r.cfg.CertBundle,
	}
	for _, n := range r.cfg.Networks() {
		a, err := netip.ParseAddr(n.Addr)
		if err != nil || !n.On {
			continue
		}
		c.Networks = append(c.Networks, unboundconf.Network{ID: n.ID, Addr: a, Prefix: n.Prefix()})
	}
	switch {
	case m.Encrypted:
		c.Upstream, c.Validate = unboundconf.Upstream{TLS: true}, true
	case len(m.Upstreams) > 0:
		for _, u := range m.Upstreams {
			c.Upstream.Plain = append(c.Upstream.Plain, strings.Replace(u, "#", "@", 1))
		}
		/* Servers chosen by hand may not pass DNSSEC's records on, and a
		 * validator then fails every answer: the old resolver did not check. */
		c.Validate = false
	default:
		c.Validate = true // Unbound asks the internet's own servers itself
	}
	names := map[string]bool{}
	for _, n := range r.cfg.SelfNames {
		names[strings.ToLower(n)] = true
	}
	for _, n := range m.LocalNames {
		names[strings.ToLower(strings.TrimSuffix(n.Name, "."))] = true
	}
	for n := range names {
		c.HomeNames = append(c.HomeNames, n)
	}
	sort.Strings(c.HomeNames)
	c.OptOuts = r.exemptAddrs()
	return c, nil
}

// body is a rendered file without its first two lines (when it was written).
func body(s string) string {
	for i := 0; i < 2; i++ {
		if j := strings.IndexByte(s, '\n'); j >= 0 {
			s = s[j+1:]
		}
	}
	return s
}

// put writes data to a file of the state directory, then puts it at dst as root.
func (r *Resolver) put(ctx context.Context, name string, data []byte, dst string) error {
	src := filepath.Join(r.cfg.StateDir, name)
	if err := os.WriteFile(src, data, 0o644); err != nil {
		return err
	}
	defer os.Remove(src)
	if out, err := r.cfg.Run(ctx, []string{"install", "-D", "-m", "0644", src, dst}); err != nil {
		return fmt.Errorf("%s: %s", dst, strings.TrimSpace(out))
	}
	return nil
}

/* lists are the blocked names of every list, and whether they are all set
 * aside (the household page's pause): set aside, the names stay loaded and
 * the zone is switched off, so letting ads through again is instant. */
func (r *Resolver) lists() ([]string, bool, error) {
	seen := map[string]bool{}
	live, _ := filepath.Glob(filepath.Join(r.cfg.BlocklistDir, "*.conf"))
	paused, _ := filepath.Glob(filepath.Join(r.cfg.BlocklistDir, "*.conf.paused"))
	for _, l := range append(live, paused...) {
		if err := readBlockedNames(l, seen); err != nil {
			return nil, false, err
		}
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	return names, len(live) == 0 && len(paused) > 0, nil
}

/* syncRPZ puts the blocked names in place when they changed, and has a
 * running Unbound read them again (reload: whether it is running); and
 * switches the zone off or on for the household page's pause. */
func (r *Resolver) syncRPZ(ctx context.Context, reload bool) (int, error) {
	names, paused, err := r.lists()
	if err != nil {
		return 0, err
	}
	var buf bytes.Buffer
	n, err := unboundconf.WriteRPZ(&buf, names, 0)
	if err != nil {
		return 0, err
	}
	sum := sha256.Sum256(buf.Bytes())
	if sum != r.rpzSum {
		buf.Reset()
		unboundconf.WriteRPZ(&buf, names, uint32(r.cfg.Now().Unix()))
		if err := r.put(ctx, "unbound-blocked.rpz", buf.Bytes(), r.cfg.RPZPath); err != nil {
			return 0, err
		}
		if reload {
			if out, err := r.cfg.Run(ctx, []string{"unbound-control", "auth_zone_reload", unboundconf.RPZName}); err != nil {
				return 0, fmt.Errorf("unbound-control auth_zone_reload: %s", strings.TrimSpace(out))
			}
			r.paused = nil // a reloaded zone is on
		}
		r.rpzSum, r.rpzNames = sum, n
	}
	if reload && (r.paused == nil || *r.paused != paused) {
		verb := map[bool]string{true: "rpz_disable", false: "rpz_enable"}[paused]
		if out, err := r.cfg.Run(ctx, []string{"unbound-control", verb, unboundconf.RPZName}); err != nil {
			return n, fmt.Errorf("unbound-control %s: %s", verb, strings.TrimSpace(out))
		}
		r.paused = &paused
	}
	return n, nil
}

// prepareLog makes the lookups' file Unbound's to write and the DNS module's to read, and lets AppArmor agree.
func (r *Resolver) prepareLog(ctx context.Context) {
	group := r.cfg.LogGroup
	if group == "" {
		group = "unbound"
	}
	script := strings.Join([]string{
		"set -e",
		"install -d -m 0755 -o unbound -g unbound " + netzones.Shell(filepath.Dir(r.cfg.LogPath)),
		"touch " + netzones.Shell(r.cfg.LogPath),
		"chown unbound:" + netzones.Shell(group) + " " + netzones.Shell(r.cfg.LogPath) + " 2>/dev/null || chown unbound " + netzones.Shell(r.cfg.LogPath),
		"chmod 0640 " + netzones.Shell(r.cfg.LogPath),
		/* Debian's AppArmor profile lets Unbound write only its own
		 * directories; its local file is where an administrator adds one. */
		"if [ -d /etc/apparmor.d/local ]; then",
		"  f=/etc/apparmor.d/local/usr.sbin.unbound",
		"  grep -qF " + netzones.Shell(r.cfg.LogPath) + " \"$f\" 2>/dev/null || printf '  %s rw,\\n' " + netzones.Shell(r.cfg.LogPath) + " >> \"$f\"",
		"  if command -v apparmor_parser >/dev/null && [ -f /etc/apparmor.d/usr.sbin.unbound ]; then apparmor_parser -r /etc/apparmor.d/usr.sbin.unbound 2>/dev/null || true; fi",
		"fi",
	}, "\n")
	if out, err := r.cfg.Run(ctx, []string{"/bin/sh", "-c", script}); err != nil {
		r.cfg.Logger.Printf("WARNING: Unbound's lookups' file could not be made ready: %s", strings.TrimSpace(out))
	}
}

// writeConf checks c's file with Unbound's own checker and puts it in place; whether it changed.
func (r *Resolver) writeConf(ctx context.Context, c unboundconf.Config) (bool, error) {
	text, err := c.Render(r.cfg.Now())
	if err != nil {
		return false, err
	}
	if body(text) == r.applied {
		return false, nil
	}
	cand := filepath.Join(r.cfg.StateDir, "unbound-candidate.conf")
	defer os.Remove(cand)
	var written string
	for {
		written = unboundconf.Without(text, r.unknown)
		if err := os.WriteFile(cand, []byte(written), 0o644); err != nil {
			return false, err
		}
		out, err := r.cfg.Run(ctx, []string{"unbound-checkconf", cand})
		if err == nil {
			break
		}
		/* An older Unbound (1.201.1): a setting it doesn't know and the file
		 * can do without is left out, and the rest checked again. */
		k := unboundconf.Unknown(out)
		if !unboundconf.Optional[k] || r.unknown[k] {
			return false, fmt.Errorf("Unbound refuses the configuration: %s", strings.TrimSpace(out))
		}
		if r.unknown == nil {
			r.unknown = map[string]bool{}
		}
		r.unknown[k] = true
		r.cfg.Logger.Printf("This Unbound doesn't know %q; panel leaves it out", k)
	}
	if err := r.put(ctx, "unbound-panel.conf", []byte(written), r.cfg.ConfPath); err != nil {
		return false, err
	}
	r.applied = body(text)
	return true, nil
}

// update keeps a running Unbound as the settings say: the lists, then the file.
func (r *Resolver) update(ctx context.Context, c unboundconf.Config) error {
	c = r.withAnchor(ctx, c)
	if _, err := r.syncRPZ(ctx, true); err != nil {
		return err
	}
	changed, err := r.writeConf(ctx, c)
	if err != nil || !changed {
		return err
	}
	if out, err := r.cfg.Run(ctx, []string{"unbound-control", "reload_keep_cache"}); err != nil {
		return fmt.Errorf("unbound-control reload_keep_cache: %s", strings.TrimSpace(out))
	}
	r.paused = nil // a reload switches the zone on; the next look puts the pause back
	r.cfg.Logger.Printf("Unbound's settings changed; reloaded, its cache kept")
	_, err = r.syncRPZ(ctx, true)
	return err
}

// switchOver hands DNS from dnsmasq to Unbound, or puts it all back.
func (r *Resolver) switchOver(ctx context.Context, c unboundconf.Config) {
	r.applied, r.rpzSum, r.paused = "", [32]byte{}, nil
	/* The log's directory before the check (1.201.2): unbound-checkconf
	 * refuses a logfile whose directory isn't there, and Debian's package
	 * doesn't make /var/log/unbound. */
	r.prepareLog(ctx)
	c = r.withAnchor(ctx, c)
	n, err := r.syncRPZ(ctx, false)
	if err == nil {
		_, err = r.writeConf(ctx, c)
	}
	if err != nil {
		r.failedAt = r.cfg.Now()
		r.say("Unbound could not be set up, so dnsmasq goes on answering DNS: %v", err)
		return
	}
	// dnsmasq leaves 53, and the networks' resolver too; then Unbound takes it.
	behindUnbound.Store(true)
	if err := r.cfg.DnsmasqChanged(); err != nil {
		r.switchBack(ctx, "dnsmasq would not move behind Unbound: "+err.Error())
		return
	}
	if r.cfg.NetworksChanged != nil {
		r.cfg.NetworksChanged(ctx)
	}
	r.cfg.Run(ctx, []string{"systemctl", "enable", "unbound"})
	if out, err := r.cfg.Run(ctx, []string{"systemctl", "restart", "unbound"}); err != nil {
		why := r.startError(ctx)
		if why == "" {
			why = strings.TrimSpace(out)
		}
		r.switchBack(ctx, "Unbound would not start: "+why)
		return
	}
	deadline := r.cfg.Now().Add(60 * time.Second)
	var perr error
	for {
		pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		perr = r.cfg.Probe(pctx)
		cancel()
		if perr == nil || r.cfg.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		time.Sleep(time.Second)
	}
	if perr != nil {
		why := perr.Error()
		if said := r.startError(ctx); said != "" {
			why += " (Unbound said: " + said + ")"
		}
		r.switchBack(ctx, "Unbound started and did not answer: "+why)
		return
	}
	if _, err := r.syncRPZ(ctx, true); err != nil {
		r.cfg.Logger.Printf("WARNING: %v", err)
	}
	// dnscrypt-proxy's work is Unbound's now.
	r.cfg.Run(ctx, []string{"systemctl", "disable", "--now", "dnscrypt-proxy.service", "dnscrypt-proxy.socket"})
	r.failedAt, r.problem, r.since = time.Time{}, "", r.cfg.Now()
	r.cfg.Logger.Printf("Unbound answers DNS now, %d names blocked; dnsmasq hands out addresses and answers the home's names behind it", n)
}

// switchBack hands DNS back to dnsmasq on 53; why is the failure, or "" when it is wanted.
func (r *Resolver) switchBack(ctx context.Context, why string) {
	r.cfg.Run(ctx, []string{"systemctl", "disable", "--now", "unbound"})
	r.cfg.Run(ctx, []string{"rm", "-f", r.cfg.ConfPath})
	behindUnbound.Store(false)
	if err := r.cfg.DnsmasqChanged(); err != nil {
		r.cfg.Logger.Printf("WARNING: dnsmasq could not take DNS back: %v", err)
	}
	if r.cfg.NetworksChanged != nil {
		r.cfg.NetworksChanged(ctx)
	}
	r.applied, r.rpzSum, r.paused, r.since = "", [32]byte{}, nil, r.cfg.Now()
	if why != "" {
		r.failedAt = r.cfg.Now()
		r.say("%s; dnsmasq answers DNS again, and Unbound is tried again in half an hour", why)
		return
	}
	r.cfg.Logger.Printf("dnsmasq answers DNS again; Unbound is stopped")
}

/* ReloadLists puts the blocked names in place for Unbound and has it read
 * them, or switches them off or on for the household page. */
func (r *Resolver) ReloadLists(ctx context.Context) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !BehindUnbound() {
		return 0, nil
	}
	return r.syncRPZ(ctx, true)
}

// Status is what the DNS page says about the resolver.
func (r *Resolver) Status() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]any{"unbound": BehindUnbound(), "since": r.since.UTC(), "names": r.rpzNames}
	if r.paused != nil {
		out["paused"] = *r.paused
	}
	if r.problem != "" {
		out["problem"] = r.problem
	}
	return out
}

/* Stats is Unbound's figures, from unbound-control stats_noreset: since it
 * started, totals. */
func (r *Resolver) Stats(ctx context.Context) (map[string]float64, error) {
	if !BehindUnbound() {
		return nil, errors.New("Unbound is not answering DNS here")
	}
	out, err := r.cfg.Run(ctx, []string{"unbound-control", "stats_noreset"})
	if err != nil {
		return nil, fmt.Errorf("unbound-control stats: %s", strings.TrimSpace(out))
	}
	return ParseUnboundStats(out), nil
}

// ParseUnboundStats reads the total.*, num.*, mem.* and time.* lines of stats_noreset.
func ParseUnboundStats(out string) map[string]float64 {
	m := map[string]float64{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if !ok || strings.HasPrefix(k, "thread") || strings.HasPrefix(k, "histogram") {
			continue
		}
		f, err := strconv.ParseFloat(v, 64)
		if err == nil {
			m[k] = f
		}
	}
	return m
}

/* RegisterResolverVerbs adds dns.resolver.status and dns.resolver.stats, for
 * the DNS module. */
func RegisterResolverVerbs(reg *Registry, r *Resolver) {
	reg.Add(&Verb{
		Name: "dns.resolver.status", Module: "dns", HighVolume: true,
		Summary: "Whether Unbound answers DNS, since when, the names it blocks, and what went wrong.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return r.Status(), nil
		},
	})
	reg.Add(&Verb{
		Name: "dns.resolver.stats", Module: "dns", HighVolume: true,
		Summary: "Unbound's figures since it started.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			st, err := r.Stats(ctx)
			if err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			return map[string]any{"ok": true, "stats": st}, nil
		},
	})
}

/* probeAnswers asks addr for localhost's address over UDP and says whether
 * any answer came: Unbound answers that itself, internet or not. */
func probeAnswers(ctx context.Context, addr string) error {
	var d net.Dialer
	c, err := d.DialContext(ctx, "udp", addr)
	if err != nil {
		return err
	}
	defer c.Close()
	if dl, ok := ctx.Deadline(); ok {
		c.SetDeadline(dl)
	}
	id := uint16(time.Now().UnixNano())
	q := binary.BigEndian.AppendUint16(nil, id)
	q = append(q, 0x01, 0x00, 0, 1, 0, 0, 0, 0, 0, 0)
	q = append(q, 9, 'l', 'o', 'c', 'a', 'l', 'h', 'o', 's', 't', 0, 0, 1, 0, 1) // "localhost. A IN"
	if _, err := c.Write(q); err != nil {
		return err
	}
	b := make([]byte, 1500)
	n, err := c.Read(b)
	if err != nil {
		return err
	}
	if n < 4 || binary.BigEndian.Uint16(b) != id {
		return errors.New("an answer to something else")
	}
	return nil
}

// readBlockedNames adds the names of one list file (address=/name/ or server=/name/ lines) to seen.
func readBlockedNames(path string, seen map[string]bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 64*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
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
	if err := sc.Err(); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return nil
}
