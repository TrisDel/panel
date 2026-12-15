// Command panel-mod-fw-linux is the firewall module: the nftables ruleset
// this machine is running, and the means to change it.
//
// # THE FIRST MODULE THAT WRITES
//
// net and sys read -- /proc, ip(8)'s JSON, the neighbour table -- and need
// no privilege for any of it. This one changes the packet filter, so every
// mutating path goes through the broker rather than shelling out to nft
// here: the broker is the only tier that runs as root, it audits every
// call, and it owns the commit-confirm timer that undoes a ruleset nobody
// confirms. A module that ran `nft -f` itself would be duplicating all
// three and getting the third one wrong.
//
// So the split is: reads answered here, writes forwarded. The verbs are in
// internal/broker/server/firewall_verbs.go.
//
// # WHY THE CONFIRM WINDOW MATTERS HERE MORE THAN ANYWHERE
//
// A firewall is the one subject whose failure mode is losing the panel
// itself. Commit a rule that drops the port you are connected on and there
// is no second request to fix it with. Hence commit-confirm: the ruleset
// goes in, a timer starts, and unless a caller confirms -- which requires
// the panel still being reachable -- the previous ruleset comes back.
// Nothing here should offer a way to skip that.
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
	"strings"
	"syscall"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	"panel/internal/inherit"
	"panel/internal/linuxnetinfo"
	"panel/internal/rbac"
	"panel/internal/sandbox"
)

var version = "dev"

// The permissions this module declares. Reading which rules exist and
// changing them are different things: somebody who should see whether a
// port is open is not necessarily somebody who should close it.
const (
	permRead  = "fw.access"
	permWrite = "fw.ruleset.write"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "panel-mod-fw-linux:", err)
		os.Exit(1)
	}
}

func run() error {
	var socketPath, brokerSocket string
	flag.StringVar(&socketPath, "socket", "", "unix socket to listen on")
	flag.StringVar(&brokerSocket, "broker", "", "broker socket")
	flag.Parse()
	if socketPath == "" {
		return errors.New("-socket is required")
	}
	// Unlike net and sys, this module cannot do its job without the
	// broker: every write goes through it. Saying so at startup is better
	// than every mutating request failing later with something vaguer.
	if brokerSocket == "" {
		return errors.New("-broker is required: this module makes no changes itself")
	}

	/* Prefixed, like the broker's.
	 *
	 * Every daemon's stderr lands in one file, so an unprefixed line
	 * is a line nobody can attribute. It did not matter while modules
	 * only logged their own startup; it does now that six of them each
	 * report what their sandbox applied, and eight near-identical
	 * lines in a row say nothing about which daemon is which. */
	logger := log.New(os.Stderr, "fw: ", log.LstdFlags|log.Lmsgprefix)
	logger.Printf("timezone: %s", sandbox.PreloadTimezone())
	if !sandbox.Supported() {
		logger.Printf("WARNING: the sandbox (Landlock) is unavailable on this machine; running unsandboxed")
	}

	/* The listener comes from the master when there is one. Creating its
	 * own would delete the socket the master had already chowned to the
	 * panel group, leaving panel-api unable to reach it -- 0.94.1. */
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
		old := syscall.Umask(0o177)
		got, err := net.Listen("unix", socketPath)
		syscall.Umask(old)
		if err != nil {
			return fmt.Errorf("listen on %s: %w", socketPath, err)
		}
		defer os.Remove(socketPath)
		ln = got
	}

	/* After everything is open. */
	applySandbox(logger, socketPath)

	brk := broker.NewClient(brokerSocket, 30*time.Second)
	defer brk.Close()

	srv := &http.Server{
		Handler:      routes(brk, logger),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		ErrorLog:     logger,
	}
	logger.Printf("listening on %s", socketPath)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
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

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// actorOf builds the caller's identity from the headers panel-api attaches.
//
// RemoteAddr is the part that matters and the reason this is required of
// every module: the commit path predicts whether a candidate ruleset would
// still admit *this* caller, and an actor without an address makes that
// prediction answer "cannot tell" -- which is treated as permissible. A
// module that forgot to carry it would silently turn the lockout check off,
// which is what shipped in 0.33.1.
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

// allowed reports whether the caller holds a permission. panel-api has
// already checked `fw.access` before proxying anything here; this is the
// finer split between reading the ruleset and changing it.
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

