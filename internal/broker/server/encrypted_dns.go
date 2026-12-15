package server

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/dohproxy"
	"panel/internal/installer"
)

/* Encrypted DNS (1.127.0; decisions 156-158, the operator's answers: DNS
 * over HTTPS with dnscrypt-proxy, falling back to plain DNS, Cloudflare
 * and Quad9).
 *
 * dnsmasq asks dnscrypt-proxy (on 127.0.2.1) for everything when the DNS
 * settings say Encrypted. This watches it: asked directly every quarter
 * minute; two failures in a row and the plain servers are put beside it in
 * the blocked names' file, which dnsmasq re-reads on a signal -- dnsmasq
 * then asks whichever answers; two answers in a row and they are taken
 * away again. The DNS page says which is in use, and since when. */

// EncryptedDNSConfig is what encrypted DNS works with. Tests replace all of it.
type EncryptedDNSConfig struct {
	// Model is the stored settings' Encrypted and fallback servers.
	Model func() (encrypted bool, fallback []string)
	// Probe asks dnscrypt-proxy one question; nil error is an answer.
	Probe func(ctx context.Context) error
	// Reload puts the blocked names' file together again and signals dnsmasq.
	Reload func(ctx context.Context) error
	// Installed says whether the package is installed.
	Installed func() bool
	Installer *Installer
	Every     time.Duration // 15 s
	Logger    *log.Logger
	Now       func() time.Time
}

// EncryptedDNS is the watch, and what it found.
type EncryptedDNS struct {
	cfg        EncryptedDNSConfig
	mu         sync.Mutex
	plain      bool // the fallback is in use
	since      time.Time
	problem    string
	fails, oks int
	last       time.Time // the last look
}

// SetInstaller gives the watch the installer, made after it.
func (e *EncryptedDNS) SetInstaller(in *Installer) { e.cfg.Installer = in }

// PackageInstalled says whether dpkg's status (at path) has the package installed.
func PackageInstalled(path, name string) bool {
	got, err := dpkgInstalled(path)
	return err == nil && got[name]
}

/* encryptedAction is the install job's action (1.127.1): its own, so the
 * Modules page does not take it for DNS being installed. */
const encryptedAction = "encrypted"

// switchAfter is how many looks in a row change it over, either way.
const switchAfter = 2

