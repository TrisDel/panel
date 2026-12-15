// Package wgconf models the WireGuard configuration the panel owns and
// renders it as a wg-quick file.
//
// The same shape as internal/nftconf and internal/dnsmasqconf: a model the
// panel edits, a renderer producing what the tool reads, and validation
// that refuses a configuration which would not work.
//
// # WHAT IS DIFFERENT ABOUT THIS ONE
//
// nftables and dnsmasq both offer a check mode -- `nft -c -f` and
// `dnsmasq --test` -- so a candidate can be checked before it is
// installed. WireGuard has no equivalent: `wg-quick up` either works or
// leaves a half-configured interface behind. So the validation here is
// doing more work than its counterparts, because it is the only check
// there is before the thing is applied.
//
// # KEYS
//
// A WireGuard key is 32 bytes of Curve25519, base64-encoded: 44 characters
// ending in '='. The private key of the interface and the public key of
// each peer are the same shape, which is a trap worth naming -- pasting a
// private key where a public one belongs produces a configuration that
// loads and never connects, with nothing anywhere saying why. Nothing here
// can tell them apart, so the field names have to carry the weight and the
// UI has to be careful.
package wgconf

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Version is the model version, written into the rendered file.
const Version = 1

// Config is the WireGuard interface the panel manages.
type Config struct {
	Version int `json:"version"`

	// Interface is the device name. "wg0" unless somebody has a reason.
	Interface string `json:"interface"`

	/* Label is the tunnel's name on the page (1.211.0), "Mullvad NL":
	 * the panel's alone, never in the file -- wg-quick has no such thing. */
	Label string `json:"label,omitempty"`

	/* PrivateKey is this machine's own key.
	 *
	 * Stored, because WireGuard needs it in the configuration file and
	 * there is nowhere else for it to live. Never sent to a browser: the
	 * verb that reads this model for a page strips it, and the renderer
	 * is the only thing that sees it.
	 */
	PrivateKey string `json:"private_key,omitempty"`

	// PublicKey is derived from the private one and is safe to show --
	// peers need it to connect. Stored rather than derived on demand
	// because deriving it needs the crypto and this package does not.
	PublicKey string `json:"public_key,omitempty"`

	/* Addresses of this machine on the tunnel, with prefixes.
	 *
	 * A list, not one: a tunnel carrying both IPv4 and IPv6 has two, and
	 * the OpenBSD model this was adapted from had learned that. A single
	 * field would silently drop the second address from any imported
	 * configuration that had one.
	 */
	Addresses []string `json:"addresses"`

	/* PanelRoutes is whether the PANEL installs the tunnel's routes
	 * instead of wg-quick.
	 *
	 * Phrased this way round on purpose. The first version was
	 * `ManageRoutes`, true meaning wg-quick -- and Go's zero value is
	 * false, so every model written by an older panel would have loaded
	 * as "do not route" and rendered `Table = off`. Every existing tunnel
	 * would have come back up carrying nothing, from a field nobody set.
	 *
	 * False is wg-quick's own default and the ordinary case, which is
	 * what an absent field should mean.
	 *
	 * Not a user-facing setting: it follows split tunnelling, and the two
	 * have to move together, because `off` with no split rules means
	 * nothing goes over the tunnel at all.
	 */
	PanelRoutes bool `json:"panel_routes"`

	// MTU, when the tunnel needs one that is not the default. Imported
	// configurations often set it and dropping it changes behaviour.
	MTU int `json:"mtu,omitempty"`

	/* ListenPort is the UDP port peers connect to, and zero means this
	 * machine does not listen.
	 *
	 * The difference between the two ways a tunnel is used, and it is not
	 * cosmetic:
	 *
	 * *Serving* -- devices elsewhere dial in to reach this network. This
	 * machine listens on a fixed port, and that port has to be reachable
	 * from the internet, which means a firewall rule and usually a
	 * forwarded port on whatever is upstream.
	 *
	 * *Connecting* -- this machine dials out to somebody else's server,
	 * which is what a commercial VPN or a link to another site looks
	 * like. wg-quick picks a random source port, nothing listens, and
	 * **no firewall rule is needed** -- the replies come back on a
	 * connection this end opened, which the stateful rule already
	 * accepts.
	 *
	 * A configuration imported from a provider has no ListenPort for
	 * exactly this reason, and requiring one refused every such file.
	 */
	ListenPort int `json:"listen_port,omitempty"`

	// DNS is what peers are told to resolve through. Usually this
	// appliance, which is the point of running the tunnel to it.
	DNS string `json:"dns,omitempty"`

	Peers []Peer `json:"peers,omitempty"`
}