// call forwards to a broker verb and writes whatever came back.
//
// Broker errors are returned as the response body rather than as an HTTP
// error: "this ruleset would lock you out" and "nft rejected line 4" are
// answers a person needs to read, not failures to swallow. An unreachable
// broker is different and does become an error, because there is nothing to
// report except that the privileged tier is not there.
func call(w http.ResponseWriter, r *http.Request, brk *broker.Client, logger *log.Logger,
	verb string, args any) {
	var out map[string]any
	err := brk.Call(r.Context(), verb, args, actorOf(r), &out)
	if err != nil {
		if broker.IsUnavailable(err) {
			logger.Printf("%s: broker unavailable: %v", verb, err)
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"error": map[string]string{
					"code":    "broker_unavailable",
					"message": "The privileged helper is not running.",
				},
			})
			return
		}
		// A verb that refused, with its reason. Status 200: the request was
		// understood and answered, and the answer was no.
		writeJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func routes(brk *broker.Client, logger *log.Logger) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": version})
	})

	/* What the kernel is actually running, and what is waiting to be
	 * confirmed. Both reads, both needed to draw the page: a countdown
	 * cannot be shown without the second. */
	mux.HandleFunc("GET /overview", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		/* The loaded ruleset, and nothing else.
		 *
		 * This used to fetch the pending commit alongside it, for a card on
		 * the firewall page that showed the countdown. That card is gone --
		 * the shell's band shows it on every page and polls /pending
		 * itself -- so fetching it here was a second broker round trip
		 * every five seconds for a field nothing read. */
		actor := actorOf(r)

		var live, model, hits map[string]any
		if err := brk.Call(r.Context(), "fw.ruleset.live", map[string]any{}, actor, &live); err != nil {
			live = map[string]any{"unavailable": err.Error()}
		}
		/* The model as well as the kernel's view. The page lists rules from
		 * the model -- an action, a port, the note somebody left -- and
		 * uses the live read only to say what is actually loaded. Fetched
		 * separately so a page still gets its rules when one of the two
		 * fails. */
		if err := brk.Call(r.Context(), "fw.ruleset.model", map[string]any{}, actor, &model); err != nil {
			model = map[string]any{}
		}

		/* Hit counts, keyed by rule id. A third call, and worth it: the
		 * page's Hits column is the only thing on it that changes second
		 * to second, and folding it into the model read would mean
		 * re-reading rules that change once a week to get counters that
		 * change constantly. */
		if err := brk.Call(r.Context(), "fw.ruleset.hits", map[string]any{}, actor, &hits); err != nil {
			hits = map[string]any{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"live":  live["ruleset"],
			"model": model["model"],
			// "host" on a device that is not a router (1.96.0), with the
			// automatic rules to show beside the person's own.
			"mode":      model["mode"],
			"automatic": model["automatic"],
			"hits":      hits["hits"],
			// Which table is the firewall's own, so the page can show its
			// rules rather than everything the kernel happens to be
			// running -- the net module's accounting table is loaded too.
			"managed_table": live["managed_table"],
			// Carried through rather than folded into "live": a machine with
			// no nft binary and a machine with an empty ruleset are
			// different situations and the page should be able to say which.
			"unavailable": live["unavailable"],
		})
	})

	/* The interfaces a rule can name.
	 *
	 * The editor offers these rather than a text box, which is a rule with
	 * a check of its own (scripts/field-choices-check.mjs) and a real
	 * reason: nftables matches iifname by string, so a typo produces a
	 * rule that matches nothing in a ruleset that loaded cleanly and
	 * reported no error. On a drop rule that is a hole somebody believes
	 * is closed, with nothing anywhere saying otherwise.
	 *
	 * Read here rather than asked of the net module: ctx.api is scoped to
	 * one module, and a page reaching across into another's endpoints is
	 * the wrong shape -- modules do not call each other. This daemon runs
	 * as root and linuxnetinfo is a library, so it can simply look.
	 */
	mux.HandleFunc("GET /interfaces", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}

		out, err := runIP(r.Context(), "-d", "-j", "addr", "show")
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"unavailable": err.Error()})
			return
		}
		list, err := linuxnetinfo.ParseAddrShow(out)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"unavailable": err.Error()})
			return
		}
		if routeOut, rerr := runIP(r.Context(), "-j", "route", "show", "default"); rerr == nil {
			linuxnetinfo.MarkEgress(list, linuxnetinfo.DefaultRouteInterface(routeOut))
		}

		/* The role alongside the name, so the editor can say "eth0 -- the
		 * uplink" rather than making somebody remember which is which.
		 * That is the difference between a picker that prevents mistakes
		 * and one that merely prevents typos. */
		facts := linuxnetinfo.Infer(list)
		role := make(map[string]string, len(facts))
		for _, f := range facts {
			role[f.Interface] = string(f.Role)
		}

		type iface struct {
			Name string `json:"name"`
			Role string `json:"role"`
			Up   bool   `json:"up"`
		}
		ifaces := make([]iface, 0, len(list))
		for _, i := range list {
			// Kernel-own interfaces are not things a rule is written
			// about, the same reason the Network page hides them.
			if role[i.Name] == "internal" {
				continue
			}
			ifaces = append(ifaces, iface{Name: i.Name, Role: role[i.Name], Up: i.Active()})
		}
		writeJSON(w, http.StatusOK, map[string]any{"interfaces": ifaces})
	})

	/* Connections moved to the network module at 1.93.1: every device has
	 * a Network page, and not every device will have a Firewall page
	 * (design/appliances.md, decision 9). */

	/* Connection sharing: read by the Network page, which is where a
	 * person thinks about which interface faces which way. Served by this
	 * module rather than net because it is a firewall rule underneath,
	 * and two modules writing the same ruleset is how they end up
	 * disagreeing about it. */
	mux.HandleFunc("GET /sharing", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		call(w, r, brk, logger, "fw.sharing.get", map[string]any{})
	})

	mux.HandleFunc("POST /sharing", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "fw.sharing.set")
	})

	/* Just the pending commit, which is what the shell's confirm/rollback
	 * band polls across every module (PENDING_SUBJECTS in web/app.js). The
	 * overview above carries the same thing, but the band runs on every
	 * page and should not drag a full ruleset read with it five times a
	 * minute. */
	mux.HandleFunc("GET /pending", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		call(w, r, brk, logger, "fw.ruleset.pending", map[string]any{})
	})

	/* The model a fresh machine should start from. A read, so anybody who
	 * can see the firewall can see what the default would be -- which is
	 * useful precisely when the current ruleset is the thing you are
	 * worried about. */
	mux.HandleFunc("GET /default", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		call(w, r, brk, logger, "fw.ruleset.default", map[string]any{})
	})

	/* Render and check: both dry runs, and both still writes in the sense
	 * that matters -- they are how a person finds out whether a change is
	 * safe before making it, so they need the write permission. Somebody
	 * with read-only access has no use for a rendered candidate they
	 * cannot install. */
	mux.HandleFunc("POST /render", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		var model json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&model); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": map[string]string{"code": "bad_request", "message": "Expected a firewall model."},
			})
			return
		}
		call(w, r, brk, logger, "fw.ruleset.render", model)
	})

	mux.HandleFunc("POST /check", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "fw.ruleset.check")
	})

	/* The three that change the machine.
	 *
	 * commit installs provisionally and starts the timer; confirm keeps it;
	 * rollback undoes it now rather than waiting. Nothing here offers a way
	 * to commit without the timer -- the one subject where that shortcut
	 * would cost you the panel is this one. */
	mux.HandleFunc("POST /commit", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "fw.ruleset.commit")
	})

	mux.HandleFunc("POST /confirm", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "fw.ruleset.confirm")
	})

	/* Holding an unconfirmed change longer, for somebody still
	 * checking. The ceiling is enforced in the CommitManager and
	 * anchored to the commit, so this cannot be used to keep a bad
	 * change live indefinitely. */
	mux.HandleFunc("POST /extend", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "fw.ruleset.extend")
	})

	mux.HandleFunc("POST /rollback", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "fw.ruleset.rollback")
	})

	return mux
}

