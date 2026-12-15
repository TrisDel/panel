/* Package unboundconf renders the panel's part of Unbound's configuration
 * (1.201.0; design/appliances.md, decisions 410-415): Unbound answers the
 * networks' DNS, blocks what the blocklists name, and asks Cloudflare and
 * Quad9 over TLS; dnsmasq goes on handing out addresses and answering the
 * home's own names, behind it on BackPort.
 *
 * # WHY UNBOUND, AND NOT DNSMASQ ALONE
 *
 * The operator: ad blocking "has been unstable from the beginning", and
 * "is there an option to enable the adblocking only for certain devices?"
 * dnsmasq cannot answer one device differently from another, and every
 * change to its blocked names re-reads all of them, answering nothing
 * meanwhile and emptying its cache -- its author's own advice is to put
 * large blocklists in something made for them. Unbound is: a response
 * policy zone (RPZ) is reloaded on its own without the cache, switched
 * off and on in an instant (the household page's fifteen minutes), and
 * applied by tags that say which clients it is for. It is Debian's own,
 * and OpenBSD's resolver.
 *
 * # HOW THE NAMES ARE SPLIT
 *
 * Unbound sends to dnsmasq what dnsmasq knows: the home's domain, the
 * local names, this machine's own names and the reverse lookups of the
 * home network's addresses. Everything else goes upstream. The Isolated
 * and Guest networks see Unbound through a view that refuses all of the
 * home's names: what their own dnsmasq did not know before, Unbound does
 * not tell them now.
 *
 * # WHO IS BLOCKED
 *
 * Every client in a network the panel serves carries the tag "block", and
 * the RPZ applies to that tag only. A device let through (Opt-outs) is
 * tagged "noblock" by its own address, which is more specific, so the RPZ
 * does not apply to it. The machine itself is not blocked. */
package unboundconf

import (
	"bufio"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"sort"
	"strings"
	"time"
)

// BackPort is where dnsmasq answers the home's own names, on loopback, behind Unbound.
const BackPort = 5300

// Paths, as Debian's Unbound reads them: its AppArmor profile lets it read /etc/unbound.
const (
	ConfPath = "/etc/unbound/unbound.conf.d/panel.conf"
	RPZPath  = "/etc/unbound/panel-blocked.rpz"
	/* LogPath is under /var/log, where the DNS module may be let read a
	 * log; the broker adds it to Unbound's AppArmor profile's local file. */
	LogPath = "/var/log/unbound/panel-queries.log"
	// RPZName is the blocklist's zone, as unbound-control names it.
	RPZName = "rpz.panel."
)

// Network is one network Unbound answers on: the router's address on it and its prefix.
type Network struct {
	ID     string // "home", "isolated", "guest"
	Addr   netip.Addr
	Prefix netip.Prefix
	// Home: it sees the home's names. Otherwise its own view refuses them.
	Home bool
}

// Upstream is where Unbound asks what is not the home's.
type Upstream struct {
	// TLS: Cloudflare and Quad9 over TLS (the settings' Encrypted).
	TLS bool
	// Plain is the plain servers when not TLS; none: Unbound asks the root itself.
	Plain []string
}

// TLSServers are Cloudflare and Quad9, with the names their certificates carry.
var TLSServers = []string{
	"1.1.1.1@853#cloudflare-dns.com",
	"1.0.0.1@853#cloudflare-dns.com",
	"9.9.9.9@853#dns.quad9.net",
	"149.112.112.112@853#dns.quad9.net",
}

// Config is what the panel's part says.
type Config struct {
	Networks []Network
	Upstream Upstream
	// HomeDomain is the home's domain ("home.arpa"); "" none.
	HomeDomain string
	// HomeNames are other names dnsmasq answers: local names and this machine's own ("panel", "nas.lan").
	HomeNames []string
	// Opt-outs are devices' addresses not blocked.
	OptOuts []netip.Addr
	// LogQueries: a line per lookup and per blocked answer, with who asked.
	LogQueries bool
	// MinCacheTTL is the shortest an answer is kept, seconds; 0 as it came.
	MinCacheTTL int
	// Validate: DNSSEC is checked. Off for plain servers chosen by hand, which may strip it.
	Validate bool
	// RPZFile and LogFile: RPZPath and LogPath unless a test says otherwise.
	RPZFile, LogFile string
	// CertBundle is the CA file DoT's servers are checked against; "" the system's own, where Unbound knows how.
	CertBundle string
	/* Threads: two where there are two cores. Reloading the blocked names
	 * holds the thread that does it for a second or three (150,000 names
	 * on a laptop, measured); the other goes on answering. */
	Threads int
}