// Peer is one device allowed to connect.
type Peer struct {
	// Name is for the page. WireGuard neither knows nor cares.
	Name string `json:"name"`
	// PublicKey identifies the peer. This is the one field WireGuard
	// actually matches on.
	PublicKey string `json:"public_key"`
	/* AllowedIPs is what may come from this peer *and* what is routed to
	 * it. Both, which is the thing about WireGuard people get wrong:
	 * it is not a filter bolted onto a route, it is the same list used
	 * for both directions. A peer with 0.0.0.0/0 here is being told it
	 * may send anything and that everything should go to it.
	 */
	AllowedIPs []string `json:"allowed_ips"`
	// Endpoint is where to reach the peer, for peers that are themselves
	// reachable. Usually empty: a phone behind a carrier NAT has no
	// endpoint and connects outward.
	Endpoint string `json:"endpoint,omitempty"`
	// Keepalive seconds, for a peer behind NAT that needs the mapping
	// kept open. 25 is the conventional value.
	Keepalive int `json:"keepalive,omitempty"`

	/* PresharedKey is an optional extra symmetric key.
	 *
	 * Carried because imported configurations have them and dropping one
	 * gives a tunnel that handshakes and never connects -- both ends must
	 * have it or neither. Same shape as the other keys.
	 */
	PresharedKey string `json:"preshared_key,omitempty"`
}

