package server

import (
	"encoding/json"

	"context"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log"
	"os"
	"panel/internal/dnsmasqconf"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/acme/acmetest"
)

func newCertsFixture(t *testing.T) (*Certs, *acmetest.CA, *[]string, string) {
	t.Helper()
	ca := acmetest.NewCA(t)
	dir := t.TempDir()
	var named []string
	c := NewCerts(CertConfig{
		StateDir: filepath.Join(dir, "state"), CertDir: filepath.Join(dir, "certs"),
		Directory: ca.Directory(), CloudflareAPI: acmetest.Cloudflare(t, ca),
		Visible:   func(context.Context, string, string) error { return nil },
		LocalName: func(name string) error { named = append(named, name); return nil },
		Poll:      time.Millisecond, Logger: log.New(io.Discard, "", 0),
	})
	os.MkdirAll(c.cfg.StateDir, 0o700)
	os.MkdirAll(c.cfg.CertDir, 0o750)
	return c, ca, &named, dir
}

func (c *Certs) waitDone(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for c.working.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
}

/* The panel's name gets its certificate (1.150.0, decisions 232 and 236):
 * the token tried on the zone first, the DNS challenge through Cloudflare,
 * the certificate and its key where panel-api reads them, the name given
 * to the router's DNS; and taken away again. */
func TestThePanelsNameGetsACertificate(t *testing.T) {
	c, ca, named, _ := newCertsFixture(t)
	ctx := context.Background()
	if p := c.Set(ctx, "home_example.com", "", "tok"); !strings.Contains(p, "not a name a certificate") {
		t.Errorf("a bad name: %q", p)
	}
	if p := c.Set(ctx, "home.example.com", "", ""); !strings.Contains(p, "token is needed") {
		t.Errorf("no token: %q", p)
	}
	if p := c.Set(ctx, "home.example.com", "", "wrong"); !strings.Contains(p, "Invalid API Token") {
		t.Errorf("a wrong token: %q", p)
	}
	if p := c.Set(ctx, "home.other.org", "", "tok"); !strings.Contains(p, "no zone") {
		t.Errorf("a name the token cannot reach: %q", p)
	}
	if _, err := os.Stat(c.tokenPath()); err == nil {
		t.Error("a token that did not work was kept")
	}
	if p := c.Set(ctx, "Home.Example.com.", "robin@example.com", "tok"); p != "" {
		t.Fatal(p)
	}
	c.waitDone(t)
	st := c.State()
	if st["name"] != "home.example.com" || st["has_token"] != true || st["not_after"] == nil || st["problem"] != nil {
		t.Fatalf("state %v\n%s", st, strings.Join(ca.Requests(), "\n"))
	}
	if _, ok := st["token"]; ok {
		t.Error("the state carries the token")
	}
	chain, err := os.ReadFile(filepath.Join(c.cfg.CertDir, "cert.pem"))
	if err != nil {
		t.Fatal(err)
	}
	blk, _ := pem.Decode(chain)
	cert, _ := x509.ParseCertificate(blk.Bytes)
	if cert == nil || cert.DNSNames[0] != "home.example.com" {
		t.Errorf("the certificate %v", cert)
	}
	for f, mode := range map[string]os.FileMode{"key.pem": 0o640, "cert.pem": 0o640, "name": 0o640} {
		fi, err := os.Stat(filepath.Join(c.cfg.CertDir, f))
		if err != nil || fi.Mode().Perm() != mode {
			t.Errorf("%s: %v %v", f, fi, err)
		}
	}
	if fi, _ := os.Stat(c.tokenPath()); fi == nil || fi.Mode().Perm() != 0o600 {
		t.Error("the token is not root's alone")
	}
	if len(*named) != 1 || (*named)[0] != "home.example.com" {
		t.Errorf("the router's DNS was given %v", *named)
	}
	// Not due: it ends in ninety days. Due inside thirty.
	if c.Due() {
		t.Error("due just after it was issued")
	}
	c.cfg.Now = func() time.Time { return time.Now().Add(61 * 24 * time.Hour) }
	if !c.Due() {
		t.Error("not due within thirty days of its end")
	}
	// Renewed with the token kept, and the account kept.
	key, _ := os.ReadFile(c.keyPath())
	if p := c.Set(ctx, "home.example.com", "robin@example.com", ""); p != "" {
		t.Fatal(p)
	}
	c.waitDone(t)
	if again, _ := os.ReadFile(c.keyPath()); string(again) != string(key) {
		t.Error("a new account for a renewal")
	}
	if p := c.Remove(); p != "" {
		t.Fatal(p)
	}
	for _, f := range []string{"cert.pem", "key.pem", "name"} {
		if _, err := os.Stat(filepath.Join(c.cfg.CertDir, f)); err == nil {
			t.Errorf("%s left", f)
		}
	}
	if c.State()["name"] != "" || c.Due() {
		t.Error("a name after it was taken away")
	}
	if _, err := os.Stat(c.tokenPath()); err == nil {
		t.Error("the token was kept after the name was taken away")
	}
}

