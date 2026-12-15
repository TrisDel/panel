// Command panel-mod-net-linux is the "net" module: the machine's interfaces,
// the devices on them, and what each has moved.
//
// It was written beside cmd/panel-mod-net, the OpenBSD implementation, so the
// cutover would be a decision rather than a side effect of writing this file.
// The decision was taken at 0.98.0: the OpenBSD tree was removed and this is
// the only net module. The "-linux" suffix stays because the manifest, the
// deploy script and the machines already running it all name it.
//
// A real, stated gap: this daemon does no *actual* privilege separation
// today, and says so loudly at startup -- but it is not true that nothing in
// this codebase addresses that, and an earlier version of this comment
// claimed exactly that before being corrected. internal/sandbox already
// wraps pledge(2)/unveil(2) with a portable stub for every other platform,
// used by every OpenBSD module and used here too: Supported() reports false
// on Linux, and the same WARNING log line every other module emits fires
// here as well, rather than this daemon inventing its own separate notice.
// What genuinely does not exist yet is a real Linux sandbox *behind* that
// abstraction -- seccomp-bpf, capabilities, a network namespace, some
// combination -- which is a real design question this codebase has not
// answered. The abstraction that would carry it once designed already
// exists and is already in use; the implementation behind it for Linux does
// not.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	"panel/internal/cards"
	"panel/internal/conntrack"
	"panel/internal/devid"
	"panel/internal/dnsmasqleases"
	"panel/internal/homecards"
	"panel/internal/inherit"
	"panel/internal/linuxnetinfo"
	"panel/internal/mdnsrelay"
	"panel/internal/modevents"
	"panel/internal/nftacct"
	"panel/internal/rbac"
	"panel/internal/sandbox"
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "panel-mod-net-linux:", err)
		os.Exit(1)
	}
}

