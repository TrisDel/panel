// Package selfcert issues the certificate the panel serves on first boot.
//
// An appliance is reachable before it has a name, so there is nothing a public
// CA could sign. It gets a self-signed certificate instead, and the console
// prints the fingerprint so the first connection can be verified rather than
// merely clicked through. Once a name exists, acme-client replaces it.
package selfcert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// DefaultValidity is deliberately long. This certificate is verified by
// fingerprint, not by a date, and an appliance that stops answering because
// nobody renewed a certificate it issued to itself is a worse outcome than a
// long-lived key.
const DefaultValidity = 3 * 365 * 24 * time.Hour

// Default locations for a certificate the panel issues itself.
//
// Not /etc/ssl/private: that directory is mode 0700 and owned by root, so an
// unprivileged process cannot traverse it whatever the key's own mode says.
// Daemons that keep keys there read them as root before dropping privilege,
// which this one does not. A certificate signed by an authority can live
// wherever you like, named explicitly.
const (
	DefaultCertPath = "/etc/panel/panel.crt"
	DefaultKeyPath  = "/etc/panel/panel.key"
)

// describeGroups names the groups a process will run with, for an error
// somebody has to act on.
//
// Every group, not just the first: "cannot be entered by group 65533"
// sends somebody to check one group, and if the account is in three the
// useful question is which of them the directory should belong to.
func describeGroups(gids []int) string {
	switch len(gids) {
	case 0:
		return "any group"
	case 1:
		return fmt.Sprintf("group %d", gids[0])
	}
	parts := make([]string, 0, len(gids))
	for _, g := range gids {
		parts = append(parts, strconv.Itoa(g))
	}
	return "any of groups " + strings.Join(parts, ", ")
}

/* Readable reports whether every directory leading to path can be
 * traversed by the account the key is for, so that a key written for
 * another account is not left somewhere that account can never open.
 *
 * gids is every group the process will run with: its primary group first,
 * then its supplementary ones. Checking only the primary group makes this
 * stricter than the kernel -- a directory owned by a group the account
 * merely belongs to is one the process can enter, and refusing to start
 * over it is refusing over something that would have worked.
 *
 * The supervisor gives each child exactly these groups (see
 * internal/supervise/child.go), so this asks the same question the kernel
 * will.
 */
func Readable(path string, gids ...int) error {
	dir := filepath.Dir(path)
	for {
		fi, err := os.Stat(dir)
		if err != nil {
			return err
		}
		mode := fi.Mode().Perm()
		st, ok := fi.Sys().(*syscall.Stat_t)
		groupOK := false
		if ok && mode&0o010 != 0 {
			for _, g := range gids {
				if int(st.Gid) == g {
					groupOK = true
					break
				}
			}
		}
		if mode&0o001 == 0 && !groupOK {
			/* Every group is named, not just the first. "cannot be
			 * entered by group 65533" sends somebody to check one group;
			 * if the account is in three, the useful question is which of
			 * them the directory should belong to. */
			return fmt.Errorf("%s is mode %o and cannot be entered by %s",
				dir, mode, describeGroups(gids))
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return nil
		}
		dir = parent
	}
}

// Resolve returns the certificate and key paths in effect.
//
// The supervisor issues the certificate and the interface serves it, in
// separate processes reading the same configuration. They have to reach the
// same answer, so the rule lives here rather than in either of them: setting
// tls_self_signed without naming paths must mean the same thing to both.
func Resolve(cert, key string, selfSigned bool) (string, string) {
	if cert != "" || key != "" {
		return cert, key
	}
	if selfSigned {
		return DefaultCertPath, DefaultKeyPath
	}
	return "", ""
}

// Options describes the certificate to issue.
type Options struct {
	Hosts    []string // DNS names and IP addresses to cover
	ValidFor time.Duration
	Org      string
}

// Result reports what Ensure found or did.
type Result struct {
	Generated   bool      `json:"generated"`
	Fingerprint string    `json:"fingerprint"`
	NotAfter    time.Time `json:"not_after"`
	Hosts       []string  `json:"hosts"`
}

