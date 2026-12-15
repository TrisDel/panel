/* panel-relay: the relay panels connect out to, on a VPS (1.151.0;
 * design/appliances.md, decisions 234-243; package relay says how).
 *
 *	panel-relay [-f relay.conf] serve      the relay itself, as systemd runs it
 *	panel-relay [-f relay.conf] code [G]          a join code, for one panel of group G, for a day
 *	panel-relay [-f relay.conf] list [G]          the panels that joined, and who is here now
 *	panel-relay [-f relay.conf] remove N          a panel taken away, by name
 *	panel-relay [-f relay.conf] outside off|on N  From outside held off for a panel, or let be
 *	panel-relay [-f relay.conf] group add|list|remove     the groups (1.166.0, decision 282)
 *	panel-relay [-f relay.conf] domain add|list|remove    a Cloudflare token per domain (283)
 *	panel-relay version
 *
 * It has its own certificate from Let's Encrypt, by the DNS challenge
 * through Cloudflare, and points its own name and each panel's that is
 * reached from outside at this machine (decision 242). See panel-relay(8). */
package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"panel/internal/acme"
	"panel/internal/conf"
	"panel/internal/relay"
	"panel/internal/sandbox"
)

var version = "dev"

type config struct {
	Name, Address, Address6, Email string
	TokenFile, StateDir, Listen    string
	Directory, CloudflareAPI       string
}

func readConfig(path string) (config, error) {
	c, err := conf.Load(path)
	if err != nil {
		return config{}, err
	}
	cfg := config{
		Name:          relay.CleanName(c.Str("name", "")),
		Address:       c.Str("address", ""),
		Address6:      c.Str("address6", ""),
		Email:         c.Str("email", ""),
		TokenFile:     c.Str("cloudflare_token_file", "/etc/panel-relay/cloudflare.token"),
		StateDir:      c.Str("state_dir", "/var/lib/panel-relay"),
		Listen:        c.Str("listen", ":443"),
		Directory:     c.Str("acme_directory", acme.LetsEncrypt),
		CloudflareAPI: c.Str("cloudflare_api", ""),
	}
	if !relay.ValidName(cfg.Name) {
		return cfg, fmt.Errorf("%s: name is the relay's own name, like relay.example.com", path)
	}
	if ip := net.ParseIP(cfg.Address); ip == nil || ip.To4() == nil {
		return cfg, fmt.Errorf("%s: address is this machine's public IPv4 address", path)
	}
	if cfg.Address6 != "" {
		if ip := net.ParseIP(cfg.Address6); ip == nil || ip.To4() != nil {
			return cfg, fmt.Errorf("%s: address6 is not an IPv6 address", path)
		}
	}
	return cfg, nil
}

// relayd is the relay's own: its certificate and its records.
type relayd struct {
	cfg     config
	cf      *acme.Cloudflare
	store   *relay.Store
	logger  *log.Logger
	poll    time.Duration
	now     func() time.Time
	mu      sync.Mutex
	cert    *tls.Certificate
	expires time.Time
}

func newRelayd(cfg config, logger *log.Logger) (*relayd, error) {
	b, err := os.ReadFile(cfg.TokenFile)
	if err != nil {
		return nil, fmt.Errorf("the Cloudflare token: %w", err)
	}
	return &relayd{cfg: cfg, logger: logger, now: time.Now,
		cf:    &acme.Cloudflare{Token: strings.TrimSpace(string(b)), API: cfg.CloudflareAPI},
		store: &relay.Store{Dir: cfg.StateDir}}, nil
}

/* cfFor is the Cloudflare a name's records are made with (1.166.0,
 * decision 283): the token kept for the domain it is in, or the one in
 * relay.conf. */
func (d *relayd) cfFor(name string) *acme.Cloudflare {
	if token, _ := d.store.TokenFor(name); token != "" {
		return &acme.Cloudflare{Token: token, API: d.cfg.CloudflareAPI, Visible: d.cf.Visible}
	}
	return d.cf
}

// noZone says what to do about a name no token on the relay can make a record for.
func noZone(name string, err error) error {
	if err == nil || !strings.Contains(err.Error(), "sees no zone") {
		return err
	}
	labels := strings.Split(relay.CleanName(name), ".")
	domain := name
	if len(labels) >= 2 {
		domain = strings.Join(labels[len(labels)-2:], ".")
	}
	return fmt.Errorf("the relay has no Cloudflare token for %s's domain; on the relay: panel-relay domain add %s", name, domain)
}

