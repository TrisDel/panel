// Command panel-api is the unprivileged HTTP tier.
//
// It runs as _panel, holds no privileges, and reaches the system only by
// asking panel-brokerd. It serves the web pages and the API itself, over TLS
// on the listening sockets panel-masterd opens for it (tls_cert, tls_key);
// in development it can listen plainly on loopback.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"panel/internal/api"
	"panel/internal/broker"
	"panel/internal/conf"
	"panel/internal/events"
	"panel/internal/httpx"
	"panel/internal/inherit"
	"panel/internal/modreg"
	"panel/internal/relay"
	"panel/internal/sandbox"
	"panel/internal/selfcert"
	"panel/internal/store"
	"panel/internal/tlsfiles"
)

// version is stamped by the Makefile. A build made without it says so.
var version = "dev"

/* updateURL is the download site new versions are looked for on (1.174.0,
 * decision 319): set when the release is built (release.sh, from
 * UPDATE_URL or DOWNLOAD_URL), and panel.conf's update_url instead when
 * that says otherwise. Empty: nowhere to look. */
var updateURL = ""

func main() {
	confPath := flag.String("f", "/etc/panel/panel.conf", "configuration file")
	showVersion := flag.Bool("v", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println("panel-api", version)
		return
	}

	logger := log.New(os.Stderr, "panel-api: ", log.LstdFlags|log.Lmsgprefix)
	if err := run(*confPath, logger); err != nil {
		logger.Fatalf("fatal: %v", err)
	}
}

