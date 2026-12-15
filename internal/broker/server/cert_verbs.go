package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"panel/internal/acme"
	"panel/internal/broker/proto"
)

/* The panel's own name, with a certificate from Let's Encrypt (1.150.0;
 * design/appliances.md, decisions 232 and 236): the first step of fleets
 * across sites, because passkeys need a name and a certificate a browser
 * trusts.
 *
 * The broker does the work -- the Cloudflare token and the account's key
 * are root's alone (StateDir, 0600) -- and writes the certificate and its
 * key into CertDir, which the master makes panel_group's and setgid, so
 * what is written there is panel-api's to read and nobody else's.
 * panel-api serves it to a browser that asks for the name, and the panel's
 * own certificate to one that asks by address, as before.
 *
 * Renewed when it has less than thirty days left, looked at twice a day.
 * On a router, its name is answered by its own DNS with its LAN address,
 * so the browsers at home reach it by name without anything public. */

// CertConfig is what it needs.
type CertConfig struct {
	StateDir string // the account key, the token, the state: root's
	CertDir  string // cert.pem, key.pem, name: panel-api's to read
	// Directory is the ACME server's (Let's Encrypt's); CloudflareAPI a test's.
	Directory     string
	CloudflareAPI string
	// Visible replaces waiting for public resolvers (a test's).
	Visible func(ctx context.Context, fqdn, value string) error
	// LocalName has the router's DNS answer the name with its LAN address; nil off a router.
	LocalName func(name string) error
	Now       func() time.Time
	Every     time.Duration
	Poll      time.Duration
	Logger    *log.Logger
}

// Certs is the subject.
type Certs struct {
	cfg     CertConfig
	mu      sync.Mutex
	working atomic.Bool
}

// certState is what is kept of it.
type certState struct {
	Name     string    `json:"name"`
	Email    string    `json:"email,omitempty"`
	IssuedAt time.Time `json:"issued_at,omitzero"`
	NotAfter time.Time `json:"not_after,omitzero"`
	Problem  string    `json:"problem,omitempty"`
	Tried    time.Time `json:"tried,omitzero"`
}

// RenewWithin is how long before it ends a certificate is renewed.
const RenewWithin = 30 * 24 * time.Hour

var certNameRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// NewCerts makes it.
func NewCerts(cfg CertConfig) *Certs {
	if cfg.Directory == "" {
		cfg.Directory = acme.LetsEncrypt
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Every == 0 {
		cfg.Every = 12 * time.Hour
	}
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	return &Certs{cfg: cfg}
}

func (c *Certs) statePath() string { return filepath.Join(c.cfg.StateDir, "state.json") }
func (c *Certs) tokenPath() string { return filepath.Join(c.cfg.StateDir, "cloudflare.token") }
func (c *Certs) keyPath() string   { return filepath.Join(c.cfg.StateDir, "account.key") }

func (c *Certs) load() certState {
	var st certState
	if b, err := os.ReadFile(c.statePath()); err == nil {
		json.Unmarshal(b, &st)
	}
	return st
}

func (c *Certs) save(st certState) error {
	b, _ := json.MarshalIndent(st, "", "  ")
	return installFile(c.statePath(), b, 0o600)
}

// State is what the Maintenance page shows; never the token.
func (c *Certs) State() map[string]any {
	c.mu.Lock()
	st := c.load()
	c.mu.Unlock()
	_, tokErr := os.Stat(c.tokenPath())
	out := map[string]any{"name": st.Name, "email": st.Email, "has_token": tokErr == nil, "working": c.working.Load()}
	if !st.NotAfter.IsZero() {
		out["not_after"], out["issued_at"] = st.NotAfter, st.IssuedAt
	}
	if st.Problem != "" {
		out["problem"] = st.Problem
	}
	return out
}

func (c *Certs) cloudflare(token string) *acme.Cloudflare {
	return &acme.Cloudflare{Token: token, API: c.cfg.CloudflareAPI, Visible: c.cfg.Visible}
}

/* Set takes a name, an address for Let's Encrypt to write to, and the
 * token (empty: the one kept); the token is tried on the name's zone
 * before anything is kept. Then a certificate is asked for, in the
 * background. */
func (c *Certs) Set(ctx context.Context, name, email, token string) string {
	name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	if !certNameRE.MatchString(name) || len(name) > 253 {
		return "that is not a name a certificate can be for, like home.example.com"
	}
	if c.working.Load() {
		return "a certificate is being asked for already"
	}
	if token == "" {
		b, err := os.ReadFile(c.tokenPath())
		if err != nil {
			return "Cloudflare's API token is needed"
		}
		token = strings.TrimSpace(string(b))
	}
	if _, zone, err := c.cloudflare(token).Zone(ctx, name); err != nil {
		return "the token was tried on " + name + " and did not work: " + err.Error()
	} else {
		c.cfg.Logger.Printf("certificate: %s is in Cloudflare's zone %s", name, zone)
	}
	c.mu.Lock()
	if err := installFile(c.tokenPath(), []byte(token+"\n"), 0o600); err != nil {
		c.mu.Unlock()
		return "the token could not be kept: " + err.Error()
	}
	st := c.load()
	if st.Name != name {
		st = certState{Name: name}
	}
	st.Email = email
	err := c.save(st)
	c.mu.Unlock()
	if err != nil {
		return "it could not be kept: " + err.Error()
	}
	c.Renew("asked for")
	return ""
}

// Renew asks for a certificate now, in the background; why is for the log.
func (c *Certs) Renew(why string) string {
	if !c.working.CompareAndSwap(false, true) {
		return "a certificate is being asked for already"
	}
	go func() {
		defer c.working.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if err := c.issue(ctx); err != nil {
			c.cfg.Logger.Printf("WARNING: certificate (%s): %v", why, err)
		}
	}()
	return ""
}

/* issue does it: the account (its key made the first time), the order,
 * the DNS challenge through Cloudflare, and the certificate and its new
 * key written key first. */
func (c *Certs) issue(ctx context.Context) error {
	c.mu.Lock()
	st := c.load()
	c.mu.Unlock()
	if st.Name == "" {
		return errors.New("no name is set")
	}
	fail := func(err error) error {
		c.mu.Lock()
		s := c.load()
		s.Problem, s.Tried = err.Error(), c.cfg.Now().UTC()
		c.save(s)
		c.mu.Unlock()
		return err
	}
	tok, err := os.ReadFile(c.tokenPath())
	if err != nil {
		return fail(errors.New("Cloudflare's API token is not kept"))
	}
	key, err := c.accountKey()
	if err != nil {
		return fail(err)
	}
	cl := &acme.Client{Directory: c.cfg.Directory, Key: key, Poll: c.cfg.Poll}
	if err := cl.Register(ctx, st.Email); err != nil {
		return fail(err)
	}
	certKey, err := acme.NewKey()
	if err != nil {
		return fail(err)
	}
	chain, err := cl.Obtain(ctx, st.Name, certKey, c.cloudflare(strings.TrimSpace(string(tok))))
	if err != nil {
		return fail(err)
	}
	keyPEM, _ := acme.KeyPEM(certKey)
	notAfter, err := certNotAfter(chain)
	if err != nil {
		return fail(err)
	}
	/* The key before the certificate, both 0640 in a directory whose
	 * group is panel_group (setgid): panel-api reads them, nobody else. */
	if err := installFile(filepath.Join(c.cfg.CertDir, "key.pem"), keyPEM, 0o640); err != nil {
		return fail(err)
	}
	if err := installFile(filepath.Join(c.cfg.CertDir, "cert.pem"), chain, 0o640); err != nil {
		return fail(err)
	}
	if err := installFile(filepath.Join(c.cfg.CertDir, "name"), []byte(st.Name+"\n"), 0o640); err != nil {
		return fail(err)
	}
	c.mu.Lock()
	s := c.load()
	s.IssuedAt, s.NotAfter, s.Problem, s.Tried = c.cfg.Now().UTC(), notAfter, "", c.cfg.Now().UTC()
	c.save(s)
	c.mu.Unlock()
	c.cfg.Logger.Printf("certificate: %s, until %s", st.Name, notAfter.Format("2006-01-02"))
	if c.cfg.LocalName != nil {
		if err := c.cfg.LocalName(st.Name); err != nil {
			c.cfg.Logger.Printf("WARNING: certificate: the router's DNS could not be given %s: %v", st.Name, err)
		}
	}
	return nil
}

func (c *Certs) accountKey() (*ecdsa.PrivateKey, error) {
	if b, err := os.ReadFile(c.keyPath()); err == nil {
		return acme.ParseKey(b)
	}
	k, err := acme.NewKey()
	if err != nil {
		return nil, err
	}
	p, err := acme.KeyPEM(k)
	if err != nil {
		return nil, err
	}
	if err := installFile(c.keyPath(), p, 0o600); err != nil {
		return nil, err
	}
	return k, nil
}

func certNotAfter(chain []byte) (time.Time, error) {
	blk, _ := pem.Decode(chain)
	if blk == nil {
		return time.Time{}, errors.New("no certificate came back")
	}
	cert, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return time.Time{}, err
	}
	return cert.NotAfter.UTC(), nil
}

