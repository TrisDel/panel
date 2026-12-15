package wgstate

import (
	"strconv"
	"testing"
	"time"
)

/* Captured from wireguard-tools v1.0.20260223 on a live interface, not
 * composed from documentation. A tunnel with one peer that has never
 * connected -- which is the state a freshly configured peer is in, and the
 * one most likely to be got wrong.
 */
const realDump = "MNRW54xkwumXbOCKhGq50K9mnQpk0Kf72UbgyPZKEl0=\t" +
	"XONSDaJe5h1NL+z79e1WCCBxzOyMaUSvz3P6GM8tlFs=\t51899\toff\n" +
	"oh9VxHln5w/A3VEdp3pMZZr9To3hoDXQiK0QzU+DM20=\t(none)\t(none)\t" +
	"10.99.0.2/32\t0\t0\t0\t25\n"

func TestParseTheRealDump(t *testing.T) {
	got := ParseDump("wgtest", realDump)
	if got.PublicKey != "XONSDaJe5h1NL+z79e1WCCBxzOyMaUSvz3P6GM8tlFs=" {
		t.Fatalf("the interface key is wrong: %q", got.PublicKey)
	}
	if got.ListenPort != 51899 {
		t.Fatalf("listen port: %d", got.ListenPort)
	}
	if len(got.Peers) != 1 {
		t.Fatalf("expected one peer, got %d", len(got.Peers))
	}
	p := got.Peers[0]
	if p.PublicKey != "oh9VxHln5w/A3VEdp3pMZZr9To3hoDXQiK0QzU+DM20=" {
		t.Fatalf("peer key: %q", p.PublicKey)
	}
	if len(p.AllowedIPs) != 1 || p.AllowedIPs[0] != "10.99.0.2/32" {
		t.Fatalf("allowed ips: %v", p.AllowedIPs)
	}
	if p.Keepalive != 25 {
		t.Fatalf("keepalive: %d", p.Keepalive)
	}
}

func TestThePrivateKeyIsNeverKept(t *testing.T) {
	/* The first field of the first line is the actual private key in
	 * plaintext. It is read past and discarded, and Interface has nowhere
	 * to put it -- but a future field could reintroduce it by accident,
	 * so this asserts it appears nowhere in what comes back.
	 */
	const priv = "MNRW54xkwumXbOCKhGq50K9mnQpk0Kf72UbgyPZKEl0="
	got := ParseDump("wgtest", realDump)
	if got.PublicKey == priv {
		t.Fatal("the private key was read as the public key")
	}
	for _, p := range got.Peers {
		if p.PublicKey == priv || p.Endpoint == priv {
			t.Fatal("the private key ended up on a peer")
		}
	}
}

func TestNoneIsNotAValue(t *testing.T) {
	/* Absent fields are the literal string "(none)". Treating it as data
	 * gives a page reporting a peer connected to a host called "(none)"
	 * and using a preshared key called "(none)".
	 */
	p := ParseDump("wgtest", realDump).Peers[0]
	if p.Endpoint != "" {
		t.Fatalf("a peer never heard from should have no endpoint, got %q", p.Endpoint)
	}
	if p.HasPresharedKey {
		t.Fatal("(none) was taken as a preshared key")
	}
}

func TestNeverHandshakedIsNotNineteenSeventy(t *testing.T) {
	// A handshake of 0 means never. Formatting that epoch as a date is how
	// a page reports a peer that last connected in 1970.
	p := ParseDump("wgtest", realDump).Peers[0]
	if !p.LastHandshake.IsZero() {
		t.Fatalf("expected no handshake, got %v", p.LastHandshake)
	}
	if p.ConnectedWithin(3 * time.Minute) {
		t.Fatal("a peer that has never handshaked is not connected")
	}
}

func TestAPeerThatHasConnected(t *testing.T) {
	// The same shape with real values, to check the columns are not
	// transposed -- rx and tx next to each other are easy to swap.
	now := time.Now().Unix()
	dump := "priv\tpub\t51820\toff\n" +
		"peerkey\tpsk\t203.0.113.9:41414\t10.9.0.2/32,10.9.1.0/24\t" +
		strconv.FormatInt(now, 10) + "\t1234\t5678\t0\n"
	p := ParseDump("wg0", dump).Peers[0]
	if p.Endpoint != "203.0.113.9:41414" {
		t.Fatalf("endpoint: %q", p.Endpoint)
	}
	if !p.HasPresharedKey {
		t.Fatal("a preshared key was present and not noticed")
	}
	if len(p.AllowedIPs) != 2 {
		t.Fatalf("allowed ips: %v", p.AllowedIPs)
	}
	if p.RxBytes != 1234 || p.TxBytes != 5678 {
		t.Fatalf("rx/tx transposed: rx=%d tx=%d", p.RxBytes, p.TxBytes)
	}
	if !p.ConnectedWithin(3 * time.Minute) {
		t.Fatal("a peer that handshaked just now should count as seen")
	}
	if p.Keepalive != 0 {
		t.Fatalf("keepalive off should be 0, got %d", p.Keepalive)
	}
}

func TestAnInterfaceWithNoPeers(t *testing.T) {
	// `wg show` on this machine printed nothing at all before a tunnel
	// existed; an interface with no peers is the next state along.
	got := ParseDump("wg0", "priv\tpub\t51820\toff\n")
	if got.Peers == nil {
		t.Fatal("Peers must serialise as [] rather than null")
	}
	if len(got.Peers) != 0 {
		t.Fatalf("expected no peers, got %d", len(got.Peers))
	}
}

func TestNothingAtAll(t *testing.T) {
	// No tunnel configured: `wg show` prints nothing.
	got := ParseDump("wg0", "")
	if got.PublicKey != "" || len(got.Peers) != 0 {
		t.Fatalf("empty output should give an empty interface: %+v", got)
	}
}

func TestALineOfAnUnknownShapeIsSkipped(t *testing.T) {
	/* A version of wg-tools that changes the format should cost a missing
	 * peer, not an invented one.
	 */
	dump := realDump + "something\tunexpected\n"
	got := ParseDump("wgtest", dump)
	if len(got.Peers) != 1 {
		t.Fatalf("a malformed line became a peer: %+v", got.Peers)
	}
}