func run() error {
	var socketPath string
	var leaseFile string
	var brokerSocket string
	var accounting bool
	var probeTarget string
	var stateDir string
	flag.StringVar(&socketPath, "socket", "", "unix socket to listen on")
	/* Its own directory (1.226.0; the manifest's wants_state): where the
	 * names behind addresses are kept across a restart, for a day. Empty:
	 * in memory only, as before. */
	flag.StringVar(&stateDir, "state", "", "directory for the names kept across a restart")
	// dnsmasq's default lease file. A flag rather than a constant because
	// the path is a deployment choice (dnsmasq's own dhcp-leasefile
	// directive sets it), and because pointing this at a fixture is how
	// the join gets exercised without a running dnsmasq.
	flag.StringVar(&leaseFile, "leases", "/var/lib/misc/dnsmasq.leases",
		"dnsmasq lease file, for device names")
	// panel-masterd passes -socket and -broker to every module it starts,
	// unconditionally (see cmd/panel-masterd/main.go). This daemon makes no
	// broker calls yet -- it only reads the kernel's own interface state,
	// which needs no privilege -- but it has to accept the flag or the
	// master's exec fails and it crash-loops. Accepted and kept rather than
	// discarded, so the first verb call has the path already in hand.
	flag.StringVar(&brokerSocket, "broker", "", "broker socket")
	// Off unless asked for. Accounting installs an nftables table, which
	// is a change to the machine's packet path -- small, counters only,
	// policy accept, but a change. A read-only module that silently starts
	// writing kernel state the first time it is upgraded would be a
	// genuinely unpleasant surprise, so it is opt-in and the manifest asks
	// for it explicitly.
	// Empty means the default route's gateway, worked out per request so a
	// changed uplink is picked up without a restart.
	flag.StringVar(&probeTarget, "probe", "",
		"host:port to test reachability against (default: the gateway)")
	flag.BoolVar(&accounting, "accounting", false,
		"install an nftables table counting per-device traffic")
	flag.Parse()
	if socketPath == "" {
		return errors.New("-socket is required")
	}

	/* Prefixed, like the broker's.
	 *
	 * Every daemon's stderr lands in one file, so an unprefixed line
	 * is a line nobody can attribute. It did not matter while modules
	 * only logged their own startup; it does now that six of them each
	 * report what their sandbox applied, and eight near-identical
	 * lines in a row say nothing about which daemon is which. */
	logger := log.New(os.Stderr, "net: ", log.LstdFlags|log.Lmsgprefix)
	/* The timezone is loaded here, not in applySandbox.
	 *
	 * It has to happen before the sandbox and the sandbox now happens
	 * later, after the listener exists -- which is the order unveil's
	 * discipline always asked for: open everything you need, then
	 * restrict. Applying first cost this module its socket, because the
	 * socket is created afterwards and its directory was not granted.
	 */
	logger.Printf("timezone: %s", sandbox.PreloadTimezone())
	/* A broker client, for connection sharing.
	 *
	 * This module reads the kernel for everything else and needs no
	 * privilege for it. Sharing is the exception: it is a NAT rule, so
	 * the firewall owns the verbs (fw.sharing.get and .render, which name
	 * this module in AlsoFor), and the Interfaces page is where somebody
	 * asks the question -- it is the page about which interface faces
	 * which way.
	 *
	 * Optional. Run by hand with no -broker, the interfaces and clients
	 * still work and the sharing section reports that it cannot be read.
	 */
	var brk *broker.Client
	if brokerSocket != "" {
		brk = broker.NewClient(brokerSocket, 30*time.Second)
		defer brk.Close()
	} else {
		logger.Printf("no -broker: connection sharing will not be readable")
	}

	/* The listener comes from the master when there is one.
	 *
	 * This used to unconditionally os.Remove() the socket path and create
	 * its own, which is the right thing when run by hand and actively
	 * wrong under the master: the master had already created that socket
	 * and chowned it root:_panel, and removing it threw that away. The
	 * replacement was made by this process -- running as root, per the
	 * manifest -- so it came out root:root, and panel-api, which runs as
	 * _panel, got "permission denied" on every request. Every card on the
	 * dashboard read "not reporting" with nothing in the master's log to
	 * explain it, because from the master's side nothing had failed.
	 *
	 * The tell, once the two sockets were compared: /run/panel/broker.sock
	 * was root:_panel and /run/panel/mod/net.sock was root:root, from the
	 * same run of the same supervisor. The broker uses its inherited
	 * listener; this did not.
	 *
	 * inherit.Supervised() is the same check the OpenBSD modules made before
	 * they were removed, and the fallback below is for
	 * running this daemon by hand, which the README documents.
	 */
	var ln net.Listener
	if inherit.Supervised() {
		got, err := inherit.Listener("sock")
		if err != nil {
			return err
		}
		ln = got
	} else {
		if err := os.MkdirAll(filepath.Dir(socketPath), 0o750); err != nil {
			return err
		}
		if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
			return err
		}
		// The umask, rather than a chmod after the fact: between Listen and
		// Chmod the socket is briefly world-writable, and a module socket
		// is the one thing on this machine that must never be.
		old := syscall.Umask(0o177)
		got, err := net.Listen("unix", socketPath)
		syscall.Umask(old)
		if err != nil {
			return fmt.Errorf("listen on %s: %w", socketPath, err)
		}
		defer os.Remove(socketPath)
		ln = got
	}

	/* Now, and not before.
	 *
	 * Everything this process will open is open: the socket exists, the
	 * listener is bound. unveil's discipline is open-then-restrict, and
	 * applying it earlier cost this module its socket -- the directory
	 * had not been granted because the socket had not been created.
	 */
	/* Connection accounting (1.156.0, decision 267): bytes and a start
	 * for each connection. Before the sandbox, whose rules are added only
	 * for paths that exist; /flows asks again, for a conntrack loaded
	 * later. */
	if err := conntrack.EnsureAccounting(); err != nil {
		logger.Printf("%v", err)
	}
	applySandbox(logger, socketPath, stateDir)

	var acct *accountant
	if accounting {
		acct = &accountant{logger: logger}
		logger.Printf("per-device traffic accounting enabled (nftables table %q)", nftacct.TableName)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	/* Home's cards' state, and what the kernel says as it happens
	 * (1.100.0): one of each for the life of the process. */
	home := &homeCards{}
	home.conns.Keep = 40
	hub := modevents.NewHub()
	watchNetwork(ctx, hub, home, leaseFile, logger)

	/* The casting relay (1.198.1; internal/mdnsrelay): while the Isolated
	 * network is on, a phone at home finds the TV on it. Which ports, the
	 * broker's word; nothing to do on a machine that is not the router. */
	if brk != nil {
		go mdnsrelay.Run(ctx, func(ctx context.Context) (string, string) {
			var got struct {
				LAN      string `json:"lan"`
				Isolated string `json:"isolated"`
			}
			cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if err := brk.Call(cctx, "net.networks", map[string]any{}, proto.Actor{User: "net"}, &got); err != nil {
				return "", ""
			}
			return got.LAN, got.Isolated
		}, logger)
	}

	/* The Devices card's hour (1.124.0; pulse.go): one reading every ten
	 * seconds for the life of the process. */
	ident := devid.New()
	pl := newPulse(pulseKeep)
	go pl.run(ctx, readPulse(home, leaseFile, acct, ident, logger), logger)
	// The line's loss and delay (1.144.0; line.go).
	go runLine(ctx)
	/* The connections' names, from the DNS answers this machine sends
	 * (1.156.0, decision 265; flows.go). */
	fw := newFlowWatch()
	defer fw.keep(ctx, stateDir, logger)()
	go fw.listen(ctx, logger)

	srv := &http.Server{
		Handler:      routes(logger, leaseFile, acct, brk, probeTarget, ident, home, hub, pl, fw, ctx.Done()),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		ErrorLog:     logger,
	}

	logger.Printf("listening on %s", socketPath)

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutCtx)
	}()

	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// applySandbox has the same shape and the same log wording in every
// module, so a log searched for "the sandbox (Landlock) is unavailable"
// finds every one the same way. On Linux the sandbox is Landlock, behind
// internal/sandbox (see its package comment); on a kernel without it,
// Supported() is false and this only says so.
/* applySandbox restricts this process to the paths it needs.
 *
 * Called *after* the listener is open, which is the discipline unveil
 * always asked for and which applying it first quietly broke: the socket
 * is created after this point, and its directory had not been granted, so
 * the module failed to listen at all.
 */
