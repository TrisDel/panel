package selfcert

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestGenerateProducesAUsableServerCertificate(t *testing.T) {
	certPEM, keyPEM, err := Generate(Options{Hosts: []string{"panel.example.org", "192.0.2.10"}})
	if err != nil {
		t.Fatal(err)
	}

	// The real test: does Go's TLS stack accept it as a server certificate,
	// and can a client that trusts it complete a handshake?
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("the certificate and key do not form a usable pair: %v", err)
	}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "ok")
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{pair}}
	srv.StartTLS()
	defer srv.Close()

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certPEM) {
		t.Fatal("certificate could not be added to a trust pool")
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs:    pool,
		ServerName: "panel.example.org",
	}}}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("handshake failed against the generated certificate: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "ok" {
		t.Errorf("unexpected body %q", body)
	}
}

func TestCoversBothNamesAndAddresses(t *testing.T) {
	certPEM, _, err := Generate(Options{Hosts: []string{"panel.example.org", "192.0.2.10", "::1"}})
	if err != nil {
		t.Fatal(err)
	}
	cert, err := Inspect(certPEM)
	if err != nil {
		t.Fatal(err)
	}
	if len(cert.DNSNames) != 1 || cert.DNSNames[0] != "panel.example.org" {
		t.Errorf("DNS names = %v", cert.DNSNames)
	}
	if len(cert.IPAddresses) != 2 {
		t.Errorf("IP addresses = %v", cert.IPAddresses)
	}
	// An appliance is reached by address before it has a name, so a
	// certificate that only covers the name is useless on day one.
	if err := cert.VerifyHostname("192.0.2.10"); err != nil {
		t.Errorf("certificate does not cover its own address: %v", err)
	}
}

func TestClockSkewSlack(t *testing.T) {
	certPEM, _, _ := Generate(Options{Hosts: []string{"localhost"}})
	cert, _ := Inspect(certPEM)
	if !cert.NotBefore.Before(time.Now()) {
		t.Error("a freshly installed machine may have a wrong clock; NotBefore needs slack")
	}
}

func TestFingerprintFormat(t *testing.T) {
	certPEM, _, _ := Generate(Options{Hosts: []string{"localhost"}})
	fp, err := Fingerprint(certPEM)
	if err != nil {
		t.Fatal(err)
	}
	// 32 bytes as colon-separated uppercase hex, matching what a browser shows.
	if len(fp) != 95 || strings.Count(fp, ":") != 31 {
		t.Errorf("fingerprint %q is not in the shape a browser displays", fp)
	}
	if fp != strings.ToUpper(fp) {
		t.Errorf("fingerprint should be uppercase: %q", fp)
	}

	again, _ := Fingerprint(certPEM)
	if again != fp {
		t.Error("fingerprinting must be deterministic")
	}
	if _, err := Fingerprint([]byte("not a certificate")); err == nil {
		t.Error("garbage should not fingerprint")
	}
}

func TestEnsureIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "panel.crt")
	keyPath := filepath.Join(dir, "private", "panel.key")

	first, err := Ensure(certPath, keyPath, Options{Hosts: []string{"localhost"}}, -1, -1)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Generated {
		t.Error("the first call should issue a certificate")
	}

	second, err := Ensure(certPath, keyPath, Options{Hosts: []string{"localhost"}}, -1, -1)
	if err != nil {
		t.Fatal(err)
	}
	if second.Generated {
		t.Error("a valid certificate must not be replaced on every start")
	}
	if second.Fingerprint != first.Fingerprint {
		t.Error("the fingerprint changed; an operator who verified it would be told they are under attack")
	}
}

