// Package dnsmasqconf models the dnsmasq configuration the panel owns and
// renders it.
//
// The counterpart to internal/nftconf for a different daemon: a model the
// panel edits, a renderer producing what dnsmasq reads, and validation that
// refuses a config which would strand somebody. dnsmasq has a check mode
// (`dnsmasq --test`) so the same check/commit/confirm the firewall uses
// applies here.
//
// # WHY THE PANEL OWNS THIS FILE
//
// Until 1.9.1 the README told the reader to write /etc/dnsmasq.conf by
// hand. That is the assumption corrected for the firewall at 1.0.5 -- an
// appliance has no unmanaged state -- and it was still here because the
// firewall got the attention and this did not. An appliance that serves
// DHCP and DNS owns the configuration for both.
//
// # WHAT THIS DELIBERATELY DOES NOT MODEL
//
// dnsmasq has upwards of two hundred options. This models the ones an
// appliance's own pages need to set, and nothing else: the interface it
// serves, the DHCP range, the upstreams, the cache size, and static
// leases. A config option nobody can reach from the panel would be a field
// that goes stale and a promise the UI does not keep.
package dnsmasqconf

import (
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Version is the model version, written into the rendered file so a future
// reader can tell which shape produced it.
const Version = 1

// Config is the dnsmasq configuration the panel manages.
type Config struct {
	Version int `json:"version"`

	// Interface is the LAN the appliance serves DHCP and DNS on. Required:
	// serving them on every interface puts a DHCP server and an open
	// resolver on the uplink.
	Interface string `json:"interface"`

	// DHCPFrom and DHCPTo bound the address pool, and LeaseHours is how
	// long a lease lasts.
	DHCPFrom   string `json:"dhcp_from"`
	DHCPTo     string `json:"dhcp_to"`
	LeaseHours int    `json:"lease_hours"`

	// Router and DNSServer are what clients are told to use. Both default
	// to the appliance itself, which is the point of it being a router.
	Router    string `json:"router,omitempty"`
	DNSServer string `json:"dns_server,omitempty"`

	/* Upstreams are the resolvers dnsmasq forwards to.
	 *
	 * Rendered with no-resolv, which is the whole reason this field is
	 * worth having: without it dnsmasq uses these *and* everything in
	 * /etc/resolv.conf, which on an appliance is whatever the uplink's
	 * DHCP handed over. Four upstreams where two were configured, and no
	 * way to tell which answered -- found by reading a real daemon's
	 * statistics at 1.9.0, where three of the four had been inherited.
	 *
	 * Empty means "use the uplink's", which is a legitimate choice and is
	 * what no-resolv is omitted for.
	 */
	Upstreams []string `json:"upstreams,omitempty"`

	/* Encrypted sends every upstream lookup to the panel's encrypted DNS
	 * (1.127.0, decisions 156-158): dnscrypt-proxy on 127.0.2.1, asking
	 * Cloudflare and Quad9 over HTTPS. The operator's provider loses four
	 * in ten plain lookups over UDP. While it does not answer, the broker
	 * puts Upstreams (Fallback) beside it in BlocklistFile, which dnsmasq
	 * re-reads on a signal, and takes them away when it answers again. */
	Encrypted bool `json:"encrypted,omitempty"`

	// CacheSize is how many entries dnsmasq keeps. Zero uses dnsmasq's
	// own default rather than disabling the cache, which 0 would do --
	// see Render.
	CacheSize int `json:"cache_size,omitempty"`

	/* MinCacheTTL is the shortest time, in seconds, an answer stays in
	 * the cache, whatever lifetime the site gave it (1.123.0, the
	 * operator's answer: 60 s, in the DNS settings). Many sites hand out
	 * lifetimes of seconds, which leaves nothing to answer from by the
	 * time the next device asks. A pointer, so absent -- every model
	 * written before this existed -- takes the default (60) and 0 is a
	 * choice: off. dnsmasq caps it at an hour; so does Validate. */
	MinCacheTTL *int `json:"min_cache_ttl,omitempty"`

	/* CacheRR is whether this dnsmasq can cache HTTPS and SVCB lookups
	 * (`cache-rr`, dnsmasq 2.90 and newer). Not a setting -- always on
	 * where it can be (1.123.0, the operator's answer) -- but a fact
	 * about the binary, which the broker puts in before rendering: an
	 * older dnsmasq refuses the whole file over a directive it does not
	 * know, and Debian 12's may be one. Never stored. */
	CacheRR bool `json:"-"`

	/* FastRetry is whether this dnsmasq takes `fast-dns-retry` (1.126.0,
	 * the operator's answer): it then asks upstream again by itself when
	 * an answer has not come within FastRetryMs, instead of waiting for
	 * the device to ask again -- one to five seconds, felt as a page that
	 * hangs before it loads. His router's two upstreams each lost about a
	 * fifth of first answers. A fact about the binary, as CacheRR; never
	 * stored. */
	FastRetry bool `json:"-"`

	/* BackPort, when set, is where dnsmasq answers DNS: on loopback, behind
	 * Unbound, which answers the networks on 53 and asks dnsmasq only for
	 * the home's own names (1.201.0, internal/unboundconf). dnsmasq then
	 * forwards nothing, reads no blocked names and logs no lookups -- all
	 * of that is Unbound's -- and tells devices by DHCP to ask this machine.
	 * The broker's, never stored, as FastRetry. */
	BackPort int `json:"-"`

	// StaticLeases pin an address to a hardware address.
	StaticLeases []StaticLease `json:"static_leases,omitempty"`

	/* LocalNames are names this resolver answers for itself.
	 *
	 * "nas.lan -> 10.0.0.14", answered from here and never sent upstream.
	 * Worth having on an appliance: a household refers to its own machines
	 * by name, and the alternative is editing /etc/hosts on every device.
	 *
	 * Rendered as `address=/name/ip`, which answers for the name and every
	 * subdomain of it. That is dnsmasq's own behaviour for this directive
	 * and it is the useful one -- a name given to a machine usually wants
	 * to cover whatever it serves.
	 */
	LocalNames []LocalName `json:"local_names,omitempty"`

	/* LocalOnly refuses queries that did not come from a directly
	 * connected network.
	 *
	 * dnsmasq's `local-service`. On an appliance this should be on: a
	 * resolver answering the uplink is an open resolver, which gets found
	 * and used to amplify traffic at somebody else. The firewall already
	 * blocks port 53 from the uplink (1.2.2), so this is the second of two
	 * independent measures -- worth having both, because one of them is a
	 * ruleset somebody can edit.
	 *
	 * A pointer so absent and false differ: a configuration written before
	 * this existed has no opinion and should get the safe default.
	 */
	LocalOnly *bool `json:"local_only,omitempty"`

	/* BlocklistDir is a directory of generated fragments dnsmasq reads.
	 *
	 * A directory rather than a list of files: lists are added and removed
	 * from the panel, and `conf-dir` means that costs a file appearing or
	 * going away rather than a rewrite of this configuration and a restart
	 * of the resolver. dnsmasq re-reads the directory on SIGHUP, which is
	 * the one thing SIGHUP is good for here.
	 *
	 * Empty leaves it out entirely, so a machine with no blocklists has no
	 * directive pointing at an empty directory.
	 */
	BlocklistDir string `json:"blocklist_dir,omitempty"`

	/* BlocklistFile is the one file dnsmasq reads the blocked names from
	 * (1.126.0, the operator's choice A), as `servers-file=`: every
	 * enabled list in BlocklistDir, put together by the broker as
	 * `server=/name/` lines.
	 *
	 * Not conf-dir any more. dnsmasq does NOT re-read conf-dir on SIGHUP
	 * -- 1.12.0's note said it did; dnsmasq 2.91, measured at 1.126.0, does
	 * not: a list's file removed and the signal sent, its names were still
	 * blocked, and a new file's names were not. So a list switched on or
	 * off, a refresh, and the household page's fifteen minutes did nothing
	 * until dnsmasq happened to restart. A servers-file IS re-read on
	 * SIGHUP, and `server=/name/` with no address answers NXDOMAIN, as
	 * `address=/name/` did.
	 *
	 * Read on SIGHUP by dnsmasq's own account, not root: so the file is
	 * world-readable in a directory dnsmasq can enter. When it cannot read
	 * it, dnsmasq keeps the names it had, without a word. Empty: no
	 * blocklists. */
	BlocklistFile string `json:"blocklist_file,omitempty"`

	// LogFacility is where dnsmasq writes, including the statistics block
	// SIGUSR1 produces. The panel needs to know it to read those back.
	LogFacility string `json:"log_facility,omitempty"`

	/* LogQueries turns on a log line for every lookup.
	 *
	 * The only way to count blocked queries. Measured rather than assumed:
	 * dnsmasq's statistics block does not separate them -- three blocked
	 * lookups landed in "queries answered locally 3", the same bucket as
	 * cache hits -- and the query log is the only place a blocked name is
	 * distinguishable, as `config <name> is NXDOMAIN`.
	 *
	 * Off by default, and the cost is why: one to three lines per lookup,
	 * so a household doing a few hundred thousand a day writes hundreds of
	 * megabytes. Rotation has to be installed first, which is a real
	 * prerequisite rather than advice.
	 *
	 * It is also a record of every name every device on the network asked
	 * for, sitting in a file. That is a bigger decision than a counter on
	 * a page, and it should be made deliberately.
	 */
	LogQueries bool `json:"log_queries,omitempty"`
	/* LogQueriesToday is LogQueries "for today only" (1.158.0, decision
	 * 255): the broker switches both off at midnight. Not rendered. */
	LogQueriesToday bool `json:"log_queries_today,omitempty"`

	/* DeviceScript is run by dnsmasq on every lease, with what the device
	 * said about itself in its request -- which the panel uses to show
	 * "Android phone or tablet" under a device's name (1.91.8, see
	 * scripts/panel-dhcp-device and internal/devid).
	 *
	 * Set by the broker, which knows where it installed the script; empty
	 * leaves it out. A missing script does not stop dnsmasq (measured:
	 * it starts and the call fails), so a stale path costs the feature,
	 * not the LAN.
	 */
	DeviceScript string `json:"device_script,omitempty"`

	/* DeviceScriptUser is the account the script runs as: dnsmasq's own,
	 * rather than dnsmasq's default of root, because what the script
	 * handles was typed by the device.
	 *
	 * AN ACCOUNT THAT DOES NOT EXIST STOPS DNSMASQ -- "unknown user or
	 * group", measured against 2.91 -- and `dnsmasq --test` passes it. So
	 * the broker sets this only after looking the account up, and empty
	 * leaves the line out (the script then runs as root).
	 */
	DeviceScriptUser string `json:"device_script_user,omitempty"`

	/* SelfNames are names this resolver answers with the LAN interface's
	 * own address (1.91.15): "panel", and the machine's hostname.
	 *
	 * Rendered as `interface-name=<name>,<Interface>`, which answers with
	 * whatever address the interface holds NOW -- so a changed LAN subnet
	 * needs nothing edited. And it takes precedence over /etc/hosts, which
	 * matters: stock Debian maps the machine's own hostname to 127.0.1.1
	 * there, and dnsmasq serves /etc/hosts to the network, so a device
	 * asking for "raspberrypi" was told 127.0.1.1 -- its OWN loopback.
	 * Measured against dnsmasq 2.91: 127.0.1.1 without the directive, the
	 * interface's address with it.
	 *
	 * Set by the broker, never by a caller -- see ownBrokerFields.
	 */
	SelfNames []string `json:"self_names,omitempty"`

	/* Domain is the home's own domain (1.138.0, decision 197): handed to
	 * every device by DHCP as its search domain, never sent upstream, and
	 * every local name, this machine's own names and the devices' own
	 * answer under it too -- "media" is then found as media.home.arpa.
	 * The operator's laptop (systemd-resolved) never asked the router for
	 * "media" at all: it does not send a one-word name to DNS, and the
	 * router handed out no search domain. A pointer, as MinCacheTTL:
	 * absent (every model written before) is DefaultDomain; "" is none. */
	Domain *string `json:"domain,omitempty"`
}

// DefaultDomain is the home's domain when none was chosen: RFC 8375's, for homes.
const DefaultDomain = "home.arpa"

// HomeDomain is the domain in effect: the default when the model has none, "" when it is off.
func (c *Config) HomeDomain() string {
	if c.Domain == nil {
		return DefaultDomain
	}
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(*c.Domain), "."))
}

