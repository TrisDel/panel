package server

import (
	"context"
	"errors"
	"io"
	"log"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/dnsmasqconf"
	"panel/internal/netzones"
)

type resolverFixture struct {
	r        *Resolver
	dir      string
	ran      []string
	want     bool
	probeErr error
	dnsmasq  []bool // BehindUnbound as dnsmasq was rendered, each time
	now      time.Time
	files    map[string]string // what was put where
}

func newResolverFixture(t *testing.T) *resolverFixture {
	t.Helper()
	behindUnbound.Store(false)
	t.Cleanup(func() { behindUnbound.Store(false) })
	f := &resolverFixture{dir: t.TempDir(), want: true, now: time.Date(2026, 10, 29, 9, 0, 0, 0, time.UTC), files: map[string]string{}}
	lists := filepath.Join(f.dir, "lists")
	os.MkdirAll(lists, 0o755)
	os.WriteFile(filepath.Join(lists, "ads.conf"), []byte("address=/doubleclick.net/\naddress=/ads.example/\n"), 0o644)
	f.r = NewResolver(ResolverConfig{
		Want:    func() bool { return f.want },
		Routing: func() bool { return true },
		Model: func() (dnsmasqconf.Config, error) {
			return *dnsmasqconf.Default("lan1", "192.168.50.1"), nil
		},
		Home: func() (netip.Addr, netip.Prefix, bool) {
			return netip.MustParseAddr("192.168.50.1"), netip.MustParsePrefix("192.168.50.0/24"), true
		},
		Networks: func() []netzones.Network {
			return []netzones.Network{{ID: "isolated", On: true, VLAN: 15, Addr: "192.168.15.1"}}
		},
		SelfNames:      []string{"panel", "router"},
		BlocklistDir:   lists,
		StateDir:       f.dir,
		ConfPath:       "/etc/unbound/unbound.conf.d/panel.conf",
		DnsmasqChanged: func() error { f.dnsmasq = append(f.dnsmasq, BehindUnbound()); return nil },
		Run: func(ctx context.Context, argv []string) (string, error) {
			f.ran = append(f.ran, strings.Join(argv, " "))
			if argv[0] == "install" {
				b, _ := os.ReadFile(argv[len(argv)-2])
				f.files[argv[len(argv)-1]] = string(b)
			}
			return "", nil
		},
		Probe:  func(context.Context) error { return f.probeErr },
		Logger: log.New(io.Discard, "", 0),
		Now:    func() time.Time { return f.now },
	})
	return f
}

func (f *resolverFixture) took() string { s := strings.Join(f.ran, "\n"); f.ran = nil; return s }

/* Switched over in order (1.201.0): the names and the file put in place
 * and checked, dnsmasq moved off 53 before Unbound starts, Unbound asked;
 * then kept up to date, the pause, and back again. */
