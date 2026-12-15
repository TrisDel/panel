// Package wgstate reads WireGuard's own view of a tunnel.
//
// # THE DUMP FORMAT
//
// `wg show <iface> dump` is tab-separated and stable, which is why this
// reads that rather than the human-formatted `wg show`. The layout was
// established from wireguard-tools v1.0.20260223 on a live interface, not
// from documentation:
//
//	<private>	<public>	<listen-port>	<fwmark>
//	<public>	<preshared>	<endpoint>	<allowed-ips>	<handshake>	<rx>	<tx>	<keepalive>
//
// The first line is the interface and has four fields; every line after it
// is a peer and has eight. That count is the discriminator and it is
// reliable -- there is no header and no marker.
//
// # TWO THINGS THAT WILL BITE
//
// **The first field of the first line is the private key, in plaintext.**
// Not a hash, not elided -- the actual key. It is read here only to be
// discarded, and Interface has no field to hold it. Anything that logs raw
// dump output has logged the key.
//
// **Absent values are the literal string "(none)"**, not an empty column.
// An endpoint of "(none)" means the peer has never been heard from, and
// treating that string as an address produces a page reporting a peer
// connected to a host called "(none)".
package wgstate

import (
	"strconv"
	"strings"
	"time"
)

// Interface is one tunnel.
type Interface struct {
	Name string `json:"name"`
	// PublicKey is this end's key -- what peers need to configure. The
	// private key from the same line is discarded; see the package note.
	PublicKey  string `json:"public_key"`
	ListenPort int    `json:"listen_port"`
	Peers      []Peer `json:"peers"`
}

// Peer is one configured peer and what is known about it.
type Peer struct {
	PublicKey string `json:"public_key"`
	// HasPresharedKey rather than the key itself: whether one is in use is
	// worth showing, the key is not worth carrying to a browser.
	HasPresharedKey bool `json:"has_preshared_key"`
	// Endpoint is where this peer was last heard from, empty when never.
	Endpoint   string   `json:"endpoint,omitempty"`
	AllowedIPs []string `json:"allowed_ips"`
	// LastHandshake is zero when there has never been one, which is what
	// "configured but never connected" looks like.
	LastHandshake time.Time `json:"last_handshake,omitempty"`
	RxBytes       int64     `json:"rx_bytes"`
	TxBytes       int64     `json:"tx_bytes"`
	Keepalive     int       `json:"keepalive,omitempty"`
}

/* ConnectedWithin reports whether this peer has handshaked recently.
 *
 * WireGuard has no concept of a connected peer -- it is UDP with no
 * session, and a peer that has gone away looks exactly like one that has
 * nothing to say. The best available answer is how long ago the last
 * handshake was.
 *
 * The protocol rekeys every two minutes while there is traffic, so a peer
 * heard from within three minutes is certainly there and one silent for
 * longer may simply be idle. That is why the page says "last seen" rather
 * than "connected", and why this takes the window from the caller instead
 * of deciding it here.
 */
func (p Peer) ConnectedWithin(d time.Duration) bool {
	if p.LastHandshake.IsZero() {
		return false
	}
	return time.Since(p.LastHandshake) < d
}

// none is wg's way of saying a field is absent.
const none = "(none)"

func value(s string) string {
	if s == none || s == "off" {
		return ""
	}
	return s
}

/* ParseDump reads `wg show <iface> dump` for one interface.
 *
 * name is passed in because the dump for a single interface does not carry
 * it -- `wg show all dump` prefixes every line with the interface, and the
 * single-interface form does not. Reading the single form keeps the
 * parsing simple and means the caller already knows which tunnel it asked
 * about.
 */
func ParseDump(name, out string) Interface {
	iface := Interface{Name: name, Peers: []Peer{}}

	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "\t")
		switch len(f) {
		case 4:
			/* The interface line. f[0] is the private key and is
			 * deliberately not read -- see the package note. */
			iface.PublicKey = value(f[1])
			iface.ListenPort, _ = strconv.Atoi(f[2])
		case 8:
			p := Peer{
				PublicKey:       f[0],
				HasPresharedKey: value(f[1]) != "",
				Endpoint:        value(f[2]),
				AllowedIPs:      splitIPs(f[3]),
			}
			/* A handshake of 0 means never, not 1970. Formatting that
			 * epoch as a date is how a page ends up reporting that a peer
			 * last connected during the Nixon administration. */
			if secs, err := strconv.ParseInt(f[4], 10, 64); err == nil && secs > 0 {
				p.LastHandshake = time.Unix(secs, 0).UTC()
			}
			p.RxBytes, _ = strconv.ParseInt(f[5], 10, 64)
			p.TxBytes, _ = strconv.ParseInt(f[6], 10, 64)
			if k, err := strconv.Atoi(f[7]); err == nil {
				p.Keepalive = k
			}
			iface.Peers = append(iface.Peers, p)
		default:
			/* Neither shape. Skipped rather than guessed at: a line this
			 * does not recognise is a version of wg-tools that changed the
			 * format, and inventing a peer from it would be worse than
			 * showing one fewer. */
			continue
		}
	}
	return iface
}

func splitIPs(v string) []string {
	if value(v) == "" {
		return []string{}
	}
	out := []string{}
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