func run(confPath string, logger *log.Logger) error {
	c, err := conf.Load(confPath)
	if err != nil {
		return err
	}

	var (
		dbPath     = c.Str("db", "/var/db/panel/panel.db")
		socketPath = c.Str("broker_socket", "/var/run/panel/broker.sock")
		moduleDir  = c.Str("module_dir", "/usr/local/share/panel/modules")
		webDir     = c.Str("web_dir", "/usr/local/share/panel/web")
		devMode    = c.Bool("dev", false)
	)

	if err := os.MkdirAll(filepath.Dir(dbPath), 0o750); err != nil {
		return err
	}

	addrs, err := listenAddrs(c.List("listen"))
	if err != nil {
		return err
	}
	// tls_self_signed implies the default paths, which the supervisor has
	// already written to. Resolving it the same way here is what stops this
	// tier from refusing to serve a certificate that exists.
	tlsCert, tlsKey := selfcert.Resolve(
		c.Str("tls_cert", ""), c.Str("tls_key", ""), c.Bool("tls_self_signed", false))
	if (tlsCert == "") != (tlsKey == "") {
		return fmt.Errorf("tls_cert and tls_key must be set together")
	}
	serveTLS := tlsCert != ""
	/* The certificate's fingerprint, for the Panels page (1.130.1): read
	 * here, from the file this tier serves, so what the page shows is what
	 * a phone is handed. A certificate that cannot be read leaves it
	 * blank; serving fails on it below anyway. */
	var certFP string
	if serveTLS {
		if pem, err := os.ReadFile(tlsCert); err == nil {
			certFP, _ = selfcert.Fingerprint(pem)
		}
	}

	/* Confined from here on, on every thread (1.92.3).
	 *
	 * This binary links cgo for SQLite, and the Go runtime cannot apply
	 * the sandbox to the threads of such a binary once it is running --
	 * which is how, until 1.92.3, it applied to one of them. So it is
	 * applied here, to this thread, and the binary starts again in place:
	 * the new image has one thread, confined, and every thread after it is
	 * made from that one. Nothing is open yet that a restart would lose;
	 * the listeners the master handed over survive an exec untouched.
	 *
	 * SQLite's temporary files go beside the database, which is inside the
	 * sandbox, rather than to /var/tmp, which is not. */
	/* The owner list's directory, made before the sandbox names it: a
	 * path that does not exist yet cannot be granted (1.156.0). */
	os.MkdirAll(c.Str("owners_dir", "/var/db/panel/owners"), 0o750)
	units := apiUnveils(c, dbPath, moduleDir, webDir, socketPath, tlsCert, tlsKey)
	// The configuration, by the path it was given: the restarted image
	// reads it again, and it need not be under /etc/panel.
	units = append(units, unveilUnit{confPath, "r"})
	for _, u := range units {
		sandbox.Unveil(u.path, u.perms)
	}
	if !c.Bool("api_unveil", true) {
		logger.Printf("WARNING: api_unveil = no; this tier is not sandboxed")
	} else if err := sandbox.ConfineAndReexec("SQLITE_TMPDIR=" + filepath.Dir(dbPath)); err != nil {
		logger.Printf("WARNING: the sandbox could not be applied: %v", err)
	}

	// Refuse the combination that quietly puts an unencrypted admin panel on
	// the network. Plain HTTP on loopback is fine: only something on this
	// machine reaches it, and that is what does the TLS.
	if public := publicAddrs(addrs); len(public) > 0 && !serveTLS && !devMode {
		if !c.Bool("allow_plaintext_public", false) {
			return fmt.Errorf(
				"listen = %s is not a loopback address and no tls_cert is set.\n"+
					"  Either put a TLS proxy in front and listen on 127.0.0.1 only,\n"+
					"  or set tls_cert and tls_key,\n"+
					"  or set allow_plaintext_public = yes if something else terminates TLS",
				strings.Join(public, ", "))
		}
		logger.Printf("WARNING: serving plaintext HTTP on %s", strings.Join(public, ", "))
	}

	/* A redirect with nowhere to send anybody.
	 *
	 * redirect_listen exists to send browsers from http to https. Configured on
	 * a panel that is not serving TLS, every request is sent to a port with
	 * nothing behind it -- so the machine answers, and then the browser fails,
	 * which is worse than not answering at all. Refused rather than warned
	 * about, because there is no case where it is what somebody meant.
	 */
	if len(c.List("redirect_listen")) > 0 && !serveTLS && !c.Bool("allow_plaintext_public", false) {
		return fmt.Errorf(
			"redirect_listen is set but this panel is not serving TLS, so the\n" +
				"  redirect would send browsers to a port with nothing on it.\n" +
				"  Either set tls_cert and tls_key, or remove redirect_listen,\n" +
				"  or set allow_plaintext_public = yes if something else terminates TLS")
	}

	proxies, err := trustedProxies(c, logger)
	if err != nil {
		return err
	}

	// Bind and open everything the process will ever need before the sandbox
	// closes: once Landlock is applied there is no second chance to widen it.
	var listeners []net.Listener
	if inherit.Supervised() {
		// The master binds these. That is how the panel can answer on 443
		// without this process ever having been root.
		listeners, err = inherit.All()
		if err != nil {
			return err
		}
		if len(listeners) == 0 {
			return fmt.Errorf("supervised but given no listeners")
		}
		addrs = addrs[:0]
		for _, l := range listeners {
			addrs = append(addrs, l.Addr().String())
		}
	} else {
		for _, a := range addrs {
			ln, err := net.Listen("tcp", a)
			if err != nil {
				for _, l := range listeners {
					l.Close()
				}
				return fmt.Errorf("listen on %s: %w", a, err)
			}
			listeners = append(listeners, ln)
		}
	}

	st, err := store.Open(dbPath)
	if err != nil {
		/* A database that will not open is usually a mount that is not
		 * there.
		 *
		 * On an appliance the state lives on its own partition, mounted
		 * `nofail` so a missing one does not stop the machine booting.
		 * The cost is that the panel then finds an empty directory on the
		 * root filesystem where its database should be, and says:
		 *
		 *   unable to open database file: permission denied
		 *
		 * which is true and sends somebody looking at file modes. The
		 * actual question is whether anything is mounted there, and the
		 * panel can answer it.
		 */
		return fmt.Errorf("%w%s", err, mountHint(dbPath))
	}
	defer st.Close()

	/* The published password, at every start (1.92.2).
	 *
	 * The live image creates `admin` with the password `panel`, and a
	 * machine installed from it kept that account -- as did any backup
	 * restored from one. Every start, before anything is served, an
	 * account still using it is made to choose another at its next sign-in.
	 * Nothing else about the account changes, and a machine where nobody
	 * uses it pays one key derivation per account. */
	if names, err := st.FlagPasswords(context.Background(),
		[]string{store.PublishedPassword}); err != nil {
		logger.Printf("WARNING: could not check for the published password: %v", err)
	} else if len(names) > 0 {
		logger.Printf("account(s) %s still use the published password; "+
			"each must choose a new one at its next sign-in", strings.Join(names, ", "))
	}

	hub := events.NewHub()
	for _, ch := range api.CoreChannels {
		if err := hub.Register(ch); err != nil {
			return err
		}
	}

	modules := modreg.New(hub, logger)
	for _, problem := range modules.Load(moduleDir) {
		// A malformed module is reported and skipped. The panel is how an
		// admin would fix it, so it must still start.
		logger.Printf("module rejected: %v", problem)
	}
	if n := len(modules.List()); n == 0 {
		logger.Printf("no modules installed (looked in %s)", moduleDir)
	} else {
		logger.Printf("%d module(s) loaded from %s", n, moduleDir)
	}

	brk := broker.NewClient(socketPath, c.Dur("broker_call_timeout", 30*time.Second))
	defer brk.Close()

	srv := api.New(api.Config{
		Version:      version,
		Store:        st,
		BlocklistDir: c.Str("blocklist_dir", "/var/db/panel/blocklists"),
		OwnersDir:    c.Str("owners_dir", "/var/db/panel/owners"),
		OwnersURL:    c.Str("owners_url", ""),
		Hub:          hub,
		Broker:       brk,
		Modules:      modules,
		WebDir:       webDir,
		// Must agree with the broker's upgrade_dir: panel-api writes a
		// spool file there and the broker reads a fixed path under it.
		UpgradeDir:   c.Str("upgrade_dir", "/var/db/panel/upgrade"),
		UpdateURL:    c.Str("update_url", updateURL),
		SessionTTL:   c.Dur("session_ttl", 12*time.Hour),
		CookieName:   c.Str("cookie_name", "panel_session"),
		CookieSecure: c.Bool("cookie_secure", !devMode),
		Proxies:      proxies,
		DevMode:      devMode,
		Logger:       logger,

		CertFingerprint: certFP,
	})

	if err := applySandbox(dbPath, moduleDir, webDir, socketPath, tlsCert, tlsKey, logger); err != nil {
		return err
	}

	httpSrv := &http.Server{
		Handler:      srv.Handler(),
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 0, // the event stream is a long-lived response
		IdleTimeout:  120 * time.Second,
		ErrorLog:     logger,
		TLSConfig:    &tls.Config{MinVersion: tls.VersionTLS12},
	}
	/* Which certificate (1.150.0, decision 232; internal/tlsfiles): the
	 * panel's name's to a browser asking for the name, the panel's own
	 * otherwise; each read again when its file changes. */
	var certs *tlsfiles.Loader
	if serveTLS {
		certs = &tlsfiles.Loader{Cert: tlsCert, Key: tlsKey, NamedDir: c.Str("acme_cert_dir", "/etc/panel/acme")}
		httpSrv.TLSConfig.GetCertificate = certs.GetCertificate
	}

	// Ends every open event stream when Shutdown begins. Without it
	// Shutdown waits for a connection that never becomes idle, blocks for
	// its full timeout, and the supervisor kills this process instead --
	// which is what "1 process refused to stop" was.
	httpSrv.RegisterOnShutdown(srv.OnShutdown)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go srv.PublishHeartbeat(ctx, c.Dur("heartbeat_interval", 5*time.Second))

	/* The dashboard's figures, pushed rather than polled.
	 *
	 * Does nothing at all while no browser is subscribed -- see
	 * Hub.Listeners. That is what makes this cheaper than the polling it
	 * replaces rather than merely faster: the work stops when the last
	 * tab closes, which a poll loop cannot know.
	 */
	// Home's cards, while a Home is open (1.99.0; replaces panel.vitals).
	go srv.PublishHome(ctx)
	go srv.FollowEvents(ctx)

	/* The fleet (1.101.0): this panel's own identity, beside the
	 * database, and mDNS. Over TLS only: a panel another one talks to
	 * must be able to prove who it is. */
	if serveTLS {
		fleetDir := c.Str("fleet_dir", filepath.Join(filepath.Dir(dbPath), "fleet"))
		port, _ := strconv.Atoi(httpsPortOf(addrs))
		if err := srv.StartFleet(ctx, fleetDir, port); err != nil {
			logger.Printf("fleet: %v; this panel cannot pair with others", err)
		}
		httpSrv.TLSConfig = srv.FleetTLS(httpSrv.TLSConfig)
		/* The relay (1.151.0, decisions 238-243): what it passes on is
		 * served here as any other connection, with the same
		 * certificates -- the name's to a browser, the fleet's to a panel. */
		relayLn := relay.NewListener()
		srv.StartRelay(ctx, api.RelayOptions{Dir: fleetDir, Name: certs.Name, Put: relayLn.Put})
		listeners = append(listeners, relayLn)
	}

	/* The traffic ring, so a page that opens can draw the minute BEFORE it
	 * opened. Unlike the vitals publisher this runs whether or not anybody
	 * is watching -- it has to, because the samples cannot be collected
	 * retrospectively -- and it is affordable because it is one read of
	 * /proc/net/dev with no process spawn. */
	go srv.SampleTraffic(ctx)
	go srv.Housekeeping(ctx)
	modules.StartPumps(ctx)

	scheme := "http"
	if serveTLS {
		scheme = "https"
	}
	/* Not sandbox.Supported() here.
	 *
	 * That answers "can this build restrict itself", which is true of any
	 * Linux binary whether or not the kernel in front of it has Landlock
	 * and whether or not the restriction has been applied yet. This line
	 * is printed before the sandbox goes on, so it says what will be
	 * attempted and the later "sandbox:" line says what took.
	 */
	logger.Printf("listening on %s://%s (dev=%v, sandbox=%s, trusted proxies=%v)",
		scheme, strings.Join(addrs, " "), devMode, sandbox.Describe(), !proxies.Empty())

	/* A listener named "redirect-*" serves one thing: a redirect to https.
	 *
	 * It is a separate http.Server with its own handler, not the panel behind a
	 * scheme check. Plain HTTP on a machine like this is where somebody on the
	 * network can read whatever is sent -- so nothing is sent: no session, no
	 * form, no error carrying anything. It answers, it points at https, and
	 * that is the whole of it.
	 */
	redirectSrv := &http.Server{
		Handler: withSpeed(withHere(withMore(redirectHandler(httpsPortOf(addrs)), srv.MoreHandler(false), shortHostname()),
			srv.HereHandler(false)), srv.SpeedPlainHandler()),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
		ErrorLog:          logger,
	}

	go func() {
		<-ctx.Done()
		logger.Printf("shutting down")
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		/* Both servers, not just the panel's.
		 *
		 * There are two: httpSrv on :443 and redirectSrv on :80, each
		 * Serve()ing its own listener, and the loop below waits for an
		 * error from every one of them before run() returns. Only httpSrv
		 * used to be shut down here, so redirectSrv's Serve never
		 * returned, the loop waited for an error that would never come,
		 * and this process sat there until the supervisor's grace period
		 * elapsed and killed it -- which the init reported as
		 * "1 process refused to stop" on a panel that was otherwise
		 * perfectly healthy.
		 *
		 * Shut down in parallel: sequentially, a slow drain on one would
		 * eat the other's budget. */
		var wg sync.WaitGroup
		for _, s := range []*http.Server{httpSrv, redirectSrv} {
			wg.Add(1)
			go func(s *http.Server) {
				defer wg.Done()
				s.Shutdown(shutCtx)
			}(s)
		}
		wg.Wait()
	}()

	names := inherit.Names()
	errs := make(chan error, len(listeners))
	for i, ln := range listeners {
		name := ""
		if i < len(names) {
			name = names[i]
		}
		/* A browser that went away without saying so -- a phone off the
		 * Wi-Fi -- is let go when it stops acknowledging, rather than held
		 * for the kernel's fifteen minutes (1.188.1; httpx.DeadPeers). */
		ln = httpx.DeadPeers(ln, 45*time.Second)
		go func(ln net.Listener, name string) {
			var err error
			switch {
			case strings.HasPrefix(name, "redirect-"):
				err = redirectSrv.Serve(ln)
			case serveTLS:
				err = httpSrv.ServeTLS(ln, "", "") // the certificates are tlsfiles'; see TLSConfig
			default:
				err = httpSrv.Serve(ln)
			}
			errs <- err
		}(ln, name)
	}
	for range listeners {
		if err := <-errs; err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	}
	return nil
}

