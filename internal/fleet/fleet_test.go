package fleet

import (
	"crypto/tls"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTheIdentityIsMadeOnceAndKept(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fleet")
	a, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadOrCreate(dir)
	if err != nil {
		t.Fatal(err)
	}
	if a.Fingerprint != b.Fingerprint || len(a.Fingerprint) != 64 {
		t.Errorf("%s then %s", a.Fingerprint, b.Fingerprint)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "identity.key")); fi.Mode().Perm() != 0o600 {
		t.Errorf("the key is %v", fi.Mode().Perm())
	}
	// Unreadable is not a reason to become somebody else.
	os.WriteFile(filepath.Join(dir, "identity.crt"), []byte("garbage"), 0o600)
	if _, err := LoadOrCreate(dir); err == nil {
		t.Error("a damaged identity was replaced")
	}
	if s := Short(a.Fingerprint); len(s) != 19 || strings.Count(s, "-") != 3 {
		t.Errorf("short: %s", s)
	}
}

func TestCodes(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		c, err := NewCode()
		if err != nil || len(c) != CodeLen || strings.Trim(c, codeAlphabet) != "" {
			t.Fatalf("%q %v", c, err)
		}
		seen[c] = true
	}
	if len(seen) < 199 {
		t.Error("codes repeat")
	}
	if Format("k7qm2xwd9f") != "K7QM-2XWD-9F" || Normalize(" k7qm-2xwd 9f") != "K7QM2XWD9F" {
		t.Error("format")
	}
}

/* The proof works across one TLS session and not across two: somebody in
 * the middle cannot carry it. */
func TestTheProofIsBoundToTheSession(t *testing.T) {
	host, _ := LoadOrCreate(t.TempDir())
	joiner, _ := LoadOrCreate(t.TempDir())
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{host.Cert}, ClientAuth: tls.RequireAnyClientCert, SessionTicketsDisabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	serverSide := make(chan []byte, 2)
	go func() {
		for i := 0; i < 2; i++ {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			tc := c.(*tls.Conn)
			tc.Handshake()
			x, _ := Exporter(tc.ConnectionState())
			serverSide <- x
			c.Close()
		}
	}()
	dial := func() ([]byte, string) {
		c, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
			Certificates: []tls.Certificate{joiner.Cert}, InsecureSkipVerify: true, ServerName: ServerName,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		cs := c.ConnectionState()
		x, _ := Exporter(cs)
		return x, Fingerprint(cs.PeerCertificates[0])
	}
	x1, fp := dial()
	s1 := <-serverSide
	x2, _ := dial()
	<-serverSide
	if fp != host.Fingerprint {
		t.Error("the host's key was not the one met")
	}
	const j, h = "joinerfp", "hostfp"
	k1 := PairKey("K7QM-2XWD-9F", x1)
	proof := Proof(k1, "joiner", j, h)
	ks := PairKey("k7qm2xwd9f", s1)
	if !CheckProof(ks, "joiner", j, h, proof) {
		t.Error("the same session does not agree")
	}
	if CheckProof(PairKey("K7QM2XWD9F", x2), "joiner", j, h, proof) {
		t.Error("a proof carried to another session was accepted")
	}
	if CheckProof(PairKey("K7QM2XWD9G", s1), "joiner", j, h, proof) || CheckProof(ks, "host", j, h, proof) {
		t.Error("the wrong code or the wrong side was accepted")
	}
	// About the two keys to be pinned, and no others.
	if CheckProof(ks, "joiner", "otherfp", h, proof) || CheckProof(ks, "joiner", j, "otherfp", proof) {
		t.Error("a proof about other keys was accepted")
	}
	// Stretched: a guess costs PBKDF2's rounds, not one HMAC.
	start := time.Now()
	PairKey("K7QM2XWD9F", x1)
	if d := time.Since(start); d < 20*time.Millisecond {
		t.Errorf("a guess costs %v", d)
	}
}