func applySandbox(logger *log.Logger, socketPath, stateDir string) {
	/* This module reads. It parses /proc and /sys, runs ip(8), and holds a
	 * socket the master handed it -- it writes nothing of its own.
	 *
	 * /proc and /sys are granted read-only. They are not ordinary
	 * directories and Landlock treats them as it treats any other path,
	 * which is what makes this useful: a compromised module can read
	 * kernel state, which it already could, and cannot reach /etc or
	 * /var/db at all.
	 */
	for _, p := range []struct{ path, perms string }{
		{"/proc", "r"},
		{"/sys", "r"},
		// ip(8) and the shared libraries it needs.
		{"/sbin", "rx"},
		{"/usr/sbin", "rx"},
		{"/bin", "rx"},
		{"/usr/bin", "rx"},
		{"/lib", "rx"},
		{"/usr/lib", "rx"},
		/* Go's os/exec gives every child /dev/null for stdin (1.92.3):
		 * with the sandbox on every thread, running `ip` failed here
		 * before it started. */
		{"/dev/null", "rw"},
		// The loader's cache, for the tools it runs (1.92.3).
		{"/etc/ld.so.cache", "r"},
		// Where its own socket lives. Taken from the path it was given
		// rather than assumed to be /run/panel, because the smoke test
		// runs the whole stack out of a temporary directory.
		{filepath.Dir(socketPath), "rwc"},
		// Its own leases read, when configured.
		{"/var/lib/misc", "r"},
		// Its own directory, the names kept for a day (1.226.0).
		{stateDir, "rwc"},
	} {
		if p.path == "" {
			continue
		}
		if err := sandbox.Unveil(p.path, p.perms); err != nil {
			logger.Printf("WARNING: sandbox %s: %v", p.path, err)
		}
	}
	/* The two connection-accounting switches, written as well as read
	 * (1.156.0, decision 267): where they exist now; a conntrack loaded
	 * later leaves them to the next start. */
	for _, p := range []string{"/proc/sys/net/netfilter/nf_conntrack_acct", "/proc/sys/net/netfilter/nf_conntrack_timestamp"} {
		if _, err := os.Stat(p); err == nil {
			if err := sandbox.Unveil(p, "rw"); err != nil {
				logger.Printf("WARNING: sandbox %s: %v", p, err)
			}
		}
	}
	// The IEEE registry, for a device's maker (1.91.8) -- see the DHCP
	// module's applySandbox. Only when installed.
	if fi, err := os.Stat(devid.DefaultOUIDir); err == nil && fi.IsDir() {
		if err := sandbox.Unveil(devid.DefaultOUIDir, "r"); err != nil {
			logger.Printf("WARNING: sandbox %s: %v", devid.DefaultOUIDir, err)
		}
	}
	if err := sandbox.UnveilBlock(); err != nil {
		/* Not fatal. A sandbox that will not apply is worth shouting
		 * about, and a module that refuses to start over it takes the
		 * Network page down for a security measure that was meant to be
		 * defence in depth. */
		logger.Printf("WARNING: could not apply the sandbox: %v", err)
		return
	}

	/* Root for one thing: reading interface state through ip(8), which
	 * needs CAP_NET_ADMIN for some of what it reports. Everything else
	 * root could do is dropped -- about thirty capabilities, including
	 * bypassing file permissions and loading kernel modules.
	 */
	/* And CAP_NET_RAW (1.156.0, decision 265): the packet socket that
	 * reads DNS answers for the connections' names (internal/dnswatch). */
	if err := sandbox.DropTo(sandbox.CapNetAdmin, sandbox.CapNetRaw); err != nil {
		logger.Printf("WARNING: could not drop capabilities: %v", err)
	}
	/* What was actually applied, read back from the kernel rather than
	 * reported from intent.
	 *
	 * Describe() says what the sandbox *would* do; this says what it did.
	 * The difference matters: a log line printed from intent is a security
	 * measure that reports success whether or not anything happened, which
	 * is the worst kind of reassurance.
	 */
	logger.Printf("sandbox: %s", sandbox.Applied())
}

/* The permission helpers this module did not have.
 *
 * Every other module checks a grant before doing anything; this one
 * checked nothing, so the connection-sharing toggle went straight through
 * for anybody who could reach the page. That was a gap before interface
 * editing existed and would have been a much larger one after, so it is
 * closed here rather than widened.
 */
const (
	permRead  = "net.access"
	permWrite = "net.write"
)

func allowed(r *http.Request, perm string) bool {
	for _, g := range strings.Fields(r.Header.Get("X-Panel-Grants")) {
		if rbac.Match(g, perm) {
			return true
		}
	}
	return false
}

func deny(w http.ResponseWriter, perm string) {
	writeJSON(w, http.StatusForbidden, map[string]any{
		"error": map[string]string{
			"code":    "forbidden",
			"message": "Your account does not have permission for that.",
			"hint":    "Required permission: " + perm,
		},
	})
}

/* forward passes the request body straight to a verb.
 *
 * The broker validates every verb's arguments, so a second copy of those
 * rules here would be a second thing to keep in step. Same shape as the
 * other modules'.
 */
