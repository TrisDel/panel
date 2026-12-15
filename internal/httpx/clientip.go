package httpx

import (
	"fmt"
	"net"
	"net/http"
	"strings"
)

// TrustedProxies decides whether an X-Forwarded-For header may be believed.
//
// A boolean "trust the header" switch is the wrong shape for this. If the
// panel is ever reachable directly, a client can set the header itself and
// choose what address appears in the audit trail and what bucket the login
// rate limiter counts against. The header is only meaningful when the machine
// that set it is one we put there, so the decision has to be made per
// connection, against the peer address the kernel reports.
type TrustedProxies struct {
	nets []*net.IPNet
}

// LoopbackOnly is the default: relayd and httpd run on the same host, so the
// only proxy worth believing is a local one.
func LoopbackOnly() *TrustedProxies {
	t, _ := ParseTrustedProxies([]string{"127.0.0.0/8", "::1/128"})
	return t
}

// None disables forwarded-header handling entirely.
func None() *TrustedProxies { return &TrustedProxies{} }

// ParseTrustedProxies accepts bare addresses and CIDR blocks.
func ParseTrustedProxies(entries []string) (*TrustedProxies, error) {
	t := &TrustedProxies{}
	for _, raw := range entries {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if _, n, err := net.ParseCIDR(raw); err == nil {
			t.nets = append(t.nets, n)
			continue
		}
		ip := net.ParseIP(raw)
		if ip == nil {
			return nil, fmt.Errorf("trusted_proxy: %q is not an address or CIDR block", raw)
		}
		bits := 32
		if ip.To4() == nil {
			bits = 128
		}
		t.nets = append(t.nets, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
	}
	return t, nil
}

// Empty reports whether any proxy is trusted at all.
func (t *TrustedProxies) Empty() bool { return t == nil || len(t.nets) == 0 }

func (t *TrustedProxies) trusts(ip net.IP) bool {
	if t == nil || ip == nil {
		return false
	}
	for _, n := range t.nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// ClientIP returns the address to attribute this request to.
//
// If the immediate peer is not a trusted proxy, the peer address is the answer
// and any forwarded header is ignored. If it is, the header is walked from the
// right, discarding hops we put there, and the first address we did not place
// is returned. Anything further left was written by someone we do not control.
func (t *TrustedProxies) ClientIP(r *http.Request) string {
	peer := peerHost(r.RemoteAddr)
	peerIP := net.ParseIP(peer)
	if !t.trusts(peerIP) {
		return peer
	}

	hops := forwardedFor(r)
	for i := len(hops) - 1; i >= 0; i-- {
		ip := net.ParseIP(hops[i])
		if ip == nil {
			// A malformed entry means we can no longer reason about the chain.
			return peer
		}
		if !t.trusts(ip) {
			return ip.String()
		}
	}
	return peer
}

func forwardedFor(r *http.Request) []string {
	var out []string
	for _, header := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(header, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

func peerHost(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}