// A challenge that fails says why, and is not tried again for a day.
func TestAFailedCertificateSaysWhyAndWaits(t *testing.T) {
	c, ca, _, _ := newCertsFixture(t)
	c.cfg.Visible = func(_ context.Context, fqdn, _ string) error {
		ca.SetRecord(fqdn, "not-it") // the DNS answers something else
		return nil
	}
	if p := c.Set(context.Background(), "home.example.com", "", "tok"); p != "" {
		t.Fatal(p)
	}
	c.waitDone(t)
	st := c.State()
	if p, _ := st["problem"].(string); !strings.Contains(p, "challenge failed") {
		t.Errorf("state %v", st)
	}
	if c.Due() {
		t.Error("tried again at once after failing")
	}
	c.cfg.Now = func() time.Time { return time.Now().Add(23 * time.Hour) }
	if c.Due() {
		t.Error("tried again within the day")
	}
	c.cfg.Now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	if !c.Due() {
		t.Error("not tried again a day later")
	}
	// While one is being asked for, another name is not taken.
	c.working.Store(true)
	if p := c.Set(context.Background(), "other.example.com", "", ""); !strings.Contains(p, "already") {
		t.Errorf("a name set while asking: %q", p)
	}
	c.working.Store(false)
	if c.State()["name"] != "home.example.com" {
		t.Errorf("the name became %v", c.State()["name"])
	}
	// Once it works, the problem is gone.
	c.cfg.Visible = func(context.Context, string, string) error { return nil }
	if p := c.Renew("again"); p != "" {
		t.Fatal(p)
	}
	c.waitDone(t)
	if st := c.State(); st["problem"] != nil || st["not_after"] == nil {
		t.Errorf("after it worked: %v", st)
	}
}

/* The router's DNS answers the panel's name with its LAN address
 * (1.150.0): from the defaults when nothing is stored, kept once, and
 * moved when the address changes -- not added twice. */
func TestTheRoutersDNSAnswersThePanelsName(t *testing.T) {
	stubStartup(t, nil)
	dir := t.TempDir()
	ctl := &DHCPControl{}
	if err := RegisterDHCPVerbs(NewRegistry(), DHCPConfig{BlocklistDir: filepath.Join(dir, "blocklists"),
		ConfPath: filepath.Join(dir, "dnsmasq.conf"), StateDir: filepath.Join(dir, "state"),
		LanIface: "eth1", LanAddr: "192.168.50.1", ServiceCmd: []string{"true"},
		BlocklistFile: filepath.Join(dir, ".panel-blocked.servers"), Control: ctl}); err != nil {
		t.Fatal(err)
	}
	stored := func() dnsmasqconf.Config {
		var m dnsmasqconf.Config
		b, _ := os.ReadFile(ctl.mgr.ModelPath())
		json.Unmarshal(b, &m)
		return m
	}
	// As when Router was off at start: nothing stored.
	os.Remove(ctl.mgr.ModelPath())
	if err := ctl.SetLocalName("home.example.com", "192.168.50.1"); err != nil {
		t.Fatal(err)
	}
	m := stored()
	if len(m.LocalNames) != 1 || m.LocalNames[0].Address != "192.168.50.1" || m.Interface != "eth1" {
		t.Fatalf("from nothing stored: %+v", m)
	}
	conf, _ := os.ReadFile(filepath.Join(dir, "dnsmasq.conf"))
	if !strings.Contains(string(conf), "home.example.com") {
		t.Errorf("dnsmasq was not told:\n%s", conf)
	}
	ctl.SetLocalName("Home.Example.com", "192.168.50.1")
	ctl.SetLocalName("home.example.com", "192.168.60.1")
	if m := stored(); len(m.LocalNames) != 1 || m.LocalNames[0].Address != "192.168.60.1" {
		t.Errorf("again, then moved: %+v", m.LocalNames)
	}
}