func forward(w http.ResponseWriter, r *http.Request, brk *broker.Client,
	logger *log.Logger, verb string) {
	if brk == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": map[string]string{"code": "no_broker",
				"message": "The privileged helper is not running."}})
		return
	}
	var args json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&args); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": map[string]string{"code": "bad_request",
				"message": "Expected a JSON object."}})
		return
	}
	var out map[string]any
	if err := brk.Call(r.Context(), verb, args, actorOf(r), &out); err != nil {
		logger.Printf("%s: %v", verb, err)
		writeJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// actorOf builds the caller's identity from the headers panel-api attaches
// to every proxied request, exactly as every OpenBSD module did before
// they were removed at 0.98.0. Not currently used -- this
// daemon makes no broker calls yet, since the privilege-separation redesign
// that would let it call one safely has not happened (see the package doc
// comment) -- but the project enforces this shape on every module main
// unconditionally (internal/broker/server/actor_remote_test.go), specifically
// so a module that starts making broker calls later cannot forget to carry
// RemoteAddr along and silently break lockout prediction the way 0.33.1 did.
// Kept ready rather than added under pressure once the first real verb call
// is written.
func actorOf(r *http.Request) proto.Actor {
	var id int64
	fmt.Sscanf(r.Header.Get("X-Panel-User-Id"), "%d", &id)
	return proto.Actor{
		User:       r.Header.Get("X-Panel-User"),
		UserID:     id,
		RemoteAddr: r.Header.Get("X-Panel-Remote"),
		RequestID:  r.Header.Get("X-Panel-Request-Id"),
	}
}

// overview is what /overview and /facts are both built from -- one real
// read of the kernel's state per request, the same "one call rather than
// several that can disagree" reasoning the OpenBSD dhcp module's reading
// struct documented.
func overview(ctx context.Context) (interfaces []linuxnetinfo.Interface, facts []linuxnetinfo.Fact, err error) {
	addrOut, err := runIP(ctx, "-d", "-j", "-s", "addr", "show")
	if err != nil {
		return nil, nil, fmt.Errorf("ip addr show: %w", err)
	}
	list, err := linuxnetinfo.ParseAddrShow(addrOut)
	if err != nil {
		return nil, nil, fmt.Errorf("parsing ip addr show: %w", err)
	}

	// The default route is its own call and is allowed to fail quietly: a
	// machine with no default route (LAN-only, mid-boot, deliberately
	// air-gapped) is a real, ordinary state, not an error this endpoint
	// should refuse to answer over.
	if routeOut, rerr := runIP(ctx, "-j", "route", "show", "default"); rerr == nil {
		linuxnetinfo.MarkEgress(list, linuxnetinfo.DefaultRouteInterface(routeOut))
	}

	return list, linuxnetinfo.Infer(list), nil
}

// neighbors reads the kernel's neighbour table. Its own call rather than
// part of overview(): /overview and /facts have no use for it, and asking
// for it on every one of those requests would be three ip(8) invocations
// where two do.
func neighbors(ctx context.Context) ([]linuxnetinfo.Neighbor, error) {
	// -s for how long ago each device last proved it was there (1.199.9).
	out, err := runIP(ctx, "-s", "-j", "neigh", "show")
	if err != nil {
		return nil, fmt.Errorf("ip neigh show: %w", err)
	}
	list, err := linuxnetinfo.ParseNeighShow(out)
	if err != nil {
		return nil, fmt.Errorf("parsing ip neigh show: %w", err)
	}
	return list, nil
}

func runIP(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ip", args...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("%w: %s", err, string(ee.Stderr))
		}
		return "", err
	}
	return string(out), nil
}

/* probeReach is the reachability probe (see GET /reachability).
 *
 * A TCP connect, not a ping: ICMP is blocked or unforwarded in enough
 * places -- QEMU's user networking among them -- that a failed ping proves
 * very little, and a completed TCP handshake is unambiguous. The default
 * target is the gateway, port 53: the first hop out, which belongs to
 * whoever provides the connection, rather than a stranger's server probed
 * on a timer from every appliance running this. */
func probeReach(ctx context.Context, probeTarget string) map[string]any {
	target := probeTarget
	if target == "" {
		out, err := runIP(ctx, "-j", "route", "show", "default")
		if err == nil {
			if gw := linuxnetinfo.DefaultGateway(out); gw != "" {
				target = net.JoinHostPort(gw, "53")
			}
		}
	}
	if target == "" {
		return map[string]any{
			"reachable": false,
			"detail":    "there is no default route, so there is nothing to reach",
		}
	}
	/* A short timeout: a slow answer is a bad answer, and the page would
	 * rather say "not reachable" and correct itself than hang a card. */
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", target)
	if err == nil {
		conn.Close()
		return map[string]any{"reachable": true, "target": target}
	}
	/* A refused connection means the host answered: routing works, it is
	 * just not listening on that port. That is a reachable network. */
	if isRefused(err) {
		return map[string]any{"reachable": true, "target": target,
			"detail": "the host answered but is not listening on that port"}
	}
	return map[string]any{"reachable": false, "target": target, "detail": err.Error()}
}

/* homeCards holds what the net module's Home cards need between one
 * request and the next (1.99.0): the counters the traffic rates are a
 * difference of, the connection count's recent history, and the uplink and
 * interface list -- read from ip(8), which is too dear to run twice a
 * second, so kept for thirty seconds as the page's chart used to. */
type homeCards struct {
	rates homecards.Rates
	conns homecards.Spark
	mu    sync.Mutex
	at    time.Time
	wan   string
	names []string
	// knownWAN is the last uplink there was (lastWAN).
	knownWAN string
}

/* lastWAN is the uplink as last known: what it was before whatever just
 * changed. Pulling the uplink's cable takes the default route with it, and
 * read afterwards the uplink would be nobody; so the last one there was is
 * kept until another takes its place. */
func (h *homeCards) lastWAN(ctx context.Context) string {
	wan, _ := h.topology(ctx)
	h.mu.Lock()
	defer h.mu.Unlock()
	if wan != "" {
		h.knownWAN = wan
	}
	return h.knownWAN
}

// forgetTopology makes the next read ask ip(8) again: the kernel said a
// link, an address or a route changed (events.go).
func (h *homeCards) forgetTopology() {
	h.mu.Lock()
	h.at = time.Time{}
	h.mu.Unlock()
}

func (h *homeCards) topology(ctx context.Context) (string, []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if time.Since(h.at) < 30*time.Second {
		return h.wan, h.names
	}
	h.at = time.Now()
	list, facts, err := overview(ctx)
	if err != nil {
		h.wan, h.names = "", nil
		return "", nil
	}
	h.wan = ""
	for _, f := range facts {
		if f.Role == "wan" {
			h.wan = f.Interface
		}
	}
	h.names = nil
	for _, i := range list {
		if i.Name != "" && i.Name != "lo" {
			h.names = append(h.names, i.Name)
		}
	}
	return h.wan, h.names
}