func TestUnboundTakesOverAndGivesBack(t *testing.T) {
	f := newResolverFixture(t)
	ctx := context.Background()
	f.r.Reconcile(ctx)
	ran := f.took()
	if !BehindUnbound() || len(f.dnsmasq) != 1 || !f.dnsmasq[0] {
		t.Fatalf("not switched over: behind %v, dnsmasq %v\n%s", BehindUnbound(), f.dnsmasq, ran)
	}
	order := []string{"/bin/sh -c", "install -D -m 0644", "unbound-checkconf", "systemctl enable unbound", "systemctl restart unbound",
		"unbound-control rpz_enable rpz.panel.", "systemctl disable --now dnscrypt-proxy.service"}
	at := 0
	for _, w := range order {
		i := strings.Index(ran[at:], w)
		if i < 0 {
			t.Fatalf("%q not after what came before:\n%s", w, ran)
		}
		at += i
	}
	rpz := f.files["/etc/unbound/panel-blocked.rpz"]
	if !strings.Contains(rpz, "doubleclick.net CNAME .\n*.doubleclick.net CNAME .\n") {
		t.Errorf("the zone:\n%s", rpz)
	}
	conf := f.files["/etc/unbound/unbound.conf.d/panel.conf"]
	if !strings.Contains(conf, "interface: 192.168.15.1") || !strings.Contains(conf, `name: "panel."`) {
		t.Errorf("the file:\n%s", conf)
	}
	// Nothing changed: nothing done.
	f.r.Reconcile(ctx)
	if got := f.took(); got != "" {
		t.Errorf("done again:\n%s", got)
	}
	// The household page's pause: switched off, not reloaded; and back.
	lists := filepath.Join(f.dir, "lists")
	os.Rename(filepath.Join(lists, "ads.conf"), filepath.Join(lists, "ads.conf.paused"))
	if n, err := f.r.ReloadLists(ctx); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if got := f.took(); got != "unbound-control rpz_disable rpz.panel." {
		t.Errorf("paused:\n%s", got)
	}
	os.Rename(filepath.Join(lists, "ads.conf.paused"), filepath.Join(lists, "ads.conf"))
	f.r.ReloadLists(ctx)
	if got := f.took(); got != "unbound-control rpz_enable rpz.panel." {
		t.Errorf("resumed:\n%s", got)
	}
	// A list changed: put in place and reloaded on its own.
	os.WriteFile(filepath.Join(lists, "more.conf"), []byte("address=/tracker.example/\n"), 0o644)
	f.r.ReloadLists(ctx)
	if got := f.took(); !strings.Contains(got, "unbound-control auth_zone_reload rpz.panel.") || strings.Contains(got, "reload_keep_cache") {
		t.Errorf("a list added:\n%s", got)
	}
	// Not wanted any more: Unbound stopped before dnsmasq takes 53 back.
	f.want = false
	f.r.Reconcile(ctx)
	ran = f.took()
	if BehindUnbound() || f.dnsmasq[len(f.dnsmasq)-1] || !strings.HasPrefix(ran, "systemctl disable --now unbound") {
		t.Errorf("not given back:\n%s", ran)
	}
}

// Unbound that does not answer: everything goes back, and it is not tried again for half an hour.
func TestUnboundThatDoesNotAnswerIsUndone(t *testing.T) {
	f := newResolverFixture(t)
	f.probeErr = errors.New("no answer")
	start := time.Now()
	f.r.cfg.Now = func() time.Time { return f.now.Add(time.Since(start) * 60) } // a minute a second
	f.r.Reconcile(context.Background())
	if BehindUnbound() || len(f.dnsmasq) != 2 || !f.dnsmasq[0] || f.dnsmasq[1] {
		t.Fatalf("behind %v, dnsmasq %v", BehindUnbound(), f.dnsmasq)
	}
	if st := f.r.Status(); !strings.Contains(st["problem"].(string), "did not answer") {
		t.Errorf("%v", st)
	}
	f.took()
	f.r.cfg.Now = func() time.Time { return f.now.Add(10 * time.Minute) }
	f.r.Reconcile(context.Background())
	if got := f.took(); strings.Contains(got, "restart unbound") {
		t.Errorf("tried again at once:\n%s", got)
	}
}

func TestParseUnboundStats(t *testing.T) {
	m := ParseUnboundStats("thread0.num.queries=4\ntotal.num.queries=6\ntotal.num.cachehits=2\nnum.rpz.action.nxdomain=3\nmem.cache.rrset=1024\nhistogram.000000.000000.to.000000.000001=0\n")
	if m["total.num.queries"] != 6 || m["num.rpz.action.nxdomain"] != 3 || m["mem.cache.rrset"] != 1024 || len(m) != 4 {
		t.Errorf("%v", m)
	}
}

/* A device let through (1.201.0): found in the leases by its hardware
 * address, tagged by the address it asks from, and the file reloaded with
 * the cache kept; a new address is followed. */
