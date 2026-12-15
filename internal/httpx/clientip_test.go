package httpx

import (
	"net/http"
	"testing"
)

func req(remote string, xff ...string) *http.Request {
	r := &http.Request{RemoteAddr: remote, Header: http.Header{}}
	for _, v := range xff {
		r.Header.Add("X-Forwarded-For", v)
	}
	return r
}

func TestUntrustedPeerCannotSpoof(t *testing.T) {
	tp := LoopbackOnly()
	// The whole point: a client talking to us directly claims to be someone
	// else, and is ignored.
	if got := tp.ClientIP(req("203.0.113.9:5000", "10.0.0.1")); got != "203.0.113.9" {
		t.Errorf("got %q, want the real peer address", got)
	}
}

func TestTrustedProxyIsBelieved(t *testing.T) {
	tp := LoopbackOnly()
	if got := tp.ClientIP(req("127.0.0.1:5000", "198.51.100.4")); got != "198.51.100.4" {
		t.Errorf("got %q, want the forwarded address", got)
	}
}

func TestChainIsWalkedFromTheRight(t *testing.T) {
	tp, err := ParseTrustedProxies([]string{"127.0.0.1", "10.0.0.0/8"})
	if err != nil {
		t.Fatal(err)
	}
	// A client prepended a lie; the rightmost untrusted hop is the truth.
	got := tp.ClientIP(req("127.0.0.1:5000", "1.2.3.4, 198.51.100.4, 10.0.0.7"))
	if got != "198.51.100.4" {
		t.Errorf("got %q, want 198.51.100.4", got)
	}
}

func TestMultipleHeadersAreJoined(t *testing.T) {
	tp := LoopbackOnly()
	if got := tp.ClientIP(req("127.0.0.1:5000", "1.2.3.4", "198.51.100.4")); got != "198.51.100.4" {
		t.Errorf("got %q, want the last hop across both headers", got)
	}
}

func TestMalformedChainFallsBackToPeer(t *testing.T) {
	tp := LoopbackOnly()
	if got := tp.ClientIP(req("127.0.0.1:5000", "not-an-address")); got != "127.0.0.1" {
		t.Errorf("got %q, want the peer address", got)
	}
}

func TestNoneIgnoresTheHeaderEntirely(t *testing.T) {
	tp := None()
	if got := tp.ClientIP(req("127.0.0.1:5000", "198.51.100.4")); got != "127.0.0.1" {
		t.Errorf("got %q, want the peer address", got)
	}
	if !tp.Empty() {
		t.Error("None() should report Empty")
	}
}

func TestRejectsGarbageConfiguration(t *testing.T) {
	if _, err := ParseTrustedProxies([]string{"tuesday"}); err == nil {
		t.Fatal("a nonsense trusted_proxy entry must be refused at startup")
	}
}