func routes(logger *log.Logger, leaseFile string, acct *accountant, brk *broker.Client, probeTarget string,
	ident *devid.Identifier, home *homeCards, hub *modevents.Hub, pl *pulse, fw *flowWatch, stop <-chan struct{}) http.Handler {
	mux := http.NewServeMux()

	/* What happens, as it happens (1.100.0; events.go, package
	 * modevents): kept open by the web tier. */
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		hub.Serve(w, r, stop)
	})

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": version})
	})

	mux.HandleFunc("GET /overview", func(w http.ResponseWriter, r *http.Request) {
		list, facts, err := overview(r.Context())
		if err != nil {
			logger.Printf("overview: %v", err)
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"interfaces": list, "facts": facts})
	})

	/* Just the byte counters for one interface, for a chart that polls
	 * twice a second.
	 *
	 * /overview shells out to `ip -d -j -s addr show`, parses every
	 * interface and runs the role inference over all of them. That is the
	 * right cost for a page describing the network and the wrong cost
	 * 120 times a minute: the dashboard chart wants two numbers and was
	 * paying for a full topology read to get them.
	 *
	 * sysfs has them as two file reads and no subprocess at all. The
	 * interface is named by the caller, which already knows it -- asking
	 * this endpoint to work out which interface is the uplink would put
	 * the expensive part straight back in.
	 */
	mux.HandleFunc("GET /counters", func(w http.ResponseWriter, r *http.Request) {
		iface := strings.TrimSpace(r.URL.Query().Get("interface"))
		/* Validated, not trusted: this becomes a path under /sys. A name
		 * with a slash or a .. in it would read a file somewhere else
		 * entirely, and "eth0/../../../etc/passwd" is a plausible thing
		 * for somebody to try. Interface names are short and
		 * alphanumeric with a few punctuation marks; anything else is not
		 * a name. */
		if iface == "" || !validIfaceName(iface) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": map[string]string{"code": "bad_interface",
					"message": "A valid interface name is required."}})
			return
		}
		in, out, err := ifaceCounters(iface)
		if err != nil {
			// A renamed or removed interface is an ordinary state, not an
			// error worth a 500: the caller re-reads /overview and finds
			// out what the uplink is now.
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"interface": iface, "bytes_in": in, "bytes_out": out,
			// The kernel's own clock for this reading, so a caller
			// computing a rate divides by the real interval rather than
			// by however long its own timer thinks it has been.
			"at": time.Now().UnixMilli(),
		})
	})

	/* Is anything out there actually reachable?
	 *
	 * The dashboard used to claim "everything's working" on the strength
	 * of an interface holding a default route, having tested nothing. A
	 * user found that: ping failed while the page said all was well. This
	 * is the missing test.
	 *
	 * A TCP connect, not a ping. ICMP is blocked or unforwarded in enough
	 * places -- QEMU's user networking among them, which is what the dev
	 * VM runs on -- that a failed ping proves very little, and a router
	 * reporting "no internet" because ICMP is filtered would be worse
	 * than saying nothing. A completed TCP handshake is unambiguous.
	 *
	 * The default target is the gateway, configurable by -probe. The
	 * gateway is the first hop out and belongs to whoever provides the
	 * connection, so probing it every few seconds is not leaning on a
	 * stranger's server -- which contacting a public resolver on a timer,
	 * from every appliance running this, would be. The cost is that it
	 * tests reachability of the first hop rather than the internet; a
	 * deployment that wants the stronger claim can point it further out.
	 */
	// The line and its cables, for the health check (1.144.0; line.go).
	mux.HandleFunc("GET /line", lineHandler(home))
	// Each round of it, for the outage log (1.190.0; line.go).
	mux.HandleFunc("GET /line/rounds", roundsHandler)

	mux.HandleFunc("GET /reachability", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, probeReach(r.Context(), probeTarget))
	})

	/* Connections: the kernel's conntrack counts, and which LAN hosts
	 * hold them. Here since 1.93.1, moved from the firewall module: every
	 * device has a network and a Network page, and not every device will
	 * have a Firewall page (design/appliances.md, decision 9).
	 *
	 * Read directly: /proc/sys/net/netfilter is world-readable, and the
	 * table is asked of the kernel over netlink (1.119.1; /proc/net/
	 * nf_conntrack only where that is refused), which this module, as
	 * root, may: a broker round trip would buy nothing. Two
	 * endpoints because they cost differently: the counts are two small
	 * files; the breakdown is linear in the number of connections. */
	mux.HandleFunc("GET /connections", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		counts, err := conntrack.ReadCounts()
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": err.Error()})
			return
		}
		// A zero maximum: conntrack not loaded, said as such rather than
		// as "0 connections", which reads as an idle network.
		if counts.Max == 0 {
			writeJSON(w, http.StatusOK, map[string]any{
				"unavailable": "the kernel is not tracking connections"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"count": counts.Count, "max": counts.Max})
	})

	/* Home's cards (1.99.0; internal/homecards): the traffic chart's newest
	 * point for every interface, the connection table, and whether the
	 * first hop out answers. */
	mux.HandleFunc("GET /cards", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		out := cards.Reply{Cards: map[string]cards.Card{}}
		if homecards.Wants(r, "traffic") {
			wan, names := home.topology(r.Context())
			counters := map[string][2]float64{}
			for _, n := range names {
				if !validIfaceName(n) {
					continue
				}
				if in, o, err := ifaceCounters(n); err == nil {
					counters[n] = [2]float64{float64(in), float64(o)}
				}
			}
			at := float64(time.Now().UnixNano()) / 1e9
			out.Cards["traffic"] = homecards.Traffic(at, home.rates.Sample(at, counters), wan, names)
		}
		if homecards.Wants(r, "connections") {
			counts, err := conntrack.ReadCounts()
			switch {
			case err != nil:
				out.Cards["connections"] = homecards.Connections(0, 0, "not reporting", nil)
			case counts.Max == 0:
				out.Cards["connections"] = homecards.Connections(0, 0, "the kernel is not tracking connections", nil)
			default:
				spark := home.conns.Add(float64(counts.Count))
				out.Cards["connections"] = homecards.Connections(int64(counts.Count), int64(counts.Max), "", spark)
			}
		}
		if homecards.Wants(r, "internet") {
			got := probeReach(r.Context(), probeTarget)
			reachable, _ := got["reachable"].(bool)
			target, _ := got["target"].(string)
			detail, _ := got["detail"].(string)
			out.Cards["internet"] = homecards.Internet(reachable, target, detail)
		}
		writeJSON(w, http.StatusOK, out)
	})

	mux.HandleFunc("GET /connections/hosts", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		/* Narrowed to the LAN, worked out here rather than sent by the
		 * page: a page that asked before its interface list arrived used
		 * to send no prefixes and be told no LAN address was configured.
		 * A page may still name prefixes (?lan=). */
		var prefixes []string
		for _, p := range strings.Split(r.URL.Query().Get("lan"), ",") {
			if p = strings.TrimSpace(p); p != "" {
				prefixes = append(prefixes, p)
			}
		}
		var hosts []conntrack.Host
		var err error
		scope := "lan"
		if len(prefixes) > 0 {
			hosts, err = conntrack.ReadHosts(prefixes)
		} else {
			_, facts, ferr := overview(r.Context())
			if ferr != nil {
				writeJSON(w, http.StatusOK, map[string]any{"unavailable": "the interfaces could not be read: " + ferr.Error()})
				return
			}
			var networks []*net.IPNet
			networks, scope = hostNetworks(facts)
			hosts, err = conntrack.ReadHostsKeep(conntrack.KeepOn(networks, ownAddresses()))
		}
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": err.Error()})
			return
		}
		if hosts == nil {
			hosts = []conntrack.Host{}
		}
		if len(hosts) > 10 {
			hosts = hosts[:10]
		}
		writeJSON(w, http.StatusOK, map[string]any{"hosts": hosts, "scope": scope})
	})

	mux.HandleFunc("GET /facts", func(w http.ResponseWriter, r *http.Request) {
		_, facts, err := overview(r.Context())
		if err != nil {
			logger.Printf("facts: %v", err)
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"facts": facts})
	})

	/* Connection sharing, on the page that asks about interfaces.
	 *
	 * Proxied to the firewall's verbs rather than reimplemented: the
	 * ruleset has one owner. This module is named in their AlsoFor, so the
	 * grant is explicit rather than a consequence of both daemons running
	 * as root.
	 */
	mux.HandleFunc("GET /sharing", func(w http.ResponseWriter, r *http.Request) {
		if brk == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"unavailable": "no broker connection"})
			return
		}
		var out map[string]any
		if err := brk.Call(r.Context(), "fw.sharing.get", map[string]any{}, actorOf(r), &out); err != nil {
			/* The Firewall module off (1.96.0) means Router is off too --
			 * Router requires it -- so there is no sharing to show, and the
			 * page leaves the section out rather than report a fault. */
			var pe *proto.Error
			if errors.As(err, &pe) && pe.Code == proto.CodeNotEnabled {
				writeJSON(w, http.StatusOK, map[string]any{"router": false, "sharing": false})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, out)
	})

	/* What this machine accepts from the network, side by side (1.95.0):
	 * the read-only line decision 9 puts on this page. Worked out by the
	 * firewall's owner from the rules in force; this module only asks. */
	mux.HandleFunc("GET /open", func(w http.ResponseWriter, r *http.Request) {
		if brk == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"unavailable": "no broker connection"})
			return
		}
		var out map[string]any
		if err := brk.Call(r.Context(), "core.firewall.open", map[string]any{}, actorOf(r), &out); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, out)
	})

	mux.HandleFunc("POST /sharing", func(w http.ResponseWriter, r *http.Request) {
		/* Guarded now. Turning sharing off cuts the whole network off
		 * from the internet, which is not something a read-only account
		 * should be able to do. */
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		if brk == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"error": map[string]string{"code": "no_broker",
					"message": "The privileged helper is not running."}})
			return
		}
		var args json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&args); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": map[string]string{"code": "bad_request",
					"message": "Expected a JSON object."}})
			return
		}
		var out map[string]any
		if err := brk.Call(r.Context(), "fw.sharing.set", args, actorOf(r), &out); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, out)
	})

	/* The interfaces as the file has them, which is not what the kernel
	 * has: a stanza can be configured and down, and an interface can be
	 * up with no stanza at all. The page shows the kernel's view and
	 * edits the file's, so it needs both. */
	mux.HandleFunc("GET /interfaces", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		if brk == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"unavailable": "the privileged helper is not running"})
			return
		}
		var out map[string]any
		if err := brk.Call(r.Context(), "net.iface.list", map[string]any{}, actorOf(r), &out); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, out)
	})

	mux.HandleFunc("POST /interfaces/render", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "net.iface.render")
	})

	mux.HandleFunc("POST /interfaces/apply", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "net.iface.commit")
	})

	/* The band at the top of every page polls these. A subject in
	 * PENDING_SUBJECTS needs all three -- see pending-band-check. */
	mux.HandleFunc("GET /pending", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		if brk == nil {
			writeJSON(w, http.StatusOK, map[string]any{"pending": nil})
			return
		}
		var out map[string]any
		if err := brk.Call(r.Context(), "net.iface.pending", map[string]any{}, actorOf(r), &out); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"pending": nil})
			return
		}
		writeJSON(w, http.StatusOK, out)
	})

	mux.HandleFunc("POST /confirm", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "net.iface.confirm")
	})

	mux.HandleFunc("POST /rollback", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "net.iface.rollback")
	})

	mux.HandleFunc("GET /clients", func(w http.ResponseWriter, r *http.Request) {
		/* The facts are needed as well as the neighbour table: which
		 * interfaces are LANs is what scopes this. Names and traffic are a
		 * best-effort enrichment, never a reason to fail (readClients,
		 * shared with the Devices card's readings since 1.124.0). */
		clients, _, err := readClients(r.Context(), leaseFile, acct, logger)
		if err != nil {
			logger.Printf("clients: %v", err)
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": err.Error()})
			return
		}
		out := map[string]any{"clients": withDevices(clients, ident)}
		/* Since when the counters count (1.206.0): a reload of the table
		 * starts them again, and the panel's data use per month must tell
		 * a fresh start from a quiet device. */
		if acct != nil {
			if since := acct.countingSince(); !since.IsZero() {
				out["counted_since"] = since.Unix()
			}
		}
		writeJSON(w, http.StatusOK, out)
	})

	/* Which devices asked for an address since a moment (1.197.0, decision
	 * 392): "Listen for a restart" -- a plug switched off and on asks
	 * again, and is found by that. panel-dhcp-device's records, by when
	 * they were written; newest first. */
	mux.HandleFunc("GET /asked", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		since, err := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
		if err != nil || since <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "since: a time in Unix seconds"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"asked": askedSince(ident, time.Unix(since, 0))})
	})

	/* The Devices card (1.124.0; pulse.go): the last hour of the line and
	 * of each device, and the devices as the last reading found them. In
	 * memory -- nothing is run to answer it. */
	mux.HandleFunc("GET /pulse", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		if pl == nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": "not sampling"})
			return
		}
		writeJSON(w, http.StatusOK, pl.view())
	})

	/* The connections (1.156.0; flows.go): each between the house and
	 * the internet, named where a device asked. */
	if fw != nil {
		mux.HandleFunc("GET /flows", handleFlows(fw, pl))
		mux.HandleFunc("GET /names", handleNames(fw))
	}

	return mux
}

