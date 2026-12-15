package acme_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/pem"
	"strings"
	"testing"
	"time"

	"panel/internal/acme"
	"panel/internal/acme/acmetest"
)

// solver keeps the records in the fake CA's view of the DNS.
type solver struct {
	f       *acmetest.CA
	cleaned []string
	wrong   bool
}

func (s *solver) Present(_ context.Context, fqdn, value string) error {
	if s.wrong {
		value = "not-it"
	}
	s.f.SetRecord(fqdn, value)
	return nil
}

func (s *solver) CleanUp(_ context.Context, fqdn, value string) error {
	s.cleaned = append(s.cleaned, fqdn)
	return nil
}

/* An account, an order, the DNS challenge, the certificate (1.150.0;
 * decision 232): every request signed, every nonce used once, a stale
 * one sent again. */
func TestACertificateIsObtained(t *testing.T) {
	f := acmetest.NewCA(t)
	f.Contact = "robin@example.com"
	key, _ := acme.NewKey()
	c := &acme.Client{Directory: f.Directory(), Key: key, Poll: time.Millisecond}
	ctx := context.Background()
	if _, err := c.Obtain(ctx, "home.example.com", key, &solver{f: f}); err == nil {
		t.Error("an order with no account")
	}
	if err := c.Register(ctx, "robin@example.com"); err != nil {
		t.Fatal(err)
	}
	certKey, _ := acme.NewKey()
	sol := &solver{f: f}
	chain, err := c.Obtain(ctx, "home.example.com", certKey, sol)
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(f.Requests(), "\n"))
	}
	blk, rest := pem.Decode(chain)
	cert, err := x509.ParseCertificate(blk.Bytes)
	if err != nil || cert.DNSNames[0] != "home.example.com" || !cert.PublicKey.(*ecdsa.PublicKey).Equal(&certKey.PublicKey) {
		t.Errorf("the certificate: %v %v", err, cert)
	}
	if b, _ := pem.Decode(rest); b == nil {
		t.Error("the chain lacks its issuer")
	}
	if len(sol.cleaned) != 1 || sol.cleaned[0] != "_acme-challenge.home.example.com" {
		t.Errorf("the record was not taken away: %v", sol.cleaned)
	}
	if f.Record("_acme-challenge.home.example.com") != acme.DNSValue("tok-123", &key.PublicKey) {
		t.Error("the record held something else")
	}
}

// A record that is not the right one fails the challenge, and says so.
func TestAWrongRecordFailsTheChallenge(t *testing.T) {
	f := acmetest.NewCA(t)
	key, _ := acme.NewKey()
	c := &acme.Client{Directory: f.Directory(), Key: key, Poll: time.Millisecond}
	ctx := context.Background()
	if err := c.Register(ctx, "robin@example.com"); err != nil {
		t.Fatal(err)
	}
	_, err := c.Obtain(ctx, "home.example.com", key, &solver{f: f, wrong: true})
	if err == nil || !strings.Contains(err.Error(), "the challenge failed") {
		t.Errorf("a wrong record: %v", err)
	}
}

// The key thumbprint is RFC 7638's, checked against its own example's shape.
func TestTheThumbprintIsOfTheKeysMembersInOrder(t *testing.T) {
	key, _ := acme.NewKey()
	if tp := acme.Thumbprint(&key.PublicKey); len(tp) != 43 {
		t.Errorf("a thumbprint of %d characters", len(tp))
	}
	pem1, _ := acme.KeyPEM(key)
	back, err := acme.ParseKey(pem1)
	if err != nil || !back.Equal(key) || acme.Thumbprint(&back.PublicKey) != acme.Thumbprint(&key.PublicKey) {
		t.Errorf("a key kept and read back: %v", err)
	}
}