var (
	ifaceRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,14}$`)
	// A name is for display and ends up in a comment in the rendered
	// file, so it must not contain a newline that could forge a line.
	nameRE = regexp.MustCompile(`^[^\r\n]{1,64}$`)
)

// Problem is one reason a configuration was refused.
type Problem struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

func (p Problem) Error() string { return p.Field + ": " + p.Reason }

/* ValidKey reports whether a string is a WireGuard key.
 *
 * 32 bytes, base64. Checked by decoding rather than by pattern, because
 * the length and the alphabet are both easy to match and neither catches
 * a string that is the right shape and not a key -- a truncated paste, for
 * instance, which is the commonest way this goes wrong.
 */
func ValidKey(s string) bool {
	b, err := base64.StdEncoding.DecodeString(s)
	return err == nil && len(b) == 32
}

// Validate returns everything wrong with the configuration.
//
// Everything rather than the first thing: a form showing one error at a
// time makes somebody submit five times to learn five things. And more
// thorough than its counterparts, because WireGuard has no check mode --
// this is the only check before `wg-quick up` either works or leaves a
// half-configured interface behind.
func (c *Config) Validate() []Problem {
	var out []Problem
	add := func(field, reason string) { out = append(out, Problem{field, reason}) }

	if !ifaceRE.MatchString(c.Interface) {
		add("interface", "must be an interface name")
	}
	if c.PrivateKey == "" {
		add("private_key", "is required -- generate one")
	} else if !ValidKey(c.PrivateKey) {
		add("private_key", "is not a WireGuard key")
	}
	if c.PublicKey != "" && !ValidKey(c.PublicKey) {
		add("public_key", "is not a WireGuard key")
	}

	if len(c.Addresses) == 0 {
		add("addresses", "the tunnel needs at least one address on this machine")
	}
	for i, a := range c.Addresses {
		if _, _, err := net.ParseCIDR(a); err != nil {
			/* With a prefix, not a bare address. wg-quick uses the prefix
			 * to decide how large the tunnel network is and to add a
			 * route; a bare address gets a /32 and nothing routes. */
			add(fmt.Sprintf("addresses[%d]", i),
				"must be an address with a prefix, like 10.9.0.1/24")
		}
	}
	if c.MTU != 0 && (c.MTU < 576 || c.MTU > 9000) {
		add("mtu", "is not a plausible MTU")
	}

	/* Zero is legitimate: it means this machine dials out rather than
	 * listening. An imported provider configuration has no ListenPort,
	 * and requiring one refused every one of them -- the same mistake as
	 * requiring a peer name, found the same way. */
	if c.ListenPort != 0 && (c.ListenPort < 1 || c.ListenPort > 65535) {
		add("listen_port", "must be a port, or left out if this machine dials out")
	}
	if c.DNS != "" && net.ParseIP(c.DNS) == nil {
		add("dns", "must be an IP address")
	}

	seenKey := map[string]bool{}
	seenIP := map[string]string{}
	for i, p := range c.Peers {
		field := fmt.Sprintf("peers[%d]", i)
		/* A name is optional, and requiring one was wrong.
		 *
		 * It is the panel's own concept: wg-quick has no name field, so
		 * every imported configuration arrives without one and would have
		 * failed validation. Caught by round-tripping a real file rather
		 * than by reasoning about the model, which had looked fine.
		 *
		 * Still checked when present, because it is written into the
		 * rendered file as a comment and a newline in it would forge a
		 * line.
		 */
		if p.Name != "" && !nameRE.MatchString(p.Name) {
			add(field+".name", "must be on one line")
		}
		if !ValidKey(p.PublicKey) {
			add(field+".public_key", "is not a WireGuard key")
		}
		if p.PresharedKey != "" && !ValidKey(p.PresharedKey) {
			add(field+".preshared_key", "is not a WireGuard key")
		}
		/* The same key twice is WireGuard using whichever it read last
		 * and silently ignoring the other -- so the second peer looks
		 * configured and cannot connect. */
		if seenKey[p.PublicKey] {
			add(field+".public_key", "another peer already uses this key")
		}
		seenKey[p.PublicKey] = true

		/* A peer that is this machine is a configuration that cannot
		 * work: WireGuard refuses a peer with the interface's own key,
		 * and the mistake comes from pasting the wrong key out of the
		 * panel. Worth catching by name rather than letting wg-quick
		 * fail after the interface is half up. */
		if c.PublicKey != "" && p.PublicKey == c.PublicKey {
			add(field+".public_key", "this is this machine's own key, not the peer's")
		}

		if len(p.AllowedIPs) == 0 {
			add(field+".allowed_ips", "a peer with no allowed addresses can send nothing")
		}
		for j, a := range p.AllowedIPs {
			if _, _, err := net.ParseCIDR(a); err != nil {
				add(fmt.Sprintf("%s.allowed_ips[%d]", field, j),
					"must be a network with a prefix, like 10.9.0.2/32")
				continue
			}
			/* Two peers claiming the same address is the fault that is
			 * hardest to see afterwards: WireGuard routes to whichever
			 * matches first, so one peer simply stops receiving traffic
			 * and nothing reports it. */
			if other, ok := seenIP[a]; ok {
				add(fmt.Sprintf("%s.allowed_ips[%d]", field, j),
					"peer "+other+" already has "+a)
			}
			seenIP[a] = p.Name
		}

		if p.Endpoint != "" {
			host, port, err := net.SplitHostPort(p.Endpoint)
			if err != nil || host == "" {
				add(field+".endpoint", "must be host:port")
			} else if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
				add(field+".endpoint", "the port is not a port")
			}
		}
		if p.Keepalive < 0 || p.Keepalive > 65535 {
			add(field+".keepalive", "must be a number of seconds")
		}
	}

	return out
}

// Render produces a wg-quick configuration file.
func (c *Config) Render(now time.Time) (string, error) {
	if errs := c.Validate(); len(errs) > 0 {
		msgs := make([]string, 0, len(errs))
		for _, e := range errs {
			msgs = append(msgs, e.Error())
		}
		return "", fmt.Errorf("invalid WireGuard configuration: %s", strings.Join(msgs, "; "))
	}

	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	p("# generated by the panel, version %d, %s", Version, now.UTC().Format(time.RFC3339))
	p("#")
	p("# Written by the panel. Edits here are replaced the next time it")
	p("# writes this file -- change the settings in the panel instead.")
	p("#")
	/* Said in the file because a file containing a private key gets
	 * copied, pasted into chat windows and attached to bug reports by
	 * people who have not thought about what is in it. */
	p("# This file contains this machine's private key. Anyone who has it")
	p("# can impersonate this end of the tunnel.")
	p("")

	p("[Interface]")
	p("PrivateKey = %s", c.PrivateKey)
	p("Address = %s", strings.Join(c.Addresses, ", "))
	/* Omitted when zero, rather than written as 0. `ListenPort = 0` tells
	 * wg-quick to bind port zero, which the kernel reads as "any port" --
	 * the same behaviour by luck, and a line nobody writing this by hand
	 * would produce. */
	/* `Table = off` when something else is doing the routing.
	 *
	 * wg-quick's default is to install routes for every AllowedIPs -- and
	 * with 0.0.0.0/0 that means a policy rule sending EVERY packet down
	 * the tunnel, whoever it came from. That is right for a tunnel that
	 * carries the whole machine and wrong for one where the panel is
	 * choosing which devices use it: the two rules disagree and wg-quick
	 * wins, so choosing has no effect at all.
	 *
	 * `off` tells wg-quick to bring the interface up and leave routing
	 * alone. It is written here, by the panel, because the panel knows
	 * when it applies -- a message telling somebody to add this line by
	 * hand is the appliance knowing what to do and declining to do it.
	 *
	 * NOT a user-facing setting. It follows split tunnelling, and the two
	 * have to move together: `off` with no split rules means nothing goes
	 * over the tunnel at all.
	 */
	if c.PanelRoutes {
		p("Table = off")
	}
	if c.ListenPort != 0 {
		p("ListenPort = %d", c.ListenPort)
	}
	if c.MTU != 0 {
		p("MTU = %d", c.MTU)
	}
	if c.DNS != "" {
		p("DNS = %s", c.DNS)
	}

	/* Sorted by key, so the same peers render identically every time.
	 * The commit path compares a candidate against what is installed, and
	 * a file that differed only in ordering would restart the tunnel --
	 * dropping every connected peer -- on every poll.
	 */
	peers := make([]Peer, len(c.Peers))
	copy(peers, c.Peers)
	sort.SliceStable(peers, func(i, j int) bool {
		return peers[i].PublicKey < peers[j].PublicKey
	})

	for _, peer := range peers {
		p("")
		if peer.Name != "" {
			p("# %s", peer.Name)
		}
		p("[Peer]")
		p("PublicKey = %s", peer.PublicKey)
		p("AllowedIPs = %s", strings.Join(peer.AllowedIPs, ", "))
		if peer.PresharedKey != "" {
			p("PresharedKey = %s", peer.PresharedKey)
		}
		if peer.Endpoint != "" {
			p("Endpoint = %s", peer.Endpoint)
		}
		if peer.Keepalive > 0 {
			p("PersistentKeepalive = %d", peer.Keepalive)
		}
	}

	return b.String(), nil
}

// Default is the configuration a fresh tunnel starts from.
//
// The address is a /24 out of 10.9.0.0/16 rather than something derived
// from the LAN: a tunnel network that overlaps the LAN is a tunnel whose
// peers cannot reach the LAN, and picking a range far from the usual
// 192.168 and 10.0 defaults makes that collision unlikely.
func Default(iface string, port int, dns string) *Config {
	if iface == "" {
		iface = "wg0"
	}
	if port == 0 {
		port = 51820
	}
	return &Config{
		Version:    Version,
		Interface:  iface,
		Addresses:  []string{"10.9.0.1/24"},
		ListenPort: port,
		DNS:        dns,
		Peers:      []Peer{},
	}
}

/* GenerateKey makes a new private key and its public counterpart.
 *
 * crypto/ecdh from the standard library, which does X25519 -- exactly the
 * curve WireGuard uses. No dependency on golang.org/x/crypto and no
 * shelling out to `wg genkey`, which matters because the appliance should
 * be able to create a tunnel before anybody has installed the WireGuard
 * userspace tools.
 *
 * The clamping WireGuard's own `wg genkey` applies is done by
 * crypto/ecdh internally, so the key this produces is interchangeable
 * with one from the tool.
 */
func GenerateKey() (private, public string, err error) {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(k.Bytes()),
		base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

/* PublicKeyOf derives the public key from a private one.
 *
 * So a configuration restored from a backup, or one whose public key was
 * never stored, can have it worked out rather than requiring the tunnel to
 * be recreated -- which would change the key every peer is configured
 * with.
 */
func PublicKeyOf(private string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(private)
	if err != nil || len(raw) != 32 {
		return "", fmt.Errorf("not a WireGuard private key")
	}
	k, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

/* PeerFile renders the configuration a peer device needs.
 *
 * The mirror image of the server's file: the peer's own private key, its
 * address on the tunnel, and one [Peer] section describing this appliance.
 *
 * Written here rather than in the browser because it contains a private
 * key, and a key that has been through a page has been in its memory, in a
 * fetch body and possibly in a log. The panel hands this over once and
 * keeps only the public half -- so a lost peer configuration cannot be
 * recovered, only replaced. That is WireGuard's design, and the page has
 * to say so rather than implying the panel could show it again.
 */
func PeerFile(server *Config, peerPrivate, peerAddress, endpoint, dns string) string {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	p("# Generated by the panel for one device.")
	p("# This contains that device's private key and is shown once.")
	p("")
	p("[Interface]")
	p("PrivateKey = %s", peerPrivate)
	p("Address = %s", peerAddress)
	if dns != "" {
		p("DNS = %s", dns)
	}
	p("")
	p("[Peer]")
	p("PublicKey = %s", server.PublicKey)
	/* The whole tunnel network, not just this appliance's address: a peer
	 * that can only reach 10.9.0.1 cannot reach the other peers, which is
	 * rarely what somebody setting up a VPN wants. */
	if len(server.Addresses) > 0 {
		if _, netw, err := net.ParseCIDR(server.Addresses[0]); err == nil {
			p("AllowedIPs = %s", netw.String())
		}
	}
	if endpoint != "" {
		p("Endpoint = %s", endpoint)
	}
	/* A peer behind NAT needs the mapping kept open or this appliance
	 * cannot start a conversation with it -- and a phone on mobile data is
	 * always behind NAT. 25 seconds is the conventional value and costs a
	 * few bytes a minute. */
	p("PersistentKeepalive = 25")

	return b.String()
}

/* Serves reports whether this machine listens for incoming tunnels.
 *
 * The question the firewall cares about. A tunnel that dials out needs no
 * rule -- the replies arrive on a connection this end opened, which the
 * stateful rule already accepts -- and telling somebody to open a port
 * they do not need is worse than saying nothing: it is a hole in their
 * firewall justified by the panel.
 */
func (c *Config) Serves() bool { return c.ListenPort != 0 }

/* Secrets kept off the page (1.135.2; design/appliances.md, decisions
 * 186-187). The tunnel's private key and each peer's preshared key stay
 * at the privileged end: a model or a rendered file that leaves for a
 * browser goes through these, and a model that comes back has its keys
 * put in again from what the broker holds (server.wgKeys), never from
 * the request. */

// KeptMark stands where a key was, in a rendered file sent to a page.
const KeptMark = "(kept on the panel)"

// Stripped is the model without its secrets; the public keys stay.
func (c Config) Stripped() Config {
	c.PrivateKey = ""
	if c.Peers != nil {
		peers := make([]Peer, len(c.Peers))
		copy(peers, c.Peers)
		for i := range peers {
			peers[i].PresharedKey = ""
		}
		c.Peers = peers
	}
	return c
}

var keyLineRE = regexp.MustCompile(`(?mi)^([ \t]*(?:PrivateKey|PresharedKey)[ \t]*=[ \t]*)\S[^\n]*$`)

// Redacted is a rendered file with its secrets replaced by KeptMark.
func Redacted(body string) string {
	return keyLineRE.ReplaceAllString(body, "${1}"+KeptMark)
}
