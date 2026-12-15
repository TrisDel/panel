package unboundconf

import (
	"bytes"
	"context"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"panel/internal/testns"
)

func TestMain(m *testing.M) { testns.Main(m) }

func sample() Config {
	return Config{
		Networks: []Network{
			{ID: "home", Addr: netip.MustParseAddr("192.168.50.1"), Prefix: netip.MustParsePrefix("192.168.50.0/24"), Home: true},
			{ID: "isolated", Addr: netip.MustParseAddr("192.168.15.1"), Prefix: netip.MustParsePrefix("192.168.15.0/24")},
		},
		Upstream:   Upstream{TLS: true},
		HomeDomain: "home.arpa",
		HomeNames:  []string{"panel", "router", "nas.lan"},
		OptOuts:    []netip.Addr{netip.MustParseAddr("192.168.50.23")},
		LogQueries: true,
		Validate:   true,
	}
}

func TestTheFileSaysWhatItShould(t *testing.T) {
	got, err := sample().Render(time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"interface: 192.168.50.1", "interface: 192.168.15.1", "ip-freebind: yes",
		"access-control: 0.0.0.0/0 refuse", "access-control: 192.168.15.0/24 allow",
		"access-control-tag: 192.168.50.0/24 \"block\"", "access-control-tag: 192.168.15.0/24 \"block\"",
		"access-control-tag: 192.168.50.23/32 \"noblock\"",
		"access-control-view: 192.168.15.0/24 \"isolated\"",
		"local-zone: \"168.192.in-addr.arpa.\" nodefault", "local-zone: \"home.arpa.\" nodefault",
		"forward-zone:\n  name: \"50.168.192.in-addr.arpa.\"\n  forward-addr: 127.0.0.1@5300",
		"forward-zone:\n  name: \"nas.lan.\"", "forward-zone:\n  name: \"panel.\"",
		"forward-tls-upstream: yes", "forward-first: yes", "forward-addr: 9.9.9.9@853#dns.quad9.net",
		"view:\n  name: \"isolated\"\n  view-first: yes\n  local-zone: \"50.168.192.in-addr.arpa.\" refuse",
		"rpz-log: yes", "tags: \"block\"", "log-queries: yes", "respip validator iterator",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Count(got, `local-zone: "home.arpa." nodefault`) != 1 {
		t.Errorf("home.arpa let go of more than once")
	}
	c := sample()
	c.Upstream = Upstream{Plain: []string{"192.168.1.1", "9.9.9.9@53"}}
	c.Validate, c.LogQueries = false, false
	got, _ = c.Render(time.Unix(0, 0))
	if strings.Contains(got, "forward-tls-upstream") || !strings.Contains(got, "forward-addr: 192.168.1.1\n") ||
		!strings.Contains(got, `module-config: "respip iterator"`) || strings.Contains(got, "log-queries") || !strings.Contains(got, "rpz-log: no") {
		t.Errorf("plain:\n%s", got)
	}
	c.Upstream.Plain = []string{"1.1.1.1\nserver:"}
	if _, err := c.Render(time.Now()); err == nil {
		t.Error("a line break in an upstream was rendered")
	}
}

/* The real Unbound, with the real dnsmasq behind it (1.201.0): blocked
 * for the network, not for a device let through, not for the machine; the
 * home's names from dnsmasq at home, refused on Isolated; the household
 * page's pause; a list changed. In a network namespace of its own. */
func TestUnboundAnswersAsItShould(t *testing.T) {
	for _, bin := range []string{"unbound", "unbound-control", "dnsmasq", "dig", "ip"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " is not here")
		}
	}
	if !testns.Inside() {
		t.Skip("not in a namespace of its own")
	}
	dir := t.TempDir()
	sh := func(args ...string) string {
		out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return string(out)
	}
	sh("ip", "link", "set", "lo", "up")
	// The networks, and a fake internet on 127.0.0.9.
	// On loopback, each one: the router's two, and three devices.
	for _, a := range []string{"192.168.50.1", "192.168.50.2", "192.168.50.23", "192.168.15.1", "192.168.15.7"} {
		sh("ip", "addr", "add", a+"/32", "dev", "lo")
	}
	os.WriteFile(filepath.Join(dir, "up.conf"), []byte("port=53\nlisten-address=127.0.0.9\nbind-interfaces\nno-resolv\nno-hosts\naddress=/ads.example/9.9.9.9\naddress=/news.example/1.2.3.4\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "home.conf"), []byte("port=5300\nlisten-address=127.0.0.1\nbind-interfaces\nno-resolv\nno-hosts\nlocal=/home.arpa/\naddress=/media.home.arpa/192.168.50.10\naddress=/panel/192.168.50.1\n"), 0o644)
	sh("dnsmasq", "-C", filepath.Join(dir, "up.conf"), "--pid-file="+filepath.Join(dir, "up.pid"))
	sh("dnsmasq", "-C", filepath.Join(dir, "home.conf"), "--pid-file="+filepath.Join(dir, "home.pid"))
	defer func() {
		for _, f := range []string{"up.pid", "home.pid", "unbound.pid"} {
			if b, err := os.ReadFile(filepath.Join(dir, f)); err == nil {
				exec.Command("kill", strings.TrimSpace(string(b))).Run()
			}
		}
	}()

	c := sample()
	c.Upstream = Upstream{Plain: []string{"127.0.0.9"}}
	c.Validate = false // the fake internet is not signed
	c.HomeNames = []string{"panel"}
	c.RPZFile, c.LogFile = filepath.Join(dir, "blocked.rpz"), filepath.Join(dir, "queries.log")
	var rpz bytes.Buffer
	WriteRPZ(&rpz, []string{"ads.example"}, 1)
	os.WriteFile(c.RPZFile, rpz.Bytes(), 0o644)
	body, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	top := "server:\n  username: \"\"\n  chroot: \"\"\n  directory: \"" + dir + "\"\n  pidfile: \"" + filepath.Join(dir, "unbound.pid") + "\"\n" +
		"remote-control:\n  control-enable: yes\n  control-use-cert: no\n  control-interface: \"" + filepath.Join(dir, "ctl") + "\"\n" + body
	conf := filepath.Join(dir, "unbound.conf")
	os.WriteFile(conf, []byte(top), 0o644)
	sh("unbound-checkconf", conf)
	sh("unbound", "-c", conf)
	ctl := func(args ...string) { sh(append([]string{"unbound-control", "-c", conf}, args...)...) }
	ask := func(from, name string) string {
		out, _ := exec.Command("dig", "+tries=1", "+time=3", "-b", from, "@"+map[bool]string{true: "192.168.15.1", false: "192.168.50.1"}[strings.HasPrefix(from, "192.168.15.")], name).CombinedOutput()
		s := string(out)
		for _, st := range []string{"NXDOMAIN", "REFUSED", "SERVFAIL"} {
			if strings.Contains(s, "status: "+st) {
				return st
			}
		}
		if i := strings.Index(s, "ANSWER SECTION:\n"); i >= 0 {
			f := strings.Fields(s[i+len("ANSWER SECTION:\n"):])
			if len(f) >= 5 {
				return f[4]
			}
		}
		return "?" + s
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for ctx.Err() == nil && ask("192.168.50.2", "news.example") != "1.2.3.4" {
		time.Sleep(100 * time.Millisecond)
	}
	for _, c := range []struct{ from, name, want string }{
		{"192.168.50.2", "ads.example", "NXDOMAIN"},          // blocked at home
		{"192.168.50.2", "x.ads.example", "NXDOMAIN"},        // and under it
		{"192.168.50.23", "ads.example", "9.9.9.9"},          // a device let through
		{"192.168.15.7", "ads.example", "NXDOMAIN"},          // blocked on Isolated
		{"192.168.50.2", "news.example", "1.2.3.4"},          // the internet
		{"192.168.50.2", "media.home.arpa", "192.168.50.10"}, // the home's names, from dnsmasq
		{"192.168.50.2", "panel", "192.168.50.1"},
		{"192.168.15.7", "media.home.arpa", "REFUSED"}, // not on Isolated
		{"192.168.15.7", "panel", "REFUSED"},
		{"192.168.15.7", "news.example", "1.2.3.4"},
	} {
		if got := ask(c.from, c.name); got != c.want {
			t.Errorf("%s asking %s: %s, want %s", c.from, c.name, got, c.want)
		}
	}
	// The household page's fifteen minutes, and back.
	ctl("rpz_disable", RPZName)
	if got := ask("192.168.50.2", "ads.example"); got != "9.9.9.9" {
		t.Errorf("paused: %s", got)
	}
	ctl("rpz_enable", RPZName)
	if got := ask("192.168.50.2", "ads.example"); got != "NXDOMAIN" {
		t.Errorf("resumed: %s", got)
	}
	// A list changed: reloaded on its own, the cache kept.
	rpz.Reset()
	WriteRPZ(&rpz, []string{"ads.example", "news.example"}, 2)
	os.WriteFile(c.RPZFile, rpz.Bytes(), 0o644)
	ctl("auth_zone_reload", RPZName)
	if got := ask("192.168.50.2", "news.example"); got != "NXDOMAIN" {
		t.Errorf("a name added: %s", got)
	}
	log, _ := os.ReadFile(c.LogFile)
	if !strings.Contains(string(log), "rpz: applied [blocklist] news.example. rpz-nxdomain 192.168.50.2@") ||
		!strings.Contains(string(log), "] info: 192.168.50.2 news.example. A IN") {
		t.Errorf("the log:\n%s", log)
	}
}

/* 1.201.1: the CA file named when there is one; an optional line left
 * out whole; checkconf's complaint read. */
func TestWhatAnOlderUnboundIsSpared(t *testing.T) {
	c := Config{Upstream: Upstream{TLS: true}, Validate: true, CertBundle: CABundle,
		Networks: []Network{{ID: "home", Addr: netip.MustParseAddr("192.168.50.1"), Prefix: netip.MustParsePrefix("192.168.50.0/24"), Home: true}}}
	text, err := c.Render(time.Date(2026, 10, 29, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, `tls-cert-bundle: "/etc/ssl/certs/ca-certificates.crt"`) || strings.Contains(text, "tls-system-cert:") {
		t.Errorf("the CA file:\n%s", text)
	}
	out := Without(text, map[string]bool{"serve-expired": true, "prefetch": true})
	if strings.Contains(out, "serve-expired:") || strings.Contains(out, "prefetch:") || !strings.Contains(out, "serve-expired-ttl:") {
		t.Errorf("left out:\n%s", out)
	}
	if k := Unknown("/x.conf:48: error: unknown keyword 'tls-system-cert-bundle'\nread x failed: 1 errors"); k != "tls-system-cert-bundle" {
		t.Errorf("read %q", k)
	}
	if Unknown("syntax error") != "" || Optional["access-control-tag"] || !Optional["tls-system-cert"] {
		t.Error("what may be left out")
	}
}

/* Every shape of the file, through the checker of the Unbound the
 * appliance installs (1.201.2). 1.201.0 shipped a keyword no Unbound has
 * (tls-system-cert-bundle) because only the plain shape had met a real
 * Unbound, and that one the build container's. UNBOUND_CHECKCONF names
 * the checker -- scripts/unbound-check.sh builds Debian trixie's 1.22.0
 * for it; without it, the one on PATH, said in the output. */
func TestEveryShapeIsOneUnboundTakes(t *testing.T) {
	checker := os.Getenv("UNBOUND_CHECKCONF")
	if checker == "" {
		p, err := exec.LookPath("unbound-checkconf")
		if err != nil {
			t.Skip("no unbound-checkconf here")
		}
		checker = p
	}
	v, _ := exec.Command(filepath.Join(filepath.Dir(checker), "unbound"), "-V").Output()
	t.Logf("checked with %s (%s)", checker, strings.SplitN(string(v), "\n", 2)[0])
	dir := t.TempDir()
	rpz := filepath.Join(dir, "panel-blocked.rpz")
	f, _ := os.Create(rpz)
	WriteRPZ(f, []string{"doubleclick.net"}, 1)
	f.Close()
	os.MkdirAll(filepath.Join(dir, "log"), 0o755)
	shapes := map[string]func(*Config){
		"encrypted, the CA file":  func(c *Config) { c.CertBundle = CABundle },
		"encrypted, the system's": func(c *Config) {},
		"plain, chosen by hand": func(c *Config) {
			c.Upstream, c.Validate = Upstream{Plain: []string{"192.168.1.1", "9.9.9.9@53"}}, false
		},
		"quiet, nobody let through": func(c *Config) { c.LogQueries, c.OptOuts = false, nil },
		"home only, two threads": func(c *Config) {
			c.Networks, c.Threads, c.MinCacheTTL = c.Networks[:1], 2, 300
		},
	}
	for name, shape := range shapes {
		c := sample()
		c.RPZFile, c.LogFile = rpz, filepath.Join(dir, "log", "panel-queries.log")
		shape(&c)
		text, err := c.Render(time.Unix(0, 0))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		conf := filepath.Join(dir, "panel.conf")
		os.WriteFile(conf, []byte(text), 0o644)
		if out, err := exec.Command(checker, conf).CombinedOutput(); err != nil {
			t.Errorf("%s: refused: %s", name, out)
		}
	}
}

/* Started as Debian starts it (1.201.3): its unbound.conf's
 * auto-trust-anchor-file, and its unit's `unbound -d -p`. A file
 * unbound-checkconf takes can still stop Unbound at start -- the
 * operator's router, with no root key: "fatal error: failed to init
 * modules". So each shape is started, not only checked: with DNSSEC and
 * the key, it answers; with DNSSEC and no key, it stops, as on the
 * router (what the broker now avoids); without DNSSEC and no key, it
 * answers. */
func TestItStartsAsDebianStartsIt(t *testing.T) {
	for _, bin := range []string{"unbound", "dig", "ip"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " is not here")
		}
	}
	if !testns.Inside() {
		t.Skip("not in a namespace of its own")
	}
	exec.Command("ip", "link", "set", "lo", "up").Run()
	// The root's key as dns-root-data ships it: the root KSK-2017's DS.
	const rootDS = ". IN DS 20326 8 2 E06D44B80B8F1D39A95C0B0D7C65D08458E880409BBC683457104237C7F8EC8D\n"
	for _, tc := range []struct {
		name          string
		validate, key bool
		answers       bool
	}{
		{"DNSSEC, the key there", true, true, true},
		{"DNSSEC, no key", true, false, false},
		{"no DNSSEC, no key", false, false, true},
	} {
		dir := t.TempDir()
		keyFile := filepath.Join(dir, "root.key")
		if tc.key {
			os.WriteFile(keyFile, []byte(rootDS), 0o644)
		}
		c := sample()
		c.Validate = tc.validate
		c.Networks = c.Networks[:1]
		c.RPZFile, c.LogFile = filepath.Join(dir, "blocked.rpz"), filepath.Join(dir, "queries.log")
		var rpz bytes.Buffer
		WriteRPZ(&rpz, []string{"ads.example"}, 1)
		os.WriteFile(c.RPZFile, rpz.Bytes(), 0o644)
		body, err := c.Render(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		// Debian's unbound.conf and root-auto-trust-anchor-file.conf, then ours.
		top := "server:\n  username: \"\"\n  chroot: \"\"\n  directory: \"" + dir + "\"\n" +
			"  auto-trust-anchor-file: \"" + keyFile + "\"\n" + body
		conf := filepath.Join(dir, "unbound.conf")
		os.WriteFile(conf, []byte(top), 0o644)
		// The broker checks its own file, as here; Debian's around it is Unbound's at start.
		own := filepath.Join(dir, "panel.conf")
		os.WriteFile(own, []byte(body), 0o644)
		if out, err := exec.Command("unbound-checkconf", own).CombinedOutput(); err != nil {
			t.Fatalf("%s: checkconf: %s", tc.name, out)
		}
		cmd := exec.Command("unbound", "-d", "-p", "-c", conf)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan struct{})
		go func() { cmd.Wait(); close(exited) }()
		answered := false
		for i := 0; i < 40 && !answered; i++ {
			select {
			case <-exited:
				i = 40
				continue
			case <-time.After(150 * time.Millisecond):
			}
			out, _ := exec.Command("dig", "+tries=1", "+time=1", "@127.0.0.1", "localhost.", "A").CombinedOutput()
			answered = strings.Contains(string(out), "status: NOERROR")
		}
		cmd.Process.Kill()
		<-exited
		log, _ := os.ReadFile(c.LogFile)
		if answered != tc.answers {
			t.Errorf("%s: answered %v, want %v\n%s", tc.name, answered, tc.answers, log)
		}
		if !tc.answers && !regexp.MustCompile(`fatal error: failed to (init|setup) modules`).Match(log) { // 1.22's words, and older ones'
			t.Errorf("%s: not the router's failure:\n%s", tc.name, log)
		}
	}
}