func TestEnsureWritesTheKeyUnreadable(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "panel.crt")
	keyPath := filepath.Join(dir, "panel.key")

	if _, err := Ensure(certPath, keyPath, Options{Hosts: []string{"localhost"}}, -1, -1); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o400 {
		t.Errorf("private key mode is %o, want 400", perm)
	}
	certInfo, _ := os.Stat(certPath)
	if perm := certInfo.Mode().Perm(); perm&0o022 != 0 {
		t.Errorf("certificate mode %o is writable by group or other", perm)
	}
}

func TestEnsureReplacesAnExpiredCertificate(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "panel.crt")
	keyPath := filepath.Join(dir, "panel.key")

	certPEM, keyPEM, err := Generate(Options{Hosts: []string{"localhost"}, ValidFor: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(certPath, certPEM, 0o444)
	os.WriteFile(keyPath, keyPEM, 0o400)
	old, _ := Fingerprint(certPEM)

	// NotBefore carries an hour of slack, so a one second validity is already
	// in the past.
	time.Sleep(1100 * time.Millisecond)

	res, err := Ensure(certPath, keyPath, Options{Hosts: []string{"localhost"}}, -1, -1)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Generated {
		t.Fatal("an expired certificate should be reissued")
	}
	if res.Fingerprint == old {
		t.Error("the reissued certificate is identical to the expired one")
	}
}

func TestEnsureRecoversFromAMissingKey(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "panel.crt")
	keyPath := filepath.Join(dir, "panel.key")

	if _, err := Ensure(certPath, keyPath, Options{Hosts: []string{"localhost"}}, -1, -1); err != nil {
		t.Fatal(err)
	}
	// A half-restored backup, or an interrupted install.
	os.Remove(keyPath)

	res, err := Ensure(certPath, keyPath, Options{Hosts: []string{"localhost"}}, -1, -1)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Generated {
		t.Error("a certificate with no key is not usable and must be reissued")
	}
	if _, err := tls.LoadX509KeyPair(certPath, keyPath); err != nil {
		t.Errorf("the pair on disk is not loadable: %v", err)
	}
}

func TestLocalHostsAlwaysIncludesLoopback(t *testing.T) {
	hosts := LocalHosts()
	var haveLocalhost, haveLoop bool
	for _, h := range hosts {
		if h == "localhost" {
			haveLocalhost = true
		}
		if h == "127.0.0.1" {
			haveLoop = true
		}
	}
	if !haveLocalhost || !haveLoop {
		t.Errorf("LocalHosts must cover loopback for a port-forwarded first connection: %v", hosts)
	}
}

func TestGenerateRefusesWithNoHosts(t *testing.T) {
	if _, _, err := Generate(Options{}); err == nil {
		t.Error("a certificate covering nothing should be an error")
	}
}

// The supervisor issues the certificate and the interface serves it. If they
// disagree about where it lives, the interface refuses to start and the reason
// is nowhere near the cause.
func TestResolveAgreesAcrossProcesses(t *testing.T) {
	for _, c := range []struct {
		name              string
		cert, key         string
		selfSigned        bool
		wantCert, wantKey string
	}{
		{"self-signed with no paths", "", "", true, DefaultCertPath, DefaultKeyPath},
		{"explicit paths win", "/a.crt", "/a.key", true, "/a.crt", "/a.key"},
		{"explicit paths without self-signed", "/a.crt", "/a.key", false, "/a.crt", "/a.key"},
		{"nothing at all", "", "", false, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			gotCert, gotKey := Resolve(c.cert, c.key, c.selfSigned)
			if gotCert != c.wantCert || gotKey != c.wantKey {
				t.Errorf("got %q %q, want %q %q", gotCert, gotKey, c.wantCert, c.wantKey)
			}
		})
	}
}