func (c Config) rpzFile() string {
	if c.RPZFile != "" {
		return c.RPZFile
	}
	return RPZPath
}

func (c Config) logFile() string {
	if c.LogFile != "" {
		return c.LogFile
	}
	return LogPath
}

var (
	nameRE = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]{0,62})(\.[a-z0-9_]([a-z0-9_-]{0,62}))*$`)
	// A plain upstream: an address, maybe @port, as Unbound takes it.
	plainRE = regexp.MustCompile(`^[0-9a-fA-F.:]{2,45}(@[0-9]{1,5})?$`)
)

// fqdn is a name with its dot.
func fqdn(n string) string { return strings.TrimSuffix(strings.ToLower(n), ".") + "." }

/* reverseZone is the in-addr.arpa zone of a /24 or shorter prefix on an
 * octet boundary: 192.168.50.0/24 is 50.168.192.in-addr.arpa. */
func reverseZone(p netip.Prefix) string {
	a := p.Masked().Addr().As4()
	octets := p.Bits() / 8
	if octets < 1 {
		octets = 1
	}
	if octets > 3 {
		octets = 3
	}
	var parts []string
	for i := octets - 1; i >= 0; i-- {
		parts = append(parts, fmt.Sprint(a[i]))
	}
	return strings.Join(parts, ".") + ".in-addr.arpa."
}

/* defaultPrivateZone is the zone Unbound itself answers for an address
 * (RFC 6303), which has to be let go of before a reverse lookup reaches
 * dnsmasq: "168.192.in-addr.arpa." for 192.168.x.x. */
func defaultPrivateZone(p netip.Prefix) string {
	a := p.Masked().Addr().As4()
	switch {
	case a[0] == 10:
		return "10.in-addr.arpa."
	case a[0] == 172 && a[1] >= 16 && a[1] <= 31:
		return fmt.Sprintf("%d.172.in-addr.arpa.", a[1])
	case a[0] == 192 && a[1] == 168:
		return "168.192.in-addr.arpa."
	}
	return ""
}

// Check says what is wrong with c, or nil.
func (c Config) Check() error {
	if len(c.Networks) == 0 {
		return fmt.Errorf("no network to answer on")
	}
	for _, n := range c.Networks {
		if !n.Addr.Is4() || !n.Prefix.IsValid() || !n.Prefix.Contains(n.Addr) {
			return fmt.Errorf("network %s: %v is not an address in %v", n.ID, n.Addr, n.Prefix)
		}
	}
	for _, s := range c.Upstream.Plain {
		if !plainRE.MatchString(s) {
			return fmt.Errorf("%q is not an upstream server", s)
		}
	}
	if c.HomeDomain != "" && !nameRE.MatchString(strings.TrimSuffix(c.HomeDomain, ".")) {
		return fmt.Errorf("%q is not a domain", c.HomeDomain)
	}
	for _, n := range c.HomeNames {
		if !nameRE.MatchString(strings.ToLower(strings.TrimSuffix(n, "."))) {
			return fmt.Errorf("%q is not a name", n)
		}
	}
	return nil
}

// homeZones are the zones sent to dnsmasq, sorted, each once.
func (c Config) homeZones() []string {
	seen := map[string]bool{}
	if c.HomeDomain != "" {
		seen[fqdn(c.HomeDomain)] = true
	}
	for _, n := range c.HomeNames {
		seen[fqdn(n)] = true
	}
	for _, n := range c.Networks {
		if n.Home {
			seen[reverseZone(n.Prefix)] = true
		}
	}
	out := make([]string, 0, len(seen))
	for z := range seen {
		out = append(out, z)
	}
	sort.Strings(out)
	return out
}

// Render is the panel's file, for /etc/unbound/unbound.conf.d.
func (c Config) Render(now time.Time) (string, error) {
	if err := c.Check(); err != nil {
		return "", err
	}
	var b strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	p("# Written by the panel, %s. Changes made here are lost:", now.UTC().Format(time.RFC3339))
	p("# change the DNS settings in the panel instead.")
	p("server:")
	/* On loopback and on the router's address in each network, each named:
	 * not the wildcard, which would take port 53 from anything else bound
	 * to one address. ip-freebind: an address not up yet (a VLAN at boot)
	 * does not stop it. */
	p("  interface: 127.0.0.1")
	p("  interface: ::1")
	nets := append([]Network(nil), c.Networks...)
	sort.Slice(nets, func(i, j int) bool { return nets[i].ID < nets[j].ID })
	for _, n := range nets {
		p("  interface: %s", n.Addr)
	}
	p("  ip-freebind: yes")
	p("  port: 53")
	if c.Threads > 1 {
		p("  num-threads: %d", c.Threads)
		p("  so-reuseport: yes")
	}
	p("  do-ip6: yes")
	p("")
	p("  # Who may ask: this machine and the networks it serves; nobody else.")
	p("  access-control: 0.0.0.0/0 refuse")
	p("  access-control: ::/0 refuse")
	p("  access-control: 127.0.0.0/8 allow")
	p("  access-control: ::1/128 allow")
	p("  access-control: fe80::/10 allow")
	p("  access-control: fd00::/8 allow")
	for _, n := range nets {
		p("  access-control: %s allow", n.Prefix.Masked())
	}
	p("")
	p("  # Blocked for every network it serves; a device let through by its address.")
	p("  define-tag: \"block noblock\"")
	for _, n := range nets {
		p("  access-control-tag: %s \"block\"", n.Prefix.Masked())
	}
	opt := append([]netip.Addr(nil), c.OptOuts...)
	sort.Slice(opt, func(i, j int) bool { return opt[i].Less(opt[j]) })
	for i, a := range opt {
		if i > 0 && a == opt[i-1] || !a.IsValid() {
			continue
		}
		bits := 32
		if a.Is6() && !a.Is4In6() {
			bits = 128
		}
		p("  access-control-tag: %s/%d \"noblock\"", a, bits)
	}
	p("")
	/* The Isolated and Guest networks: the home's names refused. */
	for _, n := range nets {
		if !n.Home {
			p("  access-control-view: %s %q", n.Prefix.Masked(), n.ID)
		}
	}
	if c.Validate {
		p("  module-config: \"respip validator iterator\"")
	} else {
		p("  module-config: \"respip iterator\"")
	}
	p("")
	p("  # The home's own names, asked of dnsmasq behind: not signed, not upstream.")
	p("  do-not-query-localhost: no")
	zones := c.homeZones()
	privates := map[string]bool{}
	for _, n := range nets {
		if n.Home {
			if z := defaultPrivateZone(n.Prefix); z != "" {
				privates[z] = true
			}
		}
	}
	var priv []string
	for z := range privates {
		priv = append(priv, z)
	}
	sort.Strings(priv)
	for _, z := range priv {
		p("  local-zone: %q nodefault", z)
	}
	underHomeArpa := false
	for _, z := range zones {
		p("  domain-insecure: %q", z)
		if z == "home.arpa." || strings.HasSuffix(z, ".home.arpa.") {
			underHomeArpa = true
		}
	}
	if underHomeArpa {
		// RFC 8375's, which Unbound otherwise answers itself.
		p("  local-zone: \"home.arpa.\" nodefault")
	}
	p("")
	p("  # Answers kept, and served a little past their time while a fresh one is asked.")
	p("  prefetch: yes")
	p("  serve-expired: yes")
	p("  serve-expired-ttl: 86400")
	p("  serve-expired-client-timeout: 1800")
	if c.MinCacheTTL > 0 {
		p("  cache-min-ttl: %d", c.MinCacheTTL)
	}
	if c.Upstream.TLS && c.CertBundle != "" {
		p("  tls-cert-bundle: %q", c.CertBundle)
	} else if c.Upstream.TLS {
		p("  tls-system-cert: yes")
	}
	p("")
	p("  # The panel's DNS page reads lookups from here, when they are logged.")
	p("  # Its figures with the cache's size and what the blocklist answered.")
	p("  extended-statistics: yes")
	p("  use-syslog: no")
	p("  logfile: %q", c.logFile())
	p("  log-time-ascii: yes")
	p("  verbosity: 1")
	if c.LogQueries {
		p("  log-queries: yes")
	}
	p("")
	for _, n := range nets {
		if n.Home {
			continue
		}
		p("view:")
		p("  name: %q", n.ID)
		p("  view-first: yes")
		for _, z := range zones {
			p("  local-zone: %q refuse", z)
		}
		for _, z := range priv {
			p("  local-zone: %q refuse", z)
		}
		p("")
	}
	p("rpz:")
	p("  name: %q", RPZName)
	p("  zonefile: %q", c.rpzFile())
	p("  rpz-action-override: nxdomain")
	p("  rpz-log: %s", map[bool]string{true: "yes", false: "no"}[c.LogQueries])
	p("  rpz-log-name: \"blocklist\"")
	p("  tags: \"block\"")
	p("")
	for _, z := range zones {
		p("forward-zone:")
		p("  name: %q", z)
		p("  forward-addr: 127.0.0.1@%d", BackPort)
	}
	switch {
	case c.Upstream.TLS:
		p("forward-zone:")
		p("  name: \".\"")
		p("  forward-tls-upstream: yes")
		/* When none of them answers, Unbound asks the internet's own
		 * servers itself, plainly: the old fallback, without a signal. */
		p("  forward-first: yes")
		for _, s := range TLSServers {
			p("  forward-addr: %s", s)
		}
	case len(c.Upstream.Plain) > 0:
		p("forward-zone:")
		p("  name: \".\"")
		for _, s := range c.Upstream.Plain {
			p("  forward-addr: %s", s)
		}
	}
	return b.String(), nil
}

/* WriteRPZ writes the blocked names as a response policy zone: each name
 * and every name under it (dnsmasq's server=/name/ meant both). serial
 * is the zone's, newer each time so Unbound takes it. Returns how many. */
func WriteRPZ(w io.Writer, names []string, serial uint32) (int, error) {
	bw := bufio.NewWriter(w)
	fmt.Fprintf(bw, "$ORIGIN %s\n$TTL 60\n@ SOA localhost. root.localhost. %d 3600 600 86400 60\n@ NS localhost.\n", RPZName, serial)
	n := 0
	for _, name := range names {
		name = strings.TrimSuffix(strings.ToLower(name), ".")
		if !nameRE.MatchString(name) {
			continue
		}
		fmt.Fprintf(bw, "%s CNAME .\n*.%s CNAME .\n", name, name)
		n++
	}
	return n, bw.Flush()
}

// CABundle is Debian's CA file (ca-certificates), which every Unbound with TLS reads.
const CABundle = "/etc/ssl/certs/ca-certificates.crt"

/* Optional are the settings the file can do without: each makes Unbound
 * better, none makes it work. An Unbound older or built differently from
 * the one this was written against refuses a keyword it doesn't know
 * (1.201.1); the broker drops
 * such a line and checks again rather than giving up on Unbound. */
var Optional = map[string]bool{
	"tls-system-cert":              true,
	"serve-expired-client-timeout": true,
	"serve-expired-ttl":            true,
	"serve-expired":                true,
	"prefetch":                     true,
	"so-reuseport":                 true,
	"ip-freebind":                  true,
	"extended-statistics":          true,
	"log-time-ascii":               true,
	"rpz-log":                      true,
	"rpz-log-name":                 true,
	"do-not-query-localhost":       true,
	"cache-min-ttl":                true,
}

// Without is text with every line setting one of the keywords left out.
func Without(text string, keywords map[string]bool) string {
	if len(keywords) == 0 {
		return text
	}
	lines := strings.SplitAfter(text, "\n")
	out := lines[:0]
	for _, l := range lines {
		k, _, ok := strings.Cut(strings.TrimSpace(l), ":")
		if ok && keywords[k] {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "")
}

var unknownRE = regexp.MustCompile(`unknown keyword '([a-z0-9-]+)'`)

// Unknown is the keyword unbound-checkconf's output says it doesn't know; "" none.
func Unknown(out string) string {
	if m := unknownRE.FindStringSubmatch(out); m != nil {
		return m[1]
	}
	return ""
}