// Point makes name's records say this machine (relay.Records).
func (d *relayd) Point(ctx context.Context, name string) error {
	cf := d.cfFor(name)
	if err := cf.SetAddress(ctx, name, "A", d.cfg.Address); err != nil {
		return noZone(name, err)
	}
	if d.cfg.Address6 != "" {
		if err := cf.SetAddress(ctx, name, "AAAA", d.cfg.Address6); err != nil {
			cf.RemoveAddress(ctx, name, "A", d.cfg.Address)
			return noZone(name, err)
		}
	}
	d.logger.Printf("%s points at this relay", name)
	return nil
}

// Unpoint takes them away; records saying anything else are left.
func (d *relayd) Unpoint(ctx context.Context, name string) error {
	cf := d.cfFor(name)
	err := cf.RemoveAddress(ctx, name, "A", d.cfg.Address)
	if d.cfg.Address6 != "" {
		if e := cf.RemoveAddress(ctx, name, "AAAA", d.cfg.Address6); err == nil {
			err = e
		}
	}
	if err == nil {
		d.logger.Printf("%s no longer points at this relay", name)
	}
	return err
}

func (d *relayd) path(f string) string { return filepath.Join(d.cfg.StateDir, f) }

// load reads the certificate kept, if there is one.
func (d *relayd) load() {
	c, err := tls.LoadX509KeyPair(d.path("cert.pem"), d.path("key.pem"))
	if err != nil {
		return
	}
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		return
	}
	d.mu.Lock()
	d.cert, d.expires = &c, leaf.NotAfter
	d.mu.Unlock()
}

// due says the certificate should be asked for: none, or ending within 30 days.
func (d *relayd) due() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cert == nil || d.expires.Sub(d.now()) < 30*24*time.Hour
}

func (d *relayd) certificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cert == nil {
		return nil, errors.New("no certificate yet")
	}
	return d.cert, nil
}

/* obtain asks Let's Encrypt for the relay's certificate: the account made
 * the first time and kept, a new key each time, written key first. */
func (d *relayd) obtain(ctx context.Context) error {
	var key *ecdsa.PrivateKey
	if b, err := os.ReadFile(d.path("account.key")); err == nil {
		if key, err = acme.ParseKey(b); err != nil {
			return err
		}
	} else {
		if key, err = acme.NewKey(); err != nil {
			return err
		}
		p, _ := acme.KeyPEM(key)
		if err := writeFile(d.path("account.key"), p); err != nil {
			return err
		}
	}
	cl := &acme.Client{Directory: d.cfg.Directory, Key: key, Poll: d.poll}
	if err := cl.Register(ctx, d.cfg.Email); err != nil {
		return err
	}
	certKey, err := acme.NewKey()
	if err != nil {
		return err
	}
	chain, err := cl.Obtain(ctx, d.cfg.Name, certKey, d.cf)
	if err != nil {
		return err
	}
	kp, _ := acme.KeyPEM(certKey)
	if err := writeFile(d.path("key.pem"), kp); err != nil {
		return err
	}
	if err := writeFile(d.path("cert.pem"), chain); err != nil {
		return err
	}
	d.load()
	if blk, _ := pem.Decode(chain); blk != nil {
		if c, err := x509.ParseCertificate(blk.Bytes); err == nil {
			d.logger.Printf("certificate for %s, until %s", d.cfg.Name, c.NotAfter.Format("2006-01-02"))
		}
	}
	return nil
}

func writeFile(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

/* renew asks again when due, looking twice a day; a failure is logged
 * and tried at the next look, while the certificate it has still serves. */
func (d *relayd) renew(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if d.due() {
				if err := d.obtain(ctx); err != nil {
					d.logger.Printf("WARNING: the certificate could not be renewed: %v", err)
				}
			}
		}
	}
}

/* start is serve up to listening: the relay's own name pointed here, and
 * its certificate, asked for if there is none or it is due. With none at
 * all it cannot answer a panel, and says so. */
func (d *relayd) start(ctx context.Context) error {
	if err := os.MkdirAll(d.cfg.StateDir, 0o700); err != nil {
		return err
	}
	if err := d.Point(ctx, d.cfg.Name); err != nil {
		d.logger.Printf("WARNING: %s could not be pointed at this machine: %v", d.cfg.Name, err)
	}
	d.load()
	if d.due() {
		if err := d.obtain(ctx); err != nil {
			if d.cert == nil {
				return fmt.Errorf("no certificate for %s: %w", d.cfg.Name, err)
			}
			d.logger.Printf("WARNING: the certificate could not be renewed: %v", err)
		}
	}
	return nil
}