// Remove takes the name and its certificate away; the account stays.
func (c *Certs) Remove() string {
	if c.working.Load() {
		return "a certificate is being asked for; try again when it is done"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, f := range []string{"cert.pem", "key.pem", "name"} {
		if err := os.Remove(filepath.Join(c.cfg.CertDir, f)); err != nil && !os.IsNotExist(err) {
			return "it could not be taken away: " + err.Error()
		}
	}
	os.Remove(c.tokenPath())
	if err := os.Remove(c.statePath()); err != nil && !os.IsNotExist(err) {
		return "it could not be taken away: " + err.Error()
	}
	return ""
}

/* Due says a certificate should be asked for: a name with none, or one
 * ending within RenewWithin; one that failed is tried again after a
 * day, not every look. */
func (c *Certs) Due() bool {
	c.mu.Lock()
	st := c.load()
	c.mu.Unlock()
	now := c.cfg.Now()
	if st.Name == "" {
		return false
	}
	if st.Problem != "" && now.Sub(st.Tried) < 24*time.Hour {
		return false
	}
	return st.NotAfter.IsZero() || st.NotAfter.Sub(now) < RenewWithin
}

// Run renews what is due every Every until ctx ends.
func (c *Certs) Run(ctx context.Context) {
	t := time.NewTicker(c.cfg.Every)
	defer t.Stop()
	for {
		if c.Due() {
			c.Renew("renewing")
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// RegisterCertVerbs adds core.cert.*: the web tier's alone, for administrators.
func RegisterCertVerbs(reg *Registry, c *Certs) {
	needs := []UnveilPath{{Path: c.cfg.StateDir, Perms: "rwc"}, {Path: c.cfg.CertDir, Perms: "rwc"}}
	reg.Add(&Verb{
		Name: "core.cert.state", Module: "core", CoreOnly: true, Needs: needs,
		Summary: "The panel's own name, and its certificate from Let's Encrypt.",
		Run:     func(ctx context.Context, req proto.Request) (any, error) { return c.State(), nil },
	})
	reg.Add(&Verb{
		Name: "core.cert.set", Module: "core", CoreOnly: true, Mutates: true, Sensitive: true, Needs: needs,
		Summary: "Give the panel a name, and ask Let's Encrypt for its certificate.",
		Validate: func(args json.RawMessage) error {
			_, err := certSetArgs(args)
			return err
		},
		/* Not the token: the trail says whose name, never the secret. */
		Detail: func(args json.RawMessage) string {
			a, _ := certSetArgs(args)
			return "named the panel " + a.Name + " and asked for its certificate"
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := certSetArgs(req.Args)
			if err != nil {
				return nil, err
			}
			if p := c.Set(ctx, a.Name, a.Email, a.Token); p != "" {
				return map[string]any{"ok": false, "problem": p}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	})
	reg.Add(&Verb{
		Name: "core.cert.renew", Module: "core", CoreOnly: true, Mutates: true, Needs: needs,
		Summary: "Ask Let's Encrypt for the panel's certificate again now.", Validate: osNoArgs,
		Detail: func(json.RawMessage) string { return "asked for the panel's certificate again" },
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			if c.load().Name == "" {
				return map[string]any{"ok": false, "problem": "the panel has no name to renew"}, nil
			}
			if p := c.Renew("asked for again"); p != "" {
				return map[string]any{"ok": false, "problem": p}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	})
	reg.Add(&Verb{
		Name: "core.cert.remove", Module: "core", CoreOnly: true, Mutates: true, Needs: needs,
		Summary: "Take the panel's name and its certificate away.", Validate: osNoArgs,
		Detail: func(json.RawMessage) string { return "took the panel's name and certificate away" },
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			if p := c.Remove(); p != "" {
				return map[string]any{"ok": false, "problem": p}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	})
}

type certSet struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	Token string `json:"token"`
}

var certEmailRE = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)

func certSetArgs(args json.RawMessage) (certSet, error) {
	var a certSet
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(&a); err != nil {
		return a, proto.Errorf(proto.CodeBadArgs, "%v", err)
	}
	if a.Email != "" && !certEmailRE.MatchString(a.Email) {
		return a, proto.Errorf(proto.CodeBadArgs, "email: not an address")
	}
	if strings.ContainsAny(a.Token, " \t\r\n") || len(a.Token) > 200 {
		return a, proto.Errorf(proto.CodeBadArgs, "token: not a Cloudflare API token")
	}
	return a, nil
}
