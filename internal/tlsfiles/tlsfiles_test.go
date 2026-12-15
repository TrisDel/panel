package tlsfiles

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// write puts a self-signed certificate for cn at cert and key.
func write(t *testing.T, cert, key, cn string, at time.Time) {
	t.Helper()
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kd, _ := x509.MarshalECPrivateKey(k)
	os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}), 0o600)
	os.Chtimes(cert, at, at)
	os.Chtimes(key, at, at)
}

func served(t *testing.T, l *Loader, sni string) string {
	t.Helper()
	c, err := l.GetCertificate(&tls.ClientHelloInfo{ServerName: sni})
	if err != nil {
		t.Fatalf("%s: %v", sni, err)
	}
	x, _ := x509.ParseCertificate(c.Certificate[0])
	return x.Subject.CommonName
}

/* The name's certificate to a browser that asks for the name, the panel's
 * own to any other; a renewal is served without a restart, and a name
 * taken away is no longer answered for (1.150.0). */
func TestTheNamesCertificateIsServedForTheName(t *testing.T) {
	d := t.TempDir()
	named := filepath.Join(d, "named")
	os.Mkdir(named, 0o700)
	t0 := time.Now().Add(-time.Hour)
	write(t, filepath.Join(d, "own.pem"), filepath.Join(d, "own.key"), "own", t0)
	now := t0
	l := &Loader{Cert: filepath.Join(d, "own.pem"), Key: filepath.Join(d, "own.key"), NamedDir: named,
		Every: time.Minute, Now: func() time.Time { return now }}

	if got := served(t, l, "home.example.com"); got != "own" {
		t.Errorf("before a name: %s", got)
	}
	write(t, filepath.Join(named, "cert.pem"), filepath.Join(named, "key.pem"), "first", t0.Add(time.Second))
	os.WriteFile(filepath.Join(named, "name"), []byte("Home.Example.com\n"), 0o600)
	os.Chtimes(filepath.Join(named, "name"), t0.Add(time.Second), t0.Add(time.Second))
	now = now.Add(2 * time.Minute)
	if got := served(t, l, "HOME.example.com"); got != "first" {
		t.Errorf("for the name: %s", got)
	}
	if got := served(t, l, ""); got != "own" {
		t.Errorf("by address: %s", got)
	}
	if got := served(t, l, "other.example.com"); got != "own" {
		t.Errorf("another name: %s", got)
	}

	// Renewed: looked at again only after Every.
	write(t, filepath.Join(named, "cert.pem"), filepath.Join(named, "key.pem"), "renewed", t0.Add(time.Minute))
	if got := served(t, l, "home.example.com"); got != "first" {
		t.Errorf("looked again too soon: %s", got)
	}
	now = now.Add(2 * time.Minute)
	if got := served(t, l, "home.example.com"); got != "renewed" {
		t.Errorf("after a renewal: %s", got)
	}

	// Half-written: what was there is kept.
	os.WriteFile(filepath.Join(named, "cert.pem"), []byte("half"), 0o600)
	os.Chtimes(filepath.Join(named, "cert.pem"), t0.Add(2*time.Minute), t0.Add(2*time.Minute))
	now = now.Add(2 * time.Minute)
	if got := served(t, l, "home.example.com"); got != "renewed" {
		t.Errorf("a half-written renewal: %s", got)
	}

	// Taken away.
	for _, f := range []string{"cert.pem", "key.pem", "name"} {
		os.Remove(filepath.Join(named, f))
	}
	now = now.Add(2 * time.Minute)
	if got := served(t, l, "home.example.com"); got != "own" || l.Name() != "" {
		t.Errorf("after removing: %s %q", got, l.Name())
	}
}