/* applySandbox confines the relay once its port is bound: it reads its
 * the system's certificates and the resolver's files, and writes only its
 * state; it keeps no capability -- port 443 is bound
 * already. Not fatal, as for every daemon here: loud, and it carries on. */
func applySandbox(cfg config, logger *log.Logger) {
	sandbox.PreloadTimezone()
	// Read now: after the sandbox, the certificates' files would be too late to find.
	if _, err := x509.SystemCertPool(); err != nil {
		logger.Printf("WARNING: the system's certificates: %v", err)
	}
	for _, p := range []struct{ path, perms string }{
		// Its configuration and token were read before this, and are not again.
		{cfg.StateDir, "rwc"},
		{"/etc/ssl", "r"},
		{"/usr/share/ca-certificates", "r"},
		{"/etc/resolv.conf", "r"},
		{"/etc/hosts", "r"},
		{"/etc/nsswitch.conf", "r"},
		// Its own threads' status, for the log line saying the sandbox took.
		{"/proc/self", "r"},
	} {
		if _, err := os.Stat(p.path); err != nil {
			continue
		}
		if err := sandbox.Unveil(p.path, p.perms); err != nil {
			logger.Printf("WARNING: sandbox %s: %v", p.path, err)
		}
	}
	if err := sandbox.UnveilBlock(); err != nil {
		logger.Printf("WARNING: could not apply the sandbox: %v", err)
		return
	}
	if err := sandbox.DropTo(); err != nil {
		logger.Printf("WARNING: could not drop capabilities: %v", err)
	}
	logger.Printf("sandbox: %s", sandbox.Applied())
}

/* startUntil starts, trying again after first, then twice as long each
 * time up to half an hour, until it has a certificate (true) or ctx ends
 * (false). */
func (d *relayd) startUntil(ctx context.Context, first time.Duration) bool {
	for wait := first; ; {
		sctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		err := d.start(sctx)
		cancel()
		if err == nil {
			return true
		}
		d.logger.Printf("WARNING: %v; trying again in %s", err, wait)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(wait):
		}
		if wait *= 2; wait > 30*time.Minute {
			wait = 30 * time.Minute
		}
	}
}

func serve(cfg config, logger *log.Logger) error {
	d, err := newRelayd(cfg, logger)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	/* No certificate yet: said, and tried again after a while, rather
	 * than exiting (1.151.2). Exiting, systemd started it again five
	 * seconds later, and each start asked Let's Encrypt again -- which
	 * allows only a few failures an hour before it refuses for an hour. */
	if !d.startUntil(ctx, time.Minute) {
		return nil
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	applySandbox(cfg, logger)
	srv := &relay.Server{Name: cfg.Name, Certificate: d.certificate, Store: d.store, Records: d, Logger: logger}
	go d.renew(ctx, 12*time.Hour)
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	logger.Printf("panel-relay %s: %s, on %s", version, cfg.Name, cfg.Listen)
	if err := srv.Serve(ln); err != nil && !errors.Is(err, net.ErrClosed) {
		return err
	}
	return nil
}

/* stdin is where a command reads what it asks for: a domain's token, a
 * yes. The tests put their answers there. */
var stdin io.Reader = os.Stdin

// line reads one line from stdin, after saying what is asked.
func line(out io.Writer, r *bufio.Reader, ask string) string {
	fmt.Fprint(out, ask)
	s, _ := r.ReadString('\n')
	return strings.TrimSpace(s)
}

const commands = "serve, code, list, remove, outside, group, domain, version"

func run(args []string, out io.Writer, logger *log.Logger) error {
	fs := flag.NewFlagSet("panel-relay", flag.ContinueOnError)
	path := fs.String("f", "/etc/panel-relay/relay.conf", "the configuration")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cmd := fs.Arg(0)
	if cmd == "version" {
		fmt.Fprintln(out, "panel-relay", version)
		return nil
	}
	cfg, err := readConfig(*path)
	if err != nil {
		return err
	}
	store := &relay.Store{Dir: cfg.StateDir}
	in := bufio.NewReader(stdin)
	switch cmd {
	case "", "serve":
		return serve(cfg, logger)
	case "code":
		return codeCmd(cfg, store, fs.Arg(1), out)
	case "list":
		return listCmd(store, fs.Arg(1), out, time.Now())
	case "remove":
		name := fs.Arg(1)
		if name == "" {
			return errors.New("which panel? panel-relay remove home.example.com")
		}
		p, ok, err := store.Remove(name)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("no panel has joined as %s", relay.CleanName(name))
		}
		unpointAll(cfg, logger, out, []relay.Panel{p})
		fmt.Fprintf(out, "%s was taken away; the relay drops it within half a minute.\n", p.Name)
		return nil
	case "outside":
		return outsideCmd(cfg, store, logger, fs.Arg(1), fs.Arg(2), out)
	case "group":
		return groupCmd(cfg, store, logger, fs.Args()[1:], in, out)
	case "domain":
		return domainCmd(cfg, store, fs.Arg(1), fs.Arg(2), in, out)
	}
	return fmt.Errorf("%s: not a thing panel-relay does (%s)", cmd, commands)
}