// leaseNames reads dnsmasq's lease file and returns MAC -> hostname for
// every lease that carries a name.
//
// Read on each request rather than cached: the file is small (one line per
// current lease), it is rewritten whenever a lease changes, and a cached
// copy would show a device's old name after it renewed with a new one.
// If this ever shows up in a profile, cache it against the file's mtime
// rather than on a timer -- dnsmasq rewrites the whole file, so mtime is
// an honest signal here.
//
// A missing file is not an error worth distinguishing from an empty one:
// no dnsmasq, dnsmasq not yet asked for a lease, and dnsmasq configured to
// write elsewhere all mean the same thing to a caller -- no names
// available.
func leaseNames(path string) (map[string]string, error) {
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	names := make(map[string]string)
	for mac, l := range dnsmasqleases.ByMAC(dnsmasqleases.Parse(string(b))) {
		if l.Hostname != "" {
			names[mac] = l.Hostname
		}
	}
	return names, nil
}

/* --- per-device traffic accounting --------------------------------------
 *
 * nftables counts; this keeps the counters in step with the device list and
 * reads them back. Only runs when -accounting is given.
 *
 * The ruleset is reinstalled whenever the set of LAN addresses changes,
 * which resets every counter -- there is no way to add a counter to a live
 * table without rewriting it, and nftables has no "keep the old values"
 * mode. That is why nftacct.Report carries Since, and why the reconcile
 * below compares against the last rendered ruleset rather than reinstalling
 * on a timer: a reload on every poll would keep every figure near zero for
 * ever.
 */