// A key written for another account inside a directory that account cannot
// enter is unreadable however permissive the key's own mode is. This is what
// /etc/ssl/private looks like: mode 0700, owned by root.
func TestReadableRejectsAnUnenterableDirectory(t *testing.T) {
	// Built under a traversable root: t.TempDir gives a 0700 parent, which
	// would make every path under it unreachable and prove nothing.
	base, err := os.MkdirTemp("/tmp", "selfcert-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	shut := filepath.Join(base, "private")
	if err := os.Mkdir(shut, 0o700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(shut, "panel.key")
	if err := os.WriteFile(key, []byte("x"), 0o400); err != nil {
		t.Fatal(err)
	}

	// A group with no rights to that directory.
	if err := Readable(key, 65534); err == nil {
		t.Fatal("a key inside a 0700 directory must be reported as unreachable")
	}

	open := filepath.Join(base, "panel")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(open, "panel.key"), []byte("x"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := Readable(filepath.Join(open, "panel.key"), 65534); err != nil {
		t.Errorf("a traversable directory should be accepted: %v", err)
	}
}

func TestDefaultKeyIsNotUnderEtcSslPrivate(t *testing.T) {
	// Keeping it there looks conventional and cannot work: the panel reads its
	// key as an unprivileged account.
	if strings.Contains(DefaultKeyPath, "/etc/ssl/private") {
		t.Errorf("default key path %q is in a directory an unprivileged account cannot enter", DefaultKeyPath)
	}
}

func TestASupplementaryGroupIsEnough(t *testing.T) {
	/* The check was stricter than the kernel.
	 *
	 * The supervisor gives each child its primary group *and* its
	 * supplementary ones, so a directory owned by a group the account
	 * merely belongs to is one the process can enter. Refusing to start
	 * over that is refusing over something that would have worked -- and
	 * it is what happened on a real machine: the key was moved to a
	 * directory whose group the account was in, and the panel would not
	 * start.
	 */
	/* Not t.TempDir(): it returns <pattern>/001 and leaves <pattern> at
	 * 0700, and Readable walks every ancestor -- correctly, since a
	 * directory nobody can enter blocks everything beneath it. Chmod'ing
	 * what TempDir returns leaves the level above still closed, so the
	 * test would be measuring the temp directory rather than its own.
	 */
	dir, err := os.MkdirTemp("", "selfcert-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(dir, "etc")
	if err := os.Mkdir(inner, 0o750); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(inner)
	sys := st.Sys().(*syscall.Stat_t)
	owning := int(sys.Gid)

	key := filepath.Join(inner, "panel.key")
	os.WriteFile(key, []byte("x"), 0o640)

	// Primary group is something else; the owning group is supplementary.
	if err := Readable(key, owning+1000, owning); err != nil {
		t.Fatalf("a supplementary group should be enough: %v", err)
	}
	// And a group the account is not in at all must still be refused.
	if err := Readable(key, owning+1000); err == nil {
		t.Fatal("a directory the account cannot enter was accepted")
	}
}

func TestTheErrorNamesEveryGroup(t *testing.T) {
	// "cannot be entered by group 65533" sends somebody to check one
	// group. If the account is in three, the useful question is which of
	// them the directory should belong to.
	dir, err := os.MkdirTemp("", "selfcert-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	os.Chmod(dir, 0o755)
	inner := filepath.Join(dir, "etc")
	os.Mkdir(inner, 0o700)
	key := filepath.Join(inner, "panel.key")
	os.WriteFile(key, []byte("x"), 0o600)

	err = Readable(key, 4242, 4243)
	if err == nil {
		t.Fatal("a 0700 directory owned by root was accepted")
	}
	if !strings.Contains(err.Error(), "4242") ||
		!strings.Contains(err.Error(), "4243") {
		t.Fatalf("the error names only some of the groups: %v", err)
	}
}

// "panel" is a name the appliance answers to on its LAN (1.91.15), so a
// certificate issued for it has to cover it or https://panel warns twice.
func TestLocalHostsIncludesPanel(t *testing.T) {
	for _, h := range LocalHosts() {
		if h == "panel" {
			return
		}
	}
	t.Fatalf("LocalHosts() does not include panel: %v", LocalHosts())
}