func TestADeviceLetThroughIsFollowed(t *testing.T) {
	f := newResolverFixture(t)
	ctx := context.Background()
	leases := filepath.Join(f.dir, "leases")
	os.WriteFile(leases, []byte("1793260000 aa:bb:cc:00:00:23 192.168.50.23 tv *\n1793260000 aa:bb:cc:00:00:24 192.168.50.24 phone *\n"), 0o644)
	f.r.cfg.LeaseFiles = []string{leases}
	f.r.Reconcile(ctx)
	f.took()
	if err := f.r.SetExempt("AA:BB:CC:00:00:23", true, "robin"); err != nil {
		t.Fatal(err)
	}
	f.r.Reconcile(ctx)
	got := f.took()
	conf := f.files["/etc/unbound/unbound.conf.d/panel.conf"]
	if !strings.Contains(conf, `access-control-tag: 192.168.50.23/32 "noblock"`) || strings.Contains(conf, "192.168.50.24/32") ||
		!strings.Contains(got, "unbound-control reload_keep_cache") || strings.Contains(got, "restart unbound") {
		t.Fatalf("let through:\n%s\n%s", got, conf)
	}
	if e := f.r.Exempt(); len(e) != 1 || e[0].MAC != "aa:bb:cc:00:00:23" || e[0].By != "robin" {
		t.Errorf("%+v", e)
	}
	os.WriteFile(leases, []byte("1793260000 aa:bb:cc:00:00:23 192.168.50.31 tv *\n"), 0o644)
	f.r.Reconcile(ctx)
	f.took()
	if conf := f.files["/etc/unbound/unbound.conf.d/panel.conf"]; !strings.Contains(conf, "192.168.50.31/32") || strings.Contains(conf, "192.168.50.23/32") {
		t.Errorf("a new address not followed:\n%s", conf)
	}
	f.r.SetExempt("aa:bb:cc:00:00:23", false, "robin")
	f.r.Reconcile(ctx)
	if conf := f.files["/etc/unbound/unbound.conf.d/panel.conf"]; strings.Contains(conf, "noblock\"\n") && strings.Contains(conf, "/32 \"noblock\"") {
		t.Errorf("still let through:\n%s", conf)
	}
}

/* An older Unbound (1.201.1, the operator's R5S: "unknown keyword
 * 'tls-system-cert-bundle'"): an optional setting it doesn't know is left
 * out and the rest checked again, and remembered; a setting that is not
 * optional still stops the switch. */
func TestAnOlderUnboundGetsWhatItKnows(t *testing.T) {
	f := newResolverFixture(t)
	ctx := context.Background()
	knows := func(text string) string {
		for _, k := range []string{"tls-system-cert", "serve-expired-client-timeout"} {
			if strings.Contains(text, "\n  "+k+":") {
				return "/var/db/panel/dhcp/unbound-candidate.conf:48: error: unknown keyword '" + k + "'"
			}
		}
		return ""
	}
	f.r.cfg.Model = func() (dnsmasqconf.Config, error) {
		m := *dnsmasqconf.Default("lan1", "192.168.50.1")
		m.Encrypted = true
		return m, nil
	}
	checks := 0
	f.r.cfg.Run = func(ctx context.Context, argv []string) (string, error) {
		f.ran = append(f.ran, strings.Join(argv, " "))
		switch argv[0] {
		case "unbound-checkconf":
			checks++
			b, _ := os.ReadFile(argv[1])
			if out := knows(string(b)); out != "" {
				return out, errors.New("exit status 1")
			}
		case "install":
			b, _ := os.ReadFile(argv[len(argv)-2])
			f.files[argv[len(argv)-1]] = string(b)
		}
		return "", nil
	}
	f.r.Reconcile(ctx)
	conf := f.files["/etc/unbound/unbound.conf.d/panel.conf"]
	if !BehindUnbound() || conf == "" || strings.Contains(conf, "tls-system-cert:") ||
		strings.Contains(conf, "serve-expired-client-timeout") || !strings.Contains(conf, "forward-tls-upstream: yes") {
		t.Fatalf("not switched over without what it doesn't know (behind %v):\n%s\n%s", BehindUnbound(), f.took(), conf)
	}
	if checks != 3 {
		t.Errorf("checked %d times, want 3", checks)
	}
	checks = 0
	f.r.SetExempt("aa:bb:cc:00:00:23", true, "t") // a change to the file, checked again
	f.r.applied = ""
	f.r.Reconcile(ctx)
	if checks != 1 {
		t.Errorf("what it doesn't know not remembered: checked %d times", checks)
	}

	g := newResolverFixture(t)
	g.r.cfg.Run = func(ctx context.Context, argv []string) (string, error) {
		if argv[0] == "unbound-checkconf" {
			return "x.conf:12: error: unknown keyword 'access-control-tag'", errors.New("exit status 1")
		}
		return "", nil
	}
	behindUnbound.Store(false)
	g.r.Reconcile(ctx)
	if BehindUnbound() || !strings.Contains(g.r.problem, "access-control-tag") {
		t.Errorf("a setting it can't do without, and still switched (%v): %q", BehindUnbound(), g.r.problem)
	}
}