// unpointAll takes away the records of those panels that were reached from outside.
func unpointAll(cfg config, logger *log.Logger, out io.Writer, ps []relay.Panel) {
	var d *relayd
	for _, p := range ps {
		if !p.Outside {
			continue
		}
		var err error
		if d == nil {
			d, err = newRelayd(cfg, logger)
		}
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			err = d.Unpoint(ctx, p.Name)
			cancel()
		}
		if err != nil {
			fmt.Fprintf(out, "The record of %s could not be taken away: %v\n", p.Name, err)
		}
	}
}

// codeCmd is `panel-relay code [GROUP]`: a join code for one panel of the group.
func codeCmd(cfg config, store *relay.Store, group string, out io.Writer) error {
	code, err := store.NewCode(group)
	if err != nil {
		return err
	}
	if group == "" {
		group = relay.DefaultGroup
	}
	of := "group " + group
	if gs, err := store.Groups(); err == nil {
		for _, g := range gs {
			if g.ID == group && g.Title != "" {
				of += " (" + g.Title + ")"
			}
		}
	}
	fmt.Fprintf(out, "A join code for one panel of %s, usable for a day. On the panel: Maintenance, Relay.\n\n    %s/%s\n\n", of, cfg.Name, code)
	return nil
}

// nowStale is how old now.json may be before list no longer believes it.
const nowStale = 2 * time.Minute

