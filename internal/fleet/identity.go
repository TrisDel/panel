/* Package fleet is what one panel needs to know another (1.101.0; design/
 * appliances.md, "The fleet" and decisions 32-35, 44-47): its own identity,
 * the pairing code and the proof that authenticates the key exchange, and
 * the mDNS that finds the others (mdns.go).
 *
 * # IDENTITY
 *
 * A key of its own, not the web certificate's (decision 34): the web
 * certificate is replaced when a person installs their own, and a device's
 * identity must not change with it. Ed25519, in a self-signed certificate
 * that nothing verifies against an authority -- the other devices pin it,
 * by the SHA-256 of its public key.
 */
package fleet

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Identity is this device's key and certificate.
type Identity struct {
	Cert        tls.Certificate
	Fingerprint string // hex SHA-256 of the public key
}

// Fingerprint is the pin of a certificate: the SHA-256 of its public key.
func Fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

/* Short is a fingerprint as a person compares it: the first sixteen
 * characters in fours, "3F9A-12C0-77DE-B412". Enough to tell two devices
 * apart on a page; the whole of it is what is pinned. */
func Short(fp string) string {
	fp = strings.ToUpper(fp)
	if len(fp) > 16 {
		fp = fp[:16]
	}
	var parts []string
	for len(fp) > 4 {
		parts = append(parts, fp[:4])
		fp = fp[4:]
	}
	return strings.Join(append(parts, fp), "-")
}

/* LoadOrCreate reads the identity in dir, making it the first time. The
 * key file is written 0600 and replaced atomically; a half-written key is
 * never read as an identity. */
func LoadOrCreate(dir string) (*Identity, error) {
	certPath := filepath.Join(dir, "identity.crt")
	keyPath := filepath.Join(dir, "identity.key")
	if c, err := tls.LoadX509KeyPair(certPath, keyPath); err == nil {
		return fromCert(c)
	} else if !errors.Is(err, os.ErrNotExist) {
		// Present and unreadable is not a reason to become someone else:
		// every paired device would stop recognising this one.
		if _, serr := os.Stat(certPath); serr == nil {
			return nil, fmt.Errorf("the identity in %s cannot be read: %w", dir, err)
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "panel fleet identity"},
		NotBefore:    time.Now().Add(-time.Hour),
		// Pinned, not checked against a clock (the design: no dependency
		// on the clock being right beyond the pairing itself).
		NotAfter:              time.Now().AddDate(100, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, err
	}
	write := func(path string, block *pem.Block) error {
		tmp := path + ".tmp"
		f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		if err := pem.Encode(f, block); err != nil {
			f.Close()
			return err
		}
		if err := f.Sync(); err != nil {
			f.Close()
			return err
		}
		f.Close()
		return os.Rename(tmp, path)
	}
	// The key first: a certificate with no key beside it is not read.
	if err := write(keyPath, &pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}); err != nil {
		return nil, err
	}
	if err := write(certPath, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err != nil {
		return nil, err
	}
	c, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, err
	}
	return fromCert(c)
}

func fromCert(c tls.Certificate) (*Identity, error) {
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		return nil, err
	}
	c.Leaf = leaf
	return &Identity{Cert: c, Fingerprint: Fingerprint(leaf)}, nil
}