type accountant struct {
	mu       sync.Mutex
	lastNFT  string    // the ruleset last successfully installed
	since    time.Time // when that happened
	disabled bool      // set after a failure, so it is tried once and not every poll
	logger   *log.Logger
}

// reconcile installs an accounting ruleset for exactly these addresses, if
// that is not already what is installed.
func (a *accountant) reconcile(ctx context.Context, addrs []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.disabled {
		return
	}

	now := time.Now().UTC()
	want, err := nftacct.Render(addrs, now)
	if err != nil {
		// A bad address means a bug upstream in this daemon, not a
		// transient condition, so this is worth saying loudly once.
		a.logger.Printf("accounting: refusing to install: %v", err)
		a.disabled = true
		return
	}

	/* Compared with the timestamp line removed. Render stamps the ruleset
	 * with the current time for whoever reads it with `nft list ruleset`,
	 * and comparing that would make every ruleset differ from the last --
	 * reinstalling on every poll and zeroing the counters each time. The
	 * addresses are what decides whether a reload is needed. */
	if stripTimestamp(want) == stripTimestamp(a.lastNFT) {
		return
	}

	cmd := exec.CommandContext(ctx, "nft", "-f", "-")
	cmd.Stdin = strings.NewReader(want)
	if out, err := cmd.CombinedOutput(); err != nil {
		a.logger.Printf("accounting: nft -f failed, not retrying: %v: %s", err, strings.TrimSpace(string(out)))
		a.disabled = true
		return
	}

	a.lastNFT, a.since = want, now
	a.logger.Printf("accounting: counting %d address(es)", len(addrs))
}

// countingSince is when the counters installed now started; zero when none count.
func (a *accountant) countingSince() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.disabled {
		return time.Time{}
	}
	return a.since
}

// running is whether accounting is counting: installed, not given up on.
func (a *accountant) running() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.disabled && !a.since.IsZero()
}