// listCmd is `panel-relay list [GROUP]`.
func listCmd(store *relay.Store, group string, out io.Writer, now time.Time) error {
	ps, err := store.List(group)
	if err != nil {
		return err
	}
	if len(ps) == 0 {
		if group == "" {
			fmt.Fprintln(out, "No panel has joined. Make a join code with: panel-relay code GROUP")
		} else {
			fmt.Fprintf(out, "No panel of group %s has joined. Make a join code with: panel-relay code %s\n", group, group)
		}
		return nil
	}
	// Not written, or not read: at is the zero time, long ago.
	here, at, _ := store.ReadNow()
	known := now.Sub(at) <= nowStale
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tGROUP\tJOINED\tNOW\tOUTSIDE")
	for _, p := range ps {
		state := "?"
		if known && here[p.Name] {
			state = "connected"
		} else if known {
			state = "away"
		}
		outside := "off"
		if p.Held {
			outside = "held"
		} else if p.Outside {
			outside = "on"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", p.Name, p.Group, p.Joined.Format("2 Jan 2006"), state, outside)
	}
	tw.Flush()
	if !known {
		fmt.Fprintln(out, "\n?: the relay has not said who is connected in the last two minutes. Is it running? systemctl status panel-relay")
	}
	return nil
}

// outsideCmd is `panel-relay outside off|on NAME` (decision 284).
func outsideCmd(cfg config, store *relay.Store, logger *log.Logger, how, name string, out io.Writer) error {
	if (how != "off" && how != "on") || name == "" {
		return errors.New("panel-relay outside off NAME, or panel-relay outside on NAME")
	}
	was, err := store.Hold(name, how == "off")
	if err != nil {
		return err
	}
	if how == "on" {
		fmt.Fprintf(out, "%s may switch From outside on again, on the panel: Maintenance, Relay. This does not switch it on.\n", was.Name)
		return nil
	}
	unpointAll(cfg, logger, out, []relay.Panel{was})
	fmt.Fprintf(out, "From outside is off for %s, and stays off until: panel-relay outside on %s\n", was.Name, was.Name)
	return nil
}

// groupCmd is `panel-relay group add|list|remove` (decision 282).
func groupCmd(cfg config, store *relay.Store, logger *log.Logger, args []string, in *bufio.Reader, out io.Writer) error {
	sub, id := "", ""
	if len(args) > 0 {
		sub = args[0]
	}
	if len(args) > 1 {
		id = args[1]
	}
	switch sub {
	case "add":
		if id == "" {
			return errors.New(`which group? panel-relay group add smith "The Smiths"`)
		}
		if err := store.AddGroup(id, strings.Join(args[2:], " ")); err != nil {
			return err
		}
		fmt.Fprintf(out, "Group %s is made. A join code for one of its panels: panel-relay code %s\n", id, id)
		return nil
	case "list":
		gs, err := store.Groups()
		if err != nil {
			return err
		}
		if len(gs) == 0 {
			fmt.Fprintln(out, `No group yet. Make one with: panel-relay group add smith "The Smiths"`)
			return nil
		}
		tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "GROUP\tTITLE\tPANELS\tCODES WAITING")
		for _, g := range gs {
			fmt.Fprintf(tw, "%s\t%s\t%d\t%d\n", g.ID, g.Title, g.Panels, g.Codes)
		}
		return tw.Flush()
	case "remove":
		if id == "" {
			return errors.New("which group? panel-relay group remove smith")
		}
		ps, err := store.List(id)
		if err != nil {
			return err
		}
		yes := len(args) > 2 && (args[2] == "--yes" || args[2] == "-y")
		if !yes {
			ask := fmt.Sprintf("Take away group %s? [y/N] ", id)
			if len(ps) > 0 {
				names := make([]string, len(ps))
				for i, p := range ps {
					names[i] = p.Name
				}
				ask = fmt.Sprintf("Take away group %s and its %s: %s? [y/N] ", id, panels(len(ps)), strings.Join(names, ", "))
			}
			if a := strings.ToLower(line(out, in, ask)); a != "y" && a != "yes" {
				fmt.Fprintln(out, "Nothing was taken away.")
				return nil
			}
		}
		gone, err := store.RemoveGroup(id)
		if err != nil {
			return err
		}
		unpointAll(cfg, logger, out, gone)
		fmt.Fprintf(out, "Group %s was taken away, with its %s; the relay drops them within half a minute.\n", id, panels(len(gone)))
		return nil
	}
	return errors.New("panel-relay group add ID \"Title\", group list, or group remove ID")
}

func panels(n int) string {
	if n == 1 {
		return "1 panel"
	}
	return fmt.Sprintf("%d panels", n)
}

// domainCmd is `panel-relay domain add|list|remove` (decision 283).
func domainCmd(cfg config, store *relay.Store, sub, domain string, in *bufio.Reader, out io.Writer) error {
	switch sub {
	case "add":
		domain = relay.CleanName(domain)
		if !relay.ValidName(domain) {
			return errors.New("which domain? panel-relay domain add example.nl")
		}
		token := line(out, in, fmt.Sprintf("A Cloudflare token for %s, with Zone: Read and DNS: Edit on it: ", domain))
		if token == "" {
			return errors.New("no token was given; nothing was kept")
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cf := &acme.Cloudflare{Token: token, API: cfg.CloudflareAPI}
		if _, _, err := cf.Zone(ctx, domain); err != nil {
			return fmt.Errorf("that token does not do for %s, so it was not kept: %w", domain, err)
		}
		if err := store.AddDomain(domain, token); err != nil {
			return err
		}
		fmt.Fprintf(out, "\nThe relay makes the records of names in %s with this token now.\n", domain)
		return nil
	case "list":
		ds, err := store.Domains()
		if err != nil {
			return err
		}
		if len(ds) == 0 {
			fmt.Fprintln(out, "No domain has a token of its own; every name's record is made with the token in relay.conf.")
		}
		for _, d := range ds {
			fmt.Fprintln(out, d)
		}
		return nil
	case "remove":
		if domain == "" {
			return errors.New("which domain? panel-relay domain remove example.nl")
		}
		if err := store.RemoveDomain(domain); err != nil {
			return err
		}
		fmt.Fprintf(out, "The token for %s is forgotten; its names' records are made with the token in relay.conf now.\n", relay.CleanName(domain))
		return nil
	}
	return errors.New("panel-relay domain add DOMAIN, domain list, or domain remove DOMAIN")
}

func main() {
	logger := log.New(os.Stderr, "", 0)
	if err := run(os.Args[1:], os.Stdout, logger); err != nil {
		fmt.Fprintln(os.Stderr, "panel-relay:", err)
		os.Exit(1)
	}
}