// forward passes the request body straight to a verb.
//
// The body is not inspected here. The broker validates every verb's
// arguments (see Verb.Validate), and a second copy of those rules in this
// process would be a second thing to keep in step -- and the one that ran
// first would be the one that mattered, quietly, whichever was more
// permissive.
func forward(w http.ResponseWriter, r *http.Request, brk *broker.Client,
	logger *log.Logger, verb string) {
	var args json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&args); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": map[string]string{"code": "bad_request", "message": "Expected a JSON object."},
		})
		return
	}
	call(w, r, brk, logger, verb, args)
}

// runIP is the same shell-out linuxnetinfo's callers use elsewhere. Bounded,
// because a hung ip(8) should fail a request rather than hold a connection
// open until the client gives up.
func runIP(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ip", args...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
		}
		return "", err
	}
	return string(out), nil
}

/* applySandbox restricts this daemon to what it reads, and to no
 * capability at all.
 *
 * It runs ip(8) to find which interface is the uplink: `ip -j route show
 * default` and `ip -d -j addr show` are reads the kernel answers anybody.
 * This kept CAP_NET_ADMIN for them until 1.147.0, when it began running as
 * an account of its own (_panel-fw, decision 226) and the claim that the
 * kernel gates them was tried and found untrue. Every write to the ruleset
 * goes through the broker: this daemon has never run nft and cannot.
 *
 * Nothing else is held either -- CAP_DAC_OVERRIDE least of all:
 * /etc/panel/nftables.conf is root-owned, and a firewall module that could
 * read and write it directly would be a way around the commit-confirm path
 * that exists to stop somebody locking themselves out.
 */
func applySandbox(logger *log.Logger, socketPath string) {
	for _, p := range []struct{ path, perms string }{
		// Connection tracking, and the interface state ip(8) reports.
		{"/proc", "r"},
		{"/sys", "r"},
		// ip(8) itself and the libraries it loads.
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
		{filepath.Dir(socketPath), "rwc"},
		{"/run/panel", "rwc"},
	} {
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