// listenAddrs normalises the listen directive.
//
//	127.0.0.1:8080   loopback, IPv4 only        (the default, a proxy in front)
//	[::1]:8080       loopback, IPv6 only
//	0.0.0.0:8080     every IPv4 address
//	:8080  or  *:8080   every address, IPv4 and IPv6
//
// Several may be given, separated by commas.
func listenAddrs(entries []string) ([]string, error) {
	if len(entries) == 0 {
		return []string{"127.0.0.1:8080"}, nil
	}
	out := make([]string, 0, len(entries))
	for _, raw := range entries {
		a := strings.TrimSpace(raw)
		if strings.HasPrefix(a, "*:") {
			a = a[1:]
		}
		host, port, err := net.SplitHostPort(a)
		if err != nil {
			return nil, fmt.Errorf("listen: %q should look like \"address:port\": %w", raw, err)
		}
		if port == "" {
			return nil, fmt.Errorf("listen: %q has no port", raw)
		}
		if host != "" && net.ParseIP(host) == nil {
			return nil, fmt.Errorf("listen: %q is not an IP address; use an address, not a hostname", host)
		}
		out = append(out, a)
	}
	return out, nil
}

// publicAddrs returns the entries that are reachable from off the machine.
func publicAddrs(addrs []string) []string {
	var out []string
	for _, a := range addrs {
		host, _, err := net.SplitHostPort(a)
		if err != nil {
			continue
		}
		if host == "" {
			out = append(out, a) // ":8080" means every interface
			continue
		}
		ip := net.ParseIP(host)
		if ip == nil || ip.IsUnspecified() || !ip.IsLoopback() {
			out = append(out, a)
		}
	}
	return out
}