// LocalName is a name this resolver answers for, and the address it gives.
type LocalName struct {
	Name    string `json:"name"`
	Address string `json:"address"`
}

// StaticLease pins one device to one address.
type StaticLease struct {
	MAC     string `json:"mac"`
	Address string `json:"address"`
	Name    string `json:"name,omitempty"`
}

var (
	// Interface names: the same constraint the net module applies, since
	// this one also ends up in a config file dnsmasq parses.
	ifaceRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._@-]{0,14}$`)
	macRE   = regexp.MustCompile(`^([0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}$`)
	// A path and an account name end up on a line of their own in a
	// file dnsmasq parses; nothing else is needed and nothing else is let
	// through.
	scriptRE     = regexp.MustCompile(`^/[A-Za-z0-9._/-]{1,200}$`)
	scriptUserRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	// A lease name becomes a hostname dnsmasq will answer for, so it has
	// to be a legal label rather than arbitrary text.
	nameRE = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
)

// ValidName reports whether n can be a name this resolver answers for: a
// single DNS label, as lease names and self names must be.
func ValidName(n string) bool { return nameRE.MatchString(n) }

// Problem is one reason a config was refused.
type Problem struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

func (p Problem) Error() string { return p.Field + ": " + p.Reason }

// Validate returns everything wrong with the config, rather than the first
// thing -- a form showing one error at a time makes somebody submit five
// times to learn five things.
func (c *Config) Validate() []Problem {
	var out []Problem
	add := func(field, reason string) { out = append(out, Problem{field, reason}) }

	if !ifaceRE.MatchString(c.Interface) {
		add("interface", "must be an interface name")
	}
	if c.DeviceScript != "" && !scriptRE.MatchString(c.DeviceScript) {
		add("device_script", "must be an absolute path")
	}
	/* Paths rendered into the file, held to the same pattern (1.92.1): a
	 * newline in either was a directive of the caller's choosing -- the
	 * model's own way to `dhcp-script=` -- and a comma in conf-dir's
	 * starts its suffix list. Found by the broker's model-injection
	 * check. The broker also owns both now; this holds whoever renders. */
	if c.BlocklistDir != "" && !scriptRE.MatchString(c.BlocklistDir) {
		add("blocklist_dir", "must be an absolute path")
	}
	if c.BlocklistFile != "" && !scriptRE.MatchString(c.BlocklistFile) {
		add("blocklist_file", "must be an absolute path")
	}
	if c.Encrypted && c.BlocklistFile == "" {
		add("encrypted", "needs the blocked names' file, where the plain servers go while it does not answer")
	}
	if c.LogFacility != "" && !scriptRE.MatchString(c.LogFacility) {
		add("log_facility", "must be an absolute path")
	}
	if c.DeviceScriptUser != "" && !scriptUserRE.MatchString(c.DeviceScriptUser) {
		add("device_script_user", "must be an account name")
	}
	for i, n := range c.SelfNames {
		if !nameRE.MatchString(n) {
			add(fmt.Sprintf("self_names[%d]", i), "must be a single DNS label")
		}
	}

	from := net.ParseIP(c.DHCPFrom)
	to := net.ParseIP(c.DHCPTo)
	if from == nil {
		add("dhcp_from", "must be an IP address")
	}
	if to == nil {
		add("dhcp_to", "must be an IP address")
	}
	/* The pool has to run forwards. dnsmasq refuses a reversed range at
	 * startup, so this would be caught -- but by then the daemon is down
	 * and the LAN has no DHCP, which is a much worse way to find out than
	 * a message on the form. */
	if from != nil && to != nil && compareIP(from, to) > 0 {
		add("dhcp_to", "the end of the range is before the start")
	}

	if c.LeaseHours <= 0 {
		add("lease_hours", "must be at least an hour")
	}

	for _, s := range []struct{ field, val string }{
		{"router", c.Router}, {"dns_server", c.DNSServer},
	} {
		if s.val != "" && net.ParseIP(s.val) == nil {
			add(s.field, "must be an IP address")
		}
	}

	for i, u := range c.Upstreams {
		// An upstream may carry a port: dnsmasq's own syntax is
		// address#port, and a resolver on a non-standard port is a real
		// arrangement.
		host := u
		if at := strings.LastIndex(u, "#"); at >= 0 {
			host = u[:at]
			if p, err := strconv.Atoi(u[at+1:]); err != nil || p < 1 || p > 65535 {
				add(fmt.Sprintf("upstreams[%d]", i), "the port after # is not a port")
			}
		}
		if net.ParseIP(host) == nil {
			add(fmt.Sprintf("upstreams[%d]", i), "must be an IP address, optionally with #port")
		}
	}

	if c.CacheSize < 0 {
		add("cache_size", "cannot be negative")
	}
	if d := c.HomeDomain(); d != "" {
		ok := len(d) <= 200
		for _, label := range strings.Split(d, ".") {
			ok = ok && nameRE.MatchString(label)
		}
		if !ok {
			add("domain", "must be a domain name, like home.arpa, or empty for none")
		}
	}
	if c.MinCacheTTL != nil && (*c.MinCacheTTL < 0 || *c.MinCacheTTL > MaxMinCacheTTL) {
		add("min_cache_ttl", fmt.Sprintf("must be 0 (off) to %d seconds", MaxMinCacheTTL))
	}

	/* A local name has to be a name dnsmasq will match and an address it
	 * can answer with. A malformed one is not rejected by dnsmasq --
	 * `address=/nonsense/` is valid syntax that answers for a name nobody
	 * will ask for -- so this is the only place it gets caught.
	 */
	seenName := map[string]bool{}
	for i, n := range c.LocalNames {
		field := fmt.Sprintf("local_names[%d]", i)
		host := strings.TrimSuffix(n.Name, ".")
		if host == "" {
			add(field+".name", "must be a name")
		} else {
			for _, label := range strings.Split(host, ".") {
				if !nameRE.MatchString(label) {
					add(field+".name", "each part must be a hostname label")
					break
				}
			}
		}
		if net.ParseIP(n.Address) == nil {
			add(field+".address", "must be an IP address")
		}
		/* Two entries for one name is dnsmasq answering with whichever it
		 * read last, which is not something anybody chose. */
		key := strings.ToLower(host)
		if seenName[key] {
			add(field+".name", "this name already has an address")
		}
		seenName[key] = true
	}

	seen := map[string]bool{}
	for i, l := range c.StaticLeases {
		field := fmt.Sprintf("static_leases[%d]", i)
		if !macRE.MatchString(l.MAC) {
			add(field+".mac", "must be a hardware address")
		}
		if net.ParseIP(l.Address) == nil {
			add(field+".address", "must be an IP address")
		}
		if l.Name != "" && !nameRE.MatchString(l.Name) {
			add(field+".name", "must be a hostname label")
		}
		/* Two leases for one MAC is dnsmasq answering unpredictably: it
		 * takes the first and ignores the rest, so the second entry looks
		 * configured and does nothing. Refused rather than silently
		 * dropped. */
		key := strings.ToLower(l.MAC)
		if seen[key] {
			add(field+".mac", "this hardware address already has a static lease")
		}
		seen[key] = true
	}

	return out
}

// compareIP orders two addresses of the same family.
func compareIP(a, b net.IP) int {
	a4, b4 := a.To4(), b.To4()
	if a4 != nil && b4 != nil {
		return bytesCompare(a4, b4)
	}
	return bytesCompare(a.To16(), b.To16())
}

func bytesCompare(a, b net.IP) int {
	for i := range a {
		if i >= len(b) {
			return 1
		}
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

// DefaultMinCacheTTL and MaxMinCacheTTL are the minimum cache lifetime's
// default and dnsmasq's own ceiling, in seconds.
const (
	DefaultMinCacheTTL = 60
	MaxMinCacheTTL     = 3600
)

// MinCacheTTLSeconds is the minimum cache lifetime in effect: the default
// when the model has none, 0 when it is off.
func (c *Config) MinCacheTTLSeconds() int {
	if c.MinCacheTTL == nil {
		return DefaultMinCacheTTL
	}
	return *c.MinCacheTTL
}

// Render produces the file dnsmasq reads.
func (c *Config) Render(now time.Time) (string, error) {
	if errs := c.Validate(); len(errs) > 0 {
		msgs := make([]string, 0, len(errs))
		for _, e := range errs {
			msgs = append(msgs, e.Error())
		}
		return "", fmt.Errorf("invalid dnsmasq configuration: %s", strings.Join(msgs, "; "))
	}

	var b strings.Builder
	p := func(format string, args ...any) {
		fmt.Fprintf(&b, format+"\n", args...)
	}

	p("# generated by the panel, version %d, %s", Version, now.UTC().Format(time.RFC3339))
	p("#")
	p("# Written by the panel. Edits here are replaced the next time it")
	p("# writes this file -- change the settings in the panel instead.")
	p("")

	/* Serve the LAN and nothing else.
	 *
	 * `interface`, and a binding mode that makes it binding rather than
	 * advisory: without one dnsmasq listens on the wildcard address and
	 * filters by interface, which means the port is open on the uplink even
	 * though queries arriving there are ignored. With one, the socket is
	 * not there at all.
	 *
	 * bind-dynamic, NOT bind-interfaces, since 1.91.4. With bind-interfaces
	 * a named interface that does not exist yet is fatal, and at boot on
	 * the first installed appliance it did not:
	 *
	 *	dnsmasq[389]: unknown interface enp2s0
	 *	dnsmasq[389]: FAILED to start up
	 *
	 * so the LAN had no DHCP until somebody started it by hand.
	 * bind-dynamic warns, binds loopback, and binds the interface's address
	 * the moment it appears -- measured against dnsmasq 2.91 with a veth
	 * pair created after the daemon started, and it bound nothing else.
	 *
	 * Never both: dnsmasq refuses to start with the two together ("cannot
	 * set --bind-interfaces and --bind-dynamic"), which its own --test does
	 * not catch. TestTheConfigActuallyStarts runs the daemon for that.
	 */
	p("interface=%s", c.Interface)
	p("bind-dynamic")
	p("")
	if c.BackPort > 0 {
		p("# DNS is Unbound's, on port 53; dnsmasq answers the home's own names")
		p("# for it here, on loopback, and hands out addresses.")
		p("port=%d", c.BackPort)
		p("listen-address=127.0.0.1")
		p("")
	}

	p("# DHCP for the network behind this appliance.")
	p("dhcp-range=%s,%s,%dh", c.DHCPFrom, c.DHCPTo, c.LeaseHours)
	if c.Router != "" {
		p("dhcp-option=option:router,%s", c.Router)
	}
	if c.DNSServer != "" {
		p("dhcp-option=option:dns-server,%s", c.DNSServer)
	} else if c.BackPort > 0 {
		// Not on 53, dnsmasq no longer names itself: this machine, said outright.
		p("dhcp-option=option:dns-server,0.0.0.0")
	}
	p("")

	if d := c.HomeDomain(); d != "" {
		/* The home's domain (1.138.0): handed out as the devices' domain
		 * and search domain (options 15 and 119), answered here and never
		 * asked upstream; devices that give a name when they ask for an
		 * address are found under it too. */
		p("# The home's own domain: every device searches it, and it stays here.")
		p("domain=%s", d)
		p("dhcp-option=option:domain-search,%s", d)
		p("local=/%s/", d)
		p("")
	}

	if len(c.StaticLeases) > 0 {
		p("# Devices pinned to an address.")
		/* Sorted, so the same set of leases renders identically every
		 * time. The commit path compares the candidate against what is
		 * installed; a file that differed only in ordering would reload
		 * dnsmasq on every poll. */
		leases := make([]StaticLease, len(c.StaticLeases))
		copy(leases, c.StaticLeases)
		sort.SliceStable(leases, func(i, j int) bool {
			return strings.ToLower(leases[i].MAC) < strings.ToLower(leases[j].MAC)
		})
		for _, l := range leases {
			if l.Name != "" {
				p("dhcp-host=%s,%s,%s", strings.ToLower(l.MAC), l.Address, l.Name)
			} else {
				p("dhcp-host=%s,%s", strings.ToLower(l.MAC), l.Address)
			}
		}
		p("")
	}

	p("# Where this resolver asks.")
	if c.BackPort > 0 {
		p("# Nowhere: Unbound asks the internet. What is not the home's is refused.")
		p("no-resolv")
		p("bogus-priv")
	} else if c.Encrypted {
		p("# Encrypted DNS: dnscrypt-proxy, over HTTPS to Cloudflare and Quad9.")
		p("# While it does not answer, the panel adds the plain servers to the")
		p("# blocked names' file and takes them away again when it does.")
		p("no-resolv")
		p("server=%s", EncryptedServer)
	} else if len(c.Upstreams) > 0 {
		/* no-resolv, and this is the line that matters.
		 *
		 * Without it dnsmasq uses the servers below *and* everything in
		 * /etc/resolv.conf -- on an appliance, whatever the uplink's DHCP
		 * supplied. A daemon configured with two upstreams was found
		 * using four, three of them inherited, with no way to tell which
		 * answered any given query. Naming upstreams and then also using
		 * the ISP's is not a configuration anybody intends.
		 */
		p("no-resolv")
		for _, u := range c.Upstreams {
			p("server=%s", u)
		}
	} else {
		p("# None configured, so dnsmasq uses /etc/resolv.conf -- whatever")
		p("# the uplink supplied.")
	}
	p("")

	if len(c.LocalNames) > 0 {
		p("# Names this resolver answers for itself. Never sent upstream.")
		/* Sorted, for the same reason the static leases are: the commit
		 * path compares a candidate against what is installed, and a file
		 * that differed only in ordering would restart dnsmasq on every
		 * poll -- which drops the cache. */
		names := make([]LocalName, len(c.LocalNames))
		copy(names, c.LocalNames)
		sort.SliceStable(names, func(i, j int) bool {
			return strings.ToLower(names[i].Name) < strings.ToLower(names[j].Name)
		})
		d := c.HomeDomain()
		for _, n := range names {
			host := strings.TrimSuffix(n.Name, ".")
			p("address=/%s/%s", host, n.Address)
			// A one-word name under the home's domain too (1.138.0), which is how a device's search finds it.
			if d != "" && !strings.Contains(host, ".") {
				p("address=/%s.%s/%s", host, d, n.Address)
			}
		}
		p("")
	}

	/* Refuse queries from anywhere but the connected networks.
	 *
	 * The firewall blocks port 53 from the uplink as well (1.2.2). Two
	 * independent measures for one risk, deliberately: the firewall rule
	 * is a ruleset somebody can edit, and an open resolver is found and
	 * abused within hours of being reachable.
	 */
	if c.AnswersLocallyOnly() {
		p("# Answer only the networks this machine is directly attached to.")
		p("local-service")
		p("")
	}

	p("# Caching, which is most of why clients are pointed here.")
	if c.CacheSize > 0 {
		p("cache-size=%d", c.CacheSize)
	} else {
		p("# cache-size unset, so dnsmasq's own default applies. Note that")
		p("# cache-size=0 would disable the cache, which is why zero here")
		p("# means \"default\" rather than being written out.")
	}
	if c.FastRetry && c.BackPort == 0 {
		p("# An upstream answer not back within this many milliseconds is")
		p("# asked for again by dnsmasq itself, not left to the device.")
		p("fast-dns-retry=%d", FastRetryMs)
	}
	if c.CacheRR {
		/* Apple's systems and Chrome ask for an HTTPS record beside nearly
		 * every address; dnsmasq caches only the common types unless told,
		 * so each of those went upstream every time (1.123.0: the
		 * operator's R5S answered 7% from cache). */
		p("# HTTPS and SVCB lookups cached as well: asked beside nearly every")
		p("# address by Apple's systems and Chrome.")
		p("cache-rr=SVCB,HTTPS")
	}
	if ttl := c.MinCacheTTLSeconds(); ttl > 0 {
		p("# Answers kept at least this long, whatever lifetime the site gave.")
		p("min-cache-ttl=%d", ttl)
	}
	p("")

	if c.BlocklistFile != "" && c.BackPort == 0 {
		p("# Blocked names, every enabled list, put together by the panel and")
		p("# re-read when it signals (SIGHUP). See BlocklistFile.")
		p("servers-file=%s", c.BlocklistFile)
		p("")
	}

	if len(c.SelfNames) > 0 {
		p("# This machine, by name, at whatever address the LAN interface has.")
		d := c.HomeDomain()
		for _, n := range c.SelfNames {
			p("interface-name=%s,%s", n, c.Interface)
			if d != "" {
				p("interface-name=%s.%s,%s", n, d, c.Interface)
			}
		}
		p("")
	}

	if c.DeviceScript != "" {
		p("# What each device says about itself when it asks for an")
		p("# address, for the panel's device list. Renewals too, so a device")
		p("# that already had a lease is recognised without reconnecting.")
		p("dhcp-script=%s", c.DeviceScript)
		if c.DeviceScriptUser != "" {
			p("dhcp-scriptuser=%s", c.DeviceScriptUser)
		}
		p("script-on-renewal")
		p("")
	}

	if c.LogFacility != "" {
		p("# The panel reads its statistics back out of this file, after")
		p("# sending SIGUSR1 -- see internal/dnsmasqstats.")
		p("log-facility=%s", c.LogFacility)
	}

	if c.LogQueries && c.BackPort == 0 {
		p("")
		p("# A line per lookup. This is the only way to count blocked")
		p("# queries -- dnsmasq's own statistics put them in the same")
		p("# bucket as cache hits -- and it is expensive: one to three")
		p("# lines per query, and a record of every name every device")
		p("# asked for.")
		p("log-queries")
	}

	return b.String(), nil
}

// EncryptedServer is where encrypted DNS answers: dohproxy.Listen.
const EncryptedServer = "127.0.2.1"

/* Fallback is the plain servers asked while encrypted DNS does not
 * answer: the configured upstreams, or the default ones when none are
 * (the uplink's resolv.conf cannot be added and taken away by a signal). */
func (c Config) Fallback() []string {
	if len(c.Upstreams) > 0 {
		return append([]string{}, c.Upstreams...)
	}
	return Default("", "").Upstreams
}

/* FastRetryMs is fast-dns-retry's first wait (1.126.0): half a second,
 * well past a normal answer (15-75 ms on the operator's line) and well
 * short of a device's own retry (1-5 s). dnsmasq keeps retrying, backing
 * off, for ten seconds (its default). */
const FastRetryMs = 500

// Default is the configuration a fresh appliance starts with.
//
// Takes the LAN interface and its address, both of which the appliance
// already knows, and derives the rest: a pool in the same /24, the
// appliance as router and resolver, and public upstreams.
func Default(iface, lanAddr string) *Config {
	c := &Config{
		Version:    Version,
		Interface:  iface,
		LeaseHours: 12,
		/* Named upstreams rather than the uplink's, because an appliance
		 * whose resolution depends on the ISP's resolvers inherits their
		 * outages and their interception. A deployment that would rather
		 * use them can clear this and get no-resolv omitted. */
		Upstreams:   []string{"1.1.1.1", "9.9.9.9"},
		CacheSize:   1000,
		LogFacility: "/var/log/dnsmasq.log",
		/* Pointed at the directory even though a fresh appliance has no
		 * lists enabled: the directive costs nothing when the directory
		 * is empty, and having it there means turning a list on is a file
		 * appearing rather than a configuration change and a restart. */
		BlocklistDir: "/var/db/panel/blocklists",
		/* Beside the panel's dnsmasq settings, and a dot file, which
		 * dnsmasq's conf-dir always skips -- Debian's dnsmasq reads every
		 * other file in /etc/dnsmasq.d as configuration, and names loaded
		 * that way would never go on a reload. */
		BlocklistFile: "/etc/dnsmasq.d/.panel-blocked.servers",
	}

	/* The pool: .100 to .200 of whatever /24 the LAN address sits in.
	 *
	 * Derived rather than asked for, and deliberately not the whole
	 * range: leaving .2-.99 free means static assignments and the
	 * appliance itself do not collide with the pool, which is the
	 * convention every home router follows and the reason a person
	 * setting a static address picks a low number.
	 */
	if ip := net.ParseIP(lanAddr); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			c.Router = lanAddr
			c.DNSServer = lanAddr
			base := fmt.Sprintf("%d.%d.%d.", v4[0], v4[1], v4[2])
			c.DHCPFrom = base + "100"
			c.DHCPTo = base + "200"
		}
	}
	return c
}

// AnswersLocallyOnly reports whether queries from outside the connected
// networks are refused, defaulting to true.
//
// True by default because an open resolver is a liability and a
// configuration with no opinion should not be one. A deployment that
// genuinely wants to answer the world can say so.
func (c *Config) AnswersLocallyOnly() bool {
	return c.LocalOnly == nil || *c.LocalOnly
}
