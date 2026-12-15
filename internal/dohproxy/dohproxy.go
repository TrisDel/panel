/* Package dohproxy is the panel's encrypted DNS (1.127.0; design/appliances.md,
 * decisions 156-158, the operator's answers): dnscrypt-proxy, Debian's
 * package, asking Cloudflare and Quad9 over HTTPS, with dnsmasq sending
 * its upstream lookups to it.
 *
 * Why: the operator's provider loses about four in ten plain DNS lookups
 * over UDP, and none over TCP, TLS or HTTPS (measured from his router,
 * 4 October). DNS over HTTPS travels on port 443 like the web.
 *
 * What the panel writes is dnscrypt-proxy's whole configuration
 * (Render): its two servers given as stamps here (Stamp), so nothing is
 * downloaded to find them; DNS over HTTPS only; no cache (dnsmasq's is
 * the one); no query log (Debian's default keeps one); listening where
 * Debian's socket unit has it, 127.0.2.1:53. */
package dohproxy

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strings"
)

// Listen is where dnscrypt-proxy answers: Debian's socket unit's address.
const Listen = "127.0.2.1"

// Server is one DNS-over-HTTPS server, by address: no lookup needed to reach it.
type Server struct {
	Name  string // the panel's name for it, in the configuration
	Addr  string // an IP address
	Host  string // the name its certificate is for
	Path  string // the DoH path
	Props uint64 // the stamp's properties
}

// A stamp's properties (the DNS stamps specification).
const (
	PropDNSSEC   uint64 = 1
	PropNoLog    uint64 = 2
	PropNoFilter uint64 = 4
)

/* Servers are the operator's choice: Cloudflare and Quad9 (decision 158),
 * as dnsmasq's plain upstreams were. Quad9 filters known malware; Cloudflare
 * does not. */
var Servers = []Server{
	{Name: "panel-cloudflare", Addr: "1.1.1.1", Host: "cloudflare-dns.com", Path: "/dns-query",
		Props: PropDNSSEC | PropNoLog | PropNoFilter},
	{Name: "panel-quad9", Addr: "9.9.9.9", Host: "dns.quad9.net", Path: "/dns-query",
		Props: PropDNSSEC | PropNoLog},
}

/* Stamp is a server's DNS stamp, for DNS over HTTPS (protocol 0x02): its
 * properties, address, no certificate hashes (the certificate is checked
 * against the host name as a browser does), host name and path. */
func Stamp(s Server) string {
	var b []byte
	b = append(b, 0x02)
	b = binary.LittleEndian.AppendUint64(b, s.Props)
	lp := func(v string) { b = append(b, byte(len(v))); b = append(b, v...) }
	lp(s.Addr)
	b = append(b, 0x00) // VLP of hashes: none
	lp(s.Host)
	lp(s.Path)
	return "sdns://" + base64.RawURLEncoding.EncodeToString(b)
}

// Marker starts the configuration the panel writes.
const Marker = "# Written by the panel (encrypted DNS)."

// Render is dnscrypt-proxy's configuration.
func Render() string {
	var b strings.Builder
	w := func(f string, v ...any) { fmt.Fprintf(&b, f+"\n", v...) }
	w("%s Replaced when the panel sets encrypted DNS up again;", Marker)
	w("# changes made here are lost.")
	w("")
	w("# Debian's socket unit listens (127.0.2.1:53); the panel's dnsmasq asks here.")
	w("listen_addresses = []")
	names := make([]string, 0, len(Servers))
	for _, s := range Servers {
		names = append(names, "'"+s.Name+"'")
	}
	w("server_names = [%s]", strings.Join(names, ", "))
	w("ipv4_servers = true")
	w("ipv6_servers = false")
	w("dnscrypt_servers = false")
	w("doh_servers = true")
	w("require_dnssec = false")
	w("require_nolog = false")
	w("require_nofilter = false")
	w("# The quicker of the two, and the other when one fails.")
	w("lb_strategy = 'p2'")
	w("timeout = 3000")
	w("keepalive = 30")
	w("# dnsmasq caches; a second cache would keep answers past what dnsmasq was told.")
	w("cache = false")
	w("# Never the machine's own resolver: that is dnsmasq, which asks here.")
	w("ignore_system_dns = true")
	w("# Not waiting at start for a probe over plain DNS, which the line loses.")
	w("netprobe_timeout = 0")
	w("log_level = 2")
	w("use_syslog = true")
	w("")
	w("# The servers by address, so nothing is looked up or downloaded to find them.")
	w("[static]")
	for _, s := range Servers {
		w("  [static.'%s']", s.Name)
		w("  stamp = '%s'", Stamp(s))
	}
	return b.String()
}