// trustedProxies reads the trusted_proxy directive.
//
// The default is loopback only, which is exactly right when a proxy on the
// same host terminates TLS. Set it to nothing at all and X-Forwarded-For is
// ignored entirely, which is what you want when the panel is reached directly.
func trustedProxies(c *conf.Conf, logger *log.Logger) (*httpx.TrustedProxies, error) {
	raw := c.Str("trusted_proxy", "127.0.0.0/8, ::1/128")
	if strings.EqualFold(strings.TrimSpace(raw), "none") {
		logger.Printf("trusted_proxy = none; X-Forwarded-For will be ignored")
		return httpx.None(), nil
	}
	p, err := httpx.ParseTrustedProxies(c.List("trusted_proxy"))
	if err != nil {
		return nil, err
	}
	if p.Empty() {
		return httpx.LoopbackOnly(), nil
	}
	return p, nil
}

// applySandbox limits the API tier to its database, its read-only assets, and
// the broker socket. Notably absent: any path under /etc/mail, /etc/pf.conf, or
// anywhere else a module's data lives. This tier cannot reach the system even
// if it is fully compromised.
type unveilUnit struct{ path, perms string }

/* apiUnveils is everything this tier may touch (1.92.3).
 *
 * The list the sandbox had before 1.92.3 was never enforced on more than
 * one thread, so it had never been tested -- and was missing half of what
 * the tier does: writing blocklist files and the upgrade spool, reading
 * its own traffic counters, and resolving names and checking certificates
 * when it fetches a blocklist. Each line says what it is for.
 */