// Generate issues a fresh self-signed certificate and its key, both PEM.
func Generate(opts Options) (certPEM, keyPEM []byte, err error) {
	if opts.ValidFor <= 0 {
		opts.ValidFor = DefaultValidity
	}
	if opts.Org == "" {
		opts.Org = "panel"
	}
	if len(opts.Hosts) == 0 {
		return nil, nil, fmt.Errorf("selfcert: no hosts to certify")
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}

	serialMax := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialMax)
	if err != nil {
		return nil, nil, err
	}

	now := time.Now()
	tmpl := x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			Organization: []string{opts.Org},
			CommonName:   opts.Hosts[0],
		},
		// A little slack for a machine whose clock has not been set yet, which
		// is exactly the state a freshly installed appliance is in.
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(opts.ValidFor),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	for _, h := range opts.Hosts {
		if ip := net.ParseIP(h); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, h)
		}
	}

	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}

	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return certPEM, keyPEM, nil
}

// Fingerprint is the SHA-256 of the certificate, formatted the way a browser
// shows it so the two can be compared by eye.
func Fingerprint(certPEM []byte) (string, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return "", fmt.Errorf("selfcert: not a PEM certificate")
	}
	sum := sha256.Sum256(block.Bytes)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))

	var b strings.Builder
	for i := 0; i < len(h); i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(h[i : i+2])
	}
	return b.String(), nil
}

// Inspect reads an existing certificate.
func Inspect(certPEM []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("selfcert: not a PEM certificate")
	}
	return x509.ParseCertificate(block.Bytes)
}

// LocalHosts guesses what the panel will be reached by: the machine's name,
// localhost, and every address configured on a non-loopback interface.
func LocalHosts() []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}

	if h, err := os.Hostname(); err == nil {
		add(h)
	}
	/* "panel", which the appliance's own resolver answers with its LAN
	 * address since 1.91.15 (interface-name in the dnsmasq configuration),
	 * so https://panel is a name the certificate should cover. */
	add("panel")
	add("localhost")

	addrs, err := net.InterfaceAddrs()
	if err == nil {
		var ips []string
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			ips = append(ips, ip.String())
		}
		sort.Strings(ips)
		for _, s := range ips {
			add(s)
		}
	}
	add("127.0.0.1")
	add("::1")
	return out
}

// Ensure returns the fingerprint of the certificate at certPath, issuing a new
// one if it is absent or has expired.
//
// The key is written before the certificate and with the narrow mode from the
// start; there is never a moment where a private key exists that something
// else could read.
func Ensure(certPath, keyPath string, opts Options, uid, gid int) (Result, error) {
	existing, err := os.ReadFile(certPath)
	if err == nil {
		if _, keyErr := os.Stat(keyPath); keyErr == nil {
			cert, parseErr := Inspect(existing)
			if parseErr == nil && time.Now().Before(cert.NotAfter) {
				fp, _ := Fingerprint(existing)
				return Result{
					Fingerprint: fp,
					NotAfter:    cert.NotAfter,
					Hosts:       certHosts(cert),
				}, nil
			}
		}
	} else if !os.IsNotExist(err) {
		return Result{}, err
	}

	if len(opts.Hosts) == 0 {
		opts.Hosts = LocalHosts()
	}
	certPEM, keyPEM, err := Generate(opts)
	if err != nil {
		return Result{}, err
	}

	for _, dir := range []string{filepath.Dir(certPath), filepath.Dir(keyPath)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return Result{}, err
		}
	}
	if err := writeAtomic(keyPath, keyPEM, 0o400, uid, gid); err != nil {
		return Result{}, fmt.Errorf("writing key: %w", err)
	}
	if err := writeAtomic(certPath, certPEM, 0o444, uid, gid); err != nil {
		return Result{}, fmt.Errorf("writing certificate: %w", err)
	}

	fp, err := Fingerprint(certPEM)
	if err != nil {
		return Result{}, err
	}
	cert, err := Inspect(certPEM)
	if err != nil {
		return Result{}, err
	}
	return Result{
		Generated:   true,
		Fingerprint: fp,
		NotAfter:    cert.NotAfter,
		Hosts:       certHosts(cert),
	}, nil
}

func certHosts(c *x509.Certificate) []string {
	out := append([]string{}, c.DNSNames...)
	for _, ip := range c.IPAddresses {
		out = append(out, ip.String())
	}
	return out
}

func writeAtomic(path string, body []byte, mode os.FileMode, uid, gid int) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(body); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if uid >= 0 && gid >= 0 {
		if err := os.Chown(tmp, uid, gid); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	// Chmod explicitly: the umask may have narrowed what OpenFile granted.
	if err := os.Chmod(tmp, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