// read returns the current counters, keyed by address.
func (a *accountant) read(ctx context.Context, addrs []string) (in, out map[string]uint64) {
	a.mu.Lock()
	disabled, since := a.disabled, a.since
	a.mu.Unlock()
	if disabled || since.IsZero() {
		return nil, nil
	}

	cmd := exec.CommandContext(ctx, "nft", "-j", "list", "counters", "table", "inet", nftacct.TableName)
	raw, err := cmd.Output()
	if err != nil {
		// Not fatal and not disabling: the table can be missing for a
		// moment during a reload, and the next poll will find it.
		return nil, nil
	}
	rep, err := nftacct.Parse(string(raw), addrs, since)
	if err != nil {
		a.logger.Printf("accounting: %v", err)
		return nil, nil
	}

	in, out = map[string]uint64{}, map[string]uint64{}
	for _, d := range rep.Devices {
		in[d.Address], out[d.Address] = d.BytesIn, d.BytesOut
	}
	return in, out
}

// stripTimestamp removes the generated-at comment so two rulesets covering
// the same addresses compare equal.
func stripTimestamp(s string) string {
	var b strings.Builder
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "# generated by the panel,") {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// lanAddresses returns every address the clients list answers on, which is
// what accounting counts.
func lanAddresses(clients []linuxnetinfo.Client) []string {
	var out []string
	for _, c := range clients {
		for _, a := range c.Addresses {
			out = append(out, a.Addr)
		}
	}
	return out
}

/* validIfaceName is deliberately strict. The name goes into a /sys path,
 * so anything that could climb out of it -- a slash, a dot-dot, a NUL --
 * must not get through. Linux permits up to IFNAMSIZ-1 = 15 characters;
 * VLAN and WireGuard names use dots and dashes, which is why those are
 * allowed and nothing else is.
 */
func validIfaceName(s string) bool {
	if len(s) == 0 || len(s) > 15 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '-', c == '_', c == '@':
		default:
			return false
		}
	}
	// A name that is only dots would still pass the character test and is
	// not a name.
	return strings.Trim(s, ".") != ""
}

// ifaceCounters reads one interface's byte counters from sysfs.
func ifaceCounters(iface string) (uint64, uint64, error) {
	base := "/sys/class/net/" + iface + "/statistics/"
	in, err := readCounter(base + "rx_bytes")
	if err != nil {
		return 0, 0, err
	}
	out, err := readCounter(base + "tx_bytes")
	if err != nil {
		return 0, 0, err
	}
	return in, out, nil
}

func readCounter(path string) (uint64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, fmt.Errorf("%s is not reporting counters", filepath.Base(filepath.Dir(filepath.Dir(path))))
	}
	return strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
}

/* isRefused distinguishes "nothing there" from "there, but closed".
 *
 * ECONNREFUSED means a host processed the packet and said no, which proves
 * the route works and the machine exists -- the thing the probe is actually
 * asking. A timeout or an unreachable network means the opposite. Reporting
 * both as failure would mark a working connection as down on any gateway
 * that does not run the service being probed.
 */
func isRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED)
}

/* clientView is a device on the LAN with what the panel can tell about it
 * (internal/devid): its maker, and a guess at what it is. */
type clientView struct {
	linuxnetinfo.Client
	Device *devid.Identity `json:"device,omitempty"`
}

func withDevices(clients []linuxnetinfo.Client, ident *devid.Identifier) []clientView {
	out := make([]clientView, 0, len(clients))
	for _, c := range clients {
		v := clientView{Client: c}
		if ident != nil && c.MAC != "" {
			if d := ident.Identify(c.MAC, c.Name); !d.Empty() {
				v.Device = &d
			}
		}
		out = append(out, v)
	}
	return out
}

/* hostNetworks is where the busiest devices are counted from (1.120.1):
 * the LAN's networks on a router; on a device with no LAN of its own -- a
 * NAS on someone else's network -- the network it is on. Never a tunnel's,
 * nor the kernel's own interfaces. scope says which, for the page's words. */
func hostNetworks(facts []linuxnetinfo.Fact) ([]*net.IPNet, string) {
	pick := func(roles ...linuxnetinfo.Role) []*net.IPNet {
		var out []*net.IPNet
		for _, f := range facts {
			for _, r := range roles {
				if f.Role != r || f.Network == "" {
					continue
				}
				if _, n, err := net.ParseCIDR(f.Network); err == nil {
					out = append(out, n)
				}
			}
		}
		return out
	}
	if lan := pick(linuxnetinfo.Lan); len(lan) > 0 {
		return lan, "lan"
	}
	return pick(linuxnetinfo.Wan), "network"
}

// ownAddresses are this machine's own: its connections are not a device's.
func ownAddresses() []net.IP {
	var out []net.IP
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			out = append(out, n.IP)
		}
	}
	return out
}

// asked is a device that asked for an address, and what it said.
type asked struct {
	MAC      string          `json:"mac"`
	When     int64           `json:"when"`
	Hostname string          `json:"hostname,omitempty"`
	Device   *devid.Identity `json:"device,omitempty"`
}

// askedSince is every device whose request was recorded at or after t, newest first, at most 20.
func askedSince(ident *devid.Identifier, t time.Time) []asked {
	out := []asked{}
	if ident == nil {
		return out
	}
	entries, err := os.ReadDir(ident.SeenDir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		mac := strings.ReplaceAll(e.Name(), "-", ":")
		s, err := devid.ReadSeen(ident.SeenDir, mac)
		if err != nil || s.When.Before(t) {
			continue
		}
		a := asked{MAC: mac, When: s.When.Unix(), Hostname: s.Hostname}
		if d := ident.Identify(mac, s.Hostname); !d.Empty() {
			a.Device = &d
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].When > out[j].When })
	if len(out) > 20 {
		out = out[:20]
	}
	return out
}