// NewEncryptedDNS makes the watch; Run starts it.
func NewEncryptedDNS(cfg EncryptedDNSConfig) *EncryptedDNS {
	if cfg.Every == 0 {
		cfg.Every = 15 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Probe == nil {
		cfg.Probe = func(ctx context.Context) error { return probeDNS(ctx, dohproxy.Listen+":53") }
	}
	if cfg.Model == nil {
		cfg.Model = func() (bool, []string) { return false, nil }
	}
	return &EncryptedDNS{cfg: cfg, since: cfg.Now()}
}

/* Upstream is the plain servers to put beside the blocked names: the
 * fallback while encrypted DNS is on and not answering; none otherwise. */
func (e *EncryptedDNS) Upstream() []string {
	if e == nil {
		return nil
	}
	on, fallback := e.cfg.Model()
	e.mu.Lock()
	defer e.mu.Unlock()
	if !on || !e.plain {
		return nil
	}
	return fallback
}

// Run looks every Every until ctx ends.
func (e *EncryptedDNS) Run(ctx context.Context) {
	t := time.NewTicker(e.cfg.Every)
	defer t.Stop()
	for {
		e.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick is one look: asked, counted, and changed over when it is time.
func (e *EncryptedDNS) Tick(ctx context.Context) {
	on, _ := e.cfg.Model()
	if !on {
		e.mu.Lock()
		wasPlain := e.plain
		e.plain, e.fails, e.oks, e.problem = false, 0, 0, ""
		e.mu.Unlock()
		if wasPlain {
			// Switched off while falling back: the plain lines go.
			e.reload(ctx)
		}
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	probe := e.cfg.Probe
	if BehindUnbound() {
		/* Unbound asks Cloudflare and Quad9 over TLS itself, and asks the
		 * internet's own servers when they do not answer (1.201.0): this
		 * only looks whether they can be reached, for the DNS page. */
		probe = probeTLS
	}
	err := probe(cctx)
	cancel()
	e.mu.Lock()
	e.last = e.cfg.Now()
	change := false
	if err != nil {
		e.fails, e.oks = e.fails+1, 0
		e.problem = err.Error()
		if !e.plain && e.fails >= switchAfter {
			e.plain, e.since, change = true, e.cfg.Now(), true
		}
	} else {
		e.oks, e.fails = e.oks+1, 0
		e.problem = ""
		if e.plain && e.oks >= switchAfter {
			e.plain, e.since, change = false, e.cfg.Now(), true
		}
	}
	plain, problem := e.plain, e.problem
	e.mu.Unlock()
	if !change {
		return
	}
	if plain {
		e.cfg.Logger.Printf("encrypted DNS is not answering (%s): the plain servers are asked meanwhile", problem)
	} else {
		e.cfg.Logger.Printf("encrypted DNS answers again: only it is asked")
	}
	e.reload(ctx)
}

func (e *EncryptedDNS) reload(ctx context.Context) {
	if e.cfg.Reload == nil || BehindUnbound() {
		return
	}
	if err := e.cfg.Reload(ctx); err != nil {
		e.cfg.Logger.Printf("WARNING: encrypted DNS: dnsmasq could not be told: %v", err)
	}
}

// Status is what the DNS page shows.
func (e *EncryptedDNS) Status() map[string]any {
	on, fallback := e.cfg.Model()
	e.mu.Lock()
	defer e.mu.Unlock()
	using := ""
	switch {
	case on && e.plain:
		using = "plain"
	case on:
		using = "encrypted"
	}
	out := map[string]any{"on": on, "using": using, "since": e.since.UTC(), "fallback": fallback,
		"servers": []string{"Cloudflare", "Quad9"}}
	if e.cfg.Installed != nil {
		out["installed"] = e.cfg.Installed()
	}
	if BehindUnbound() {
		out["installed"], out["by"] = true, "unbound"
	}
	if e.problem != "" {
		out["problem"] = e.problem
	}
	if !e.last.IsZero() {
		out["checked"] = e.last.UTC()
	}
	/* The install job, running or as it ended (1.127.1): the settings
	 * show its steps, and why it failed. */
	if in := e.cfg.Installer; in != nil {
		if j := in.Current(); j != nil && j.Module == "dns" && j.Action == encryptedAction {
			out["job"] = j
		}
	}
	return out
}

/* RegisterEncryptedDNSVerbs adds dns.encrypted.status, and
 * dns.encrypted.install: a job that installs dnscrypt-proxy and sets it up
 * (the installer's DoH). Switching it on is the DNS settings' Encrypted. */
func RegisterEncryptedDNSVerbs(reg *Registry, e *EncryptedDNS) {
	reg.Add(&Verb{
		Name: "dns.encrypted.status", Module: "dns", HighVolume: true,
		Summary: "Encrypted DNS: installed, switched on, and whether it is answering or the plain servers are in use.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return e.Status(), nil
		},
	})
	reg.Add(&Verb{
		Name: "dns.encrypted.install", Module: "dns", Mutates: true,
		Summary: "Install encrypted DNS (dnscrypt-proxy, DNS over HTTPS to Cloudflare and Quad9) and set it up; the DNS settings switch it on.",
		Detail:  func(json.RawMessage) string { return "installing encrypted DNS" },
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			job, problem := e.install(req.Actor.User)
			if problem != "" {
				return map[string]any{"ok": false, "problem": problem}, nil
			}
			return map[string]any{"ok": true, "job": job}, nil
		},
	})
}

func (e *EncryptedDNS) install(by string) (*Job, string) {
	in := e.cfg.Installer
	if in == nil {
		return nil, "the installer is not available"
	}
	steps := []string{"Updating the package lists", "Installing dnscrypt-proxy", "Setting it up for DNS over HTTPS"}
	return in.startJob("dns", "", "Encrypted DNS", encryptedAction, "", by, steps, func(r runner) string {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		if e.cfg.Installed != nil && e.cfg.Installed() {
			r.step(0, "skipped", "")
			r.step(1, "done", "dnscrypt-proxy is already installed")
		} else {
			r.step(0, "running", "")
			out, err := in.ops.Apt(ctx, installer.AptRequest{Kind: "update"}, nil)
			if problem := aptErrors(out); err != nil || problem != "" {
				if problem == "" {
					problem = lastLine(out)
				}
				r.step(0, "failed", problem)
				return "the package lists could not be updated: " + problem
			}
			r.step(0, "done", "")
			r.step(1, "running", "")
			out, err = in.ops.Apt(ctx, installer.AptRequest{Kind: "install", Packages: []string{"dnscrypt-proxy"}},
				func(line string) { r.detail(1, line) })
			if problem := aptErrors(out); err != nil || problem != "" {
				if problem == "" {
					problem = lastLine(out)
				}
				r.step(1, "failed", problem)
				return "dnscrypt-proxy could not be installed: " + problem
			}
			r.step(1, "done", "")
		}
		r.step(2, "running", "")
		out, err := in.ops.DoH(ctx)
		if err != nil {
			r.step(2, "failed", err.Error())
			return "encrypted DNS could not be set up: " + err.Error()
		}
		r.step(2, "done", out)
		return ""
	})
}

/* probeDNS asks addr for example.com's address over UDP and says whether
 * an answer came: any answer that is not a server failure. */
func probeDNS(ctx context.Context, addr string) error {
	var d net.Dialer
	c, err := d.DialContext(ctx, "udp", addr)
	if err != nil {
		return err
	}
	defer c.Close()
	if dl, ok := ctx.Deadline(); ok {
		c.SetDeadline(dl)
	}
	id := uint16(time.Now().UnixNano())
	q := binary.BigEndian.AppendUint16(nil, id)
	q = append(q, 0x01, 0x00, 0, 1, 0, 0, 0, 0, 0, 0)
	for _, l := range strings.Split("example.com", ".") {
		q = append(q, byte(len(l)))
		q = append(q, l...)
	}
	q = append(q, 0, 0, 1, 0, 1)
	if _, err := c.Write(q); err != nil {
		return err
	}
	r := make([]byte, 1500)
	n, err := c.Read(r)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return errors.New("no answer in 3 seconds")
		}
		return err
	}
	if n < 4 || binary.BigEndian.Uint16(r) != id {
		return errors.New("an answer to something else")
	}
	if rc := r[3] & 0x0f; rc == 2 || rc == 5 {
		return fmt.Errorf("it could not reach Cloudflare or Quad9 (%s)", map[byte]string{2: "server failure", 5: "refused"}[rc])
	}
	return nil
}

// tlsServers are Cloudflare's and Quad9's DNS over TLS.
var tlsServers = []string{"1.1.1.1:853", "9.9.9.9:853"}

/* probeTLS says whether Cloudflare or Quad9 answers on DNS over TLS's
 * port: a connection either one takes. */
func probeTLS(ctx context.Context) error {
	var d net.Dialer
	var last error
	for _, a := range tlsServers {
		c, err := d.DialContext(ctx, "tcp", a)
		if err == nil {
			c.Close()
			return nil
		}
		last = err
	}
	return fmt.Errorf("neither Cloudflare nor Quad9 can be reached over TLS: %v", last)
}