/* The log's directory before the check (1.201.2, the operator's router:
 * "fatal error: logfile directory does not exist"): unbound-checkconf
 * refuses a logfile in a directory that isn't there, and Debian's package
 * doesn't make /var/log/unbound. */
func TestTheLogsDirectoryComesFirst(t *testing.T) {
	f := newResolverFixture(t)
	f.r.cfg.LogPath = "/var/log/unbound/panel-queries.log"
	f.r.Reconcile(context.Background())
	ran := f.took()
	made, checked := strings.Index(ran, "install -d -m 0755 -o unbound -g unbound '/var/log/unbound'"), strings.Index(ran, "unbound-checkconf")
	if made < 0 && strings.Index(ran, "install -d -m 0755 -o unbound -g unbound /var/log/unbound") >= 0 {
		made = strings.Index(ran, "install -d -m 0755 -o unbound -g unbound /var/log/unbound")
	}
	if made < 0 || checked < 0 || made > checked {
		t.Errorf("the directory (at %d) not made before the check (at %d):\n%s", made, checked, ran)
	}
}

/* No root key (1.201.3, the operator's router: "unable to open
 * /var/lib/unbound/root.key ... fatal error: failed to init modules"):
 * DNSSEC goes unchecked rather than DNS going without Unbound, and once
 * the key is there, it is checked again. And when Unbound won't start,
 * what it said in its own file is the reason given, not systemd's. */
func TestNoRootKeyAndUnboundsOwnWords(t *testing.T) {
	f := newResolverFixture(t)
	ctx := context.Background()
	f.r.cfg.Model = func() (dnsmasqconf.Config, error) {
		m := *dnsmasqconf.Default("lan1", "192.168.50.1")
		m.Encrypted = true
		return m, nil
	}
	key := false
	f.r.cfg.Run = func(ctx context.Context, argv []string) (string, error) {
		line := strings.Join(argv, " ")
		f.ran = append(f.ran, line)
		if strings.Contains(line, "root.key") && !key {
			return "", errors.New("exit status 1")
		}
		if argv[0] == "install" {
			b, _ := os.ReadFile(argv[len(argv)-2])
			f.files[argv[len(argv)-1]] = string(b)
		}
		return "", nil
	}
	f.r.Reconcile(ctx)
	conf := f.files["/etc/unbound/unbound.conf.d/panel.conf"]
	if !BehindUnbound() || !strings.Contains(conf, `module-config: "respip iterator"`) {
		t.Fatalf("not switched over without DNSSEC (behind %v):\n%s", BehindUnbound(), conf)
	}
	key = true
	f.now = f.now.Add(11 * time.Minute)
	f.r.Reconcile(ctx)
	if conf := f.files["/etc/unbound/unbound.conf.d/panel.conf"]; !strings.Contains(conf, `module-config: "respip validator iterator"`) {
		t.Errorf("DNSSEC not checked once the key is there:\n%s", conf)
	}

	g := newResolverFixture(t)
	behindUnbound.Store(false)
	g.r.cfg.Run = func(ctx context.Context, argv []string) (string, error) {
		line := strings.Join(argv, " ")
		switch {
		case line == "systemctl restart unbound":
			return `Job for unbound.service failed because the control process exited with error code. See "systemctl status unbound.service"`, errors.New("exit status 1")
		case strings.Contains(line, "tail -n 300"):
			return "Oct 29 21:15:05 unbound[2261478:0] error: validator: could not apply configuration settings.\n" +
				"Oct 29 21:15:05 unbound[2261478:0] error: module init for module validator failed\n" +
				"Oct 29 21:15:05 unbound[2261478:0] fatal error: failed to init modules\n", nil
		}
		return "", nil
	}
	g.r.Reconcile(ctx)
	if BehindUnbound() || !strings.Contains(g.r.problem, "Unbound would not start: error: validator: could not apply configuration settings.; error: module init for module validator failed; fatal error: failed to init modules") ||
		strings.Contains(g.r.problem, "Job for") {
		t.Errorf("the reason given: %q", g.r.problem)
	}
}