func apiUnveils(c *conf.Conf, dbPath, moduleDir, webDir, brokerSocket, tlsCert, tlsKey string) []unveilUnit {
	units := []unveilUnit{
		{filepath.Dir(dbPath), "rwc"}, // database plus its -wal, -shm and temp files
		{moduleDir, "r"},              // manifests and module UI bundles
		{webDir, "r"},                 // the core shell
		{filepath.Dir(brokerSocket), "rw"},
		{"/var/run/panel/mod", "rw"}, // module daemon sockets
		{"/etc/localtime", "r"},
		{"/usr/share/zoneinfo", "r"},
		{"/etc/panel", "r"},
		// Blocklist files, written here and read by dnsmasq.
		{c.Str("blocklist_dir", "/var/db/panel/blocklists"), "rwc"},
		// The owner list (1.156.0; internal/owners), fetched weekly.
		{c.Str("owners_dir", "/var/db/panel/owners"), "rwc"},
		// An uploaded release lands here before the broker looks at it.
		{filepath.Join(c.Str("upgrade_dir", "/var/db/panel/upgrade"), "spool"), "rwc"},
		// Its own /proc: the traffic counters (/proc/net/dev is
		// /proc/self/net/dev) and the sandbox's own report. Not /proc.
		{"/proc/self", "r"},
		// Fetching a blocklist: names, then certificates.
		{"/etc/resolv.conf", "r"}, {"/etc/hosts", "r"}, {"/etc/nsswitch.conf", "r"},
		{"/etc/host.conf", "r"}, {"/etc/gai.conf", "r"},
		{"/etc/ssl", "r"}, {"/usr/share/ca-certificates", "r"},
		{"/etc/ca-certificates", "r"},
		{"/dev/urandom", "r"}, {"/dev/null", "rw"},
		// Only for the hint when the database will not open.
		{"/etc/fstab", "r"},
	}
	for _, p := range []string{tlsCert, tlsKey} {
		if p != "" {
			units = append(units, unveilUnit{p, "r"})
		}
	}
	/* The panel's name's certificate (1.150.0): the directory, not its
	 * files -- Landlock follows a file by what it is, and a renewal
	 * writes a new one in its place. */
	if d := c.Str("acme_cert_dir", "/etc/panel/acme"); d != "" {
		units = append(units, unveilUnit{d, "r"})
	}
	return units
}

func applySandbox(dbPath, moduleDir, webDir, brokerSocket, tlsCert, tlsKey string, logger *log.Logger) error {
	sandbox.PreloadTimezone()
	if !sandbox.Supported() {
		logger.Printf("WARNING: the sandbox (Landlock) is unavailable on this machine; running unsandboxed")
		return nil
	}
	/* Applied before the restart, in run(); this reports it. See
	 * apiUnveils for what is granted and why. A machine without Landlock,
	 * or api_unveil = no, says so here rather than failing to start. */
	if !sandbox.Confined() {
		why := "not applied"
		if !sandbox.Available() {
			why = "no landlock in this kernel"
		}
		logger.Printf("WARNING: sandbox: %s; this tier is running unconfined", why)
		return nil
	}
	if err := sandbox.UnveilBlock(); err != nil {
		logger.Printf("WARNING: sandbox: %v", err)
		return nil
	}
	// "inet" is retained for the already-bound listener; "unix" reaches the
	// broker and the module sockets; "flock" is SQLite's locking.
	/* No pledge equivalent, deliberately.
	 *
	 * Landlock restricts paths and capability dropping restricts what
	 * root can do; neither filters syscalls, and seccomp -- the only
	 * thing that would -- kills the process with SIGSYS at an arbitrary
	 * later moment when it is wrong. See internal/sandbox for the
	 * reasoning and README.md for what this build does and does not
	 * claim.
	 */
	/* What the kernel says is in force, not what was asked for.
	 *
	 * This said "sandboxed: pledge(...)" and went on saying it after
	 * Pledge was removed -- a log line describing a call that no longer
	 * existed, which is the stale-comment fault in the one place somebody
	 * looks to find out whether a security measure took effect. */
	logger.Printf("sandbox: %s", sandbox.Applied())
	return nil
}

/* mountHint explains a database that will not open, when the reason is a
 * partition that was never mounted.
 *
 * Deliberately narrow: it only speaks up when the directory holding the
 * database is empty AND something in fstab claims to mount a path that
 * contains it. An empty directory on its own means nothing -- a first
 * run has one -- and an unmentioned path is somebody's own arrangement.
 */
func mountHint(dbPath string) string {
	dir := filepath.Dir(dbPath)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) > 0 {
		return ""
	}
	fstab, err := os.ReadFile("/etc/fstab")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(fstab), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if !strings.HasPrefix(dir, strings.TrimRight(f[1], "/")+"/") && dir != f[1] {
			continue
		}
		mounted, _ := os.ReadFile("/proc/mounts")
		for _, m := range strings.Split(string(mounted), "\n") {
			g := strings.Fields(m)
			if len(g) >= 2 && g[1] == f[1] {
				return "" // it is mounted; this is a real permission problem
			}
		}
		return "\n  " + f[1] + " is in /etc/fstab and is not mounted, so " +
			dir + " is an empty\n  directory on the root filesystem rather " +
			"than the panel's storage.\n  Try: mount " + f[1]
	}
	return ""
}
