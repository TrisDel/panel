// Command panel-mod-dhcp-linux is the DHCP module: what addresses this
// appliance is handing out, and to whom.
//
// # WHY A SEPARATE MODULE FROM DNS
//
// One dnsmasq serves both, and internal/dnsmasqconf models one file for
// both -- so this daemon and panel-mod-dns-linux read and write the same
// configuration through the same broker verbs. They are separate because a
// module gets one entry in the navigation, and the mockup has DHCP and DNS
// as two pages answering different questions: "who has an address" and
// "what is being resolved".
//
// The configuration still has one owner. Both modules call `dns.conf.*`;
// neither writes the file itself.
//
// # WHAT IT ADDS OVER THE STORED MODEL
//
// The model says what the pools are. This daemon also reads the lease file,
// which is what turns "a pool of 91 addresses" into "27 of 91 in use" --
// the figure somebody actually wants, and the one thing about DHCP that
// cannot be answered from configuration.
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
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	"panel/internal/devid"
	"panel/internal/dnsmasqleases"
	"panel/internal/inherit"
	"panel/internal/rbac"
	"panel/internal/sandbox"
)

var version = "dev"

const (
	permRead  = "dhcp.access"
	permWrite = "dns.conf.write"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "panel-mod-dhcp-linux:", err)
		os.Exit(1)
	}
}

func run() error {
	var socketPath, brokerSocket, leaseFile string
	flag.StringVar(&socketPath, "socket", "", "unix socket to listen on")
	flag.StringVar(&brokerSocket, "broker", "", "broker socket")
	flag.StringVar(&leaseFile, "leases", "/var/lib/misc/dnsmasq.leases",
		"dnsmasq's lease file")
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
	logger := log.New(os.Stderr, "dhcp: ", log.LstdFlags|log.Lmsgprefix)
	logger.Printf("timezone: %s", sandbox.PreloadTimezone())
	if !sandbox.Supported() {
		logger.Printf("WARNING: the sandbox (Landlock) is unavailable on this machine; running unsandboxed")
	}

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

	/* After everything is open. Applying a sandbox before the listener
	 * exists costs the daemon its own socket -- the directory has not
	 * been granted because the socket has not been made. */
	applySandbox(logger, socketPath)

	var brk *broker.Client
	if brokerSocket != "" {
		brk = broker.NewClient(brokerSocket, 30*time.Second)
		defer brk.Close()
	} else {
		logger.Printf("no -broker: the configuration cannot be read or changed")
	}

	srv := &http.Server{
		Handler:      routes(logger, leaseFile, brk, devid.New()),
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

// actorOf carries the caller's identity, RemoteAddr included -- the commit
// path needs it to predict whether a change would strand the caller.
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

/* poolSize counts the addresses between two IPv4 addresses inclusive.
 *
 * "of 91 in the pools" is a figure somebody reads and sanity-checks
 * against the range beside it, so it has to be the arithmetic they would
 * do: .100 to .190 is 91 addresses, not 90.
 *
 * Returns 0 rather than a negative for a reversed or malformed range --
 * dnsmasqconf refuses those, but this reads whatever is stored and a
 * negative size would make the occupancy figure nonsense.
 */
func poolSize(from, to string) int {
	a, b := net.ParseIP(from), net.ParseIP(to)
	if a == nil || b == nil {
		return 0
	}
	a4, b4 := a.To4(), b.To4()
	if a4 == nil || b4 == nil {
		return 0
	}
	n := int(uint32(b4[0])<<24|uint32(b4[1])<<16|uint32(b4[2])<<8|uint32(b4[3])) -
		int(uint32(a4[0])<<24|uint32(a4[1])<<16|uint32(a4[2])<<8|uint32(a4[3])) + 1
	if n < 0 {
		return 0
	}
	return n
}

// inPool reports whether an address falls within a range.
func inPool(addr, from, to string) bool {
	ip, a, b := net.ParseIP(addr), net.ParseIP(from), net.ParseIP(to)
	if ip == nil || a == nil || b == nil {
		return false
	}
	ip4, a4, b4 := ip.To4(), a.To4(), b.To4()
	if ip4 == nil || a4 == nil || b4 == nil {
		return false
	}
	v := func(p net.IP) uint32 {
		return uint32(p[0])<<24 | uint32(p[1])<<16 | uint32(p[2])<<8 | uint32(p[3])
	}
	return v(ip4) >= v(a4) && v(ip4) <= v(b4)
}

func routes(logger *log.Logger, leaseFile string, brk *broker.Client, ident *devid.Identifier) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": version})
	})

	mux.HandleFunc("GET /overview", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		if brk == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"unavailable": "no broker connection"})
			return
		}
		actor := actorOf(r)

		var model map[string]any
		if err := brk.Call(r.Context(), "dns.conf.model", map[string]any{}, actor, &model); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": err.Error()})
			return
		}
		m, _ := model["model"].(map[string]any)
		if m == nil {
			/* Fall back to what the panel would write, as the DNS page
			 * does.
			 *
			 * Without this the page had nothing to edit and its card
			 * silently ignored every click -- the DNS page opened on the
			 * same machine because it falls back to defaults and this one
			 * did not. A page that cannot be opened is worse than one
			 * that opens on a sensible starting point.
			 */
			var def map[string]any
			brk.Call(r.Context(), "dns.conf.default", map[string]any{}, actor, &def)
			m, _ = def["model"].(map[string]any)
		}
		if m == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"unavailable": "the panel has no stored DHCP settings for this machine"})
			return
		}

		from, _ := m["dhcp_from"].(string)
		to, _ := m["dhcp_to"].(string)
		size := poolSize(from, to)

		/* The lease file, which is the only thing here that cannot be
		 * answered from configuration. Read per request: it is small and
		 * changes on every DHCP event, so a cached copy would be wrong
		 * exactly when somebody is watching a device join.
		 *
		 * ByMAC, not the raw list: an IPv6-capable device holds several
		 * leases and counting rows would report more devices than exist.
		 */
		var leases []dnsmasqleases.Lease
		if b, err := os.ReadFile(leaseFile); err == nil {
			for _, l := range dnsmasqleases.ByMAC(dnsmasqleases.Parse(string(b))) {
				leases = append(leases, l)
			}
		}
		sort.SliceStable(leases, func(i, j int) bool {
			return leases[i].Address < leases[j].Address
		})

		inUse := 0
		for _, l := range leases {
			if inPool(l.Address, from, to) {
				inUse++
			}
		}

		/* Leases outside the pool are counted separately rather than
		 * ignored. A device with a static reservation, or one configured
		 * by hand, still holds an address on this network -- and somebody
		 * looking at "27 of 91" wants to know the other four exist rather
		 * than wondering why the client list is longer than the lease
		 * count. */
		outside := len(leases) - inUse

		writeJSON(w, http.StatusOK, map[string]any{
			/* The whole model, as well as the fields the page reads
			 * directly.
			 *
			 * This response flattened the model into individual keys and
			 * never sent the model itself, so the page's `got.model` was
			 * always undefined -- and the editor, which needs a whole
			 * model to open, silently did nothing. Every click on that
			 * card had been dead since the card existed.
			 *
			 * The flattened fields stay: they are what the page displays,
			 * and computing `size` and `in_use` here rather than in a
			 * browser is deliberate. The model is what the editor edits.
			 */
			"model":        m,
			"interface":    m["interface"],
			"from":         from,
			"to":           to,
			"size":         size,
			"in_use":       inUse,
			"outside":      outside,
			"lease_hours":  m["lease_hours"],
			"router":       m["router"],
			"dns_server":   m["dns_server"],
			"reservations": m["static_leases"],
			"leases":       withDevices(leases, ident),
		})
	})

	// Applying a change is the DNS module's path -- one owner for one
	// file. This page renders and commits through the same verbs.
	mux.HandleFunc("POST /render", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "dns.conf.render")
	})

	mux.HandleFunc("POST /apply", func(w http.ResponseWriter, r *http.Request) {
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
		var a struct {
			Body  string          `json:"body"`
			Model json.RawMessage `json:"model"`
			Note  string          `json:"note"`
		}
		if err := json.NewDecoder(r.Body).Decode(&a); err != nil || a.Body == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": map[string]string{"code": "bad_request",
					"message": "Expected a rendered configuration."}})
			return
		}
		actor := actorOf(r)

		var checked map[string]any
		/* The model as well as the body: the broker checks and installs
		 * what the MODEL renders to, never the text (1.92.1). */
		if err := brk.Call(r.Context(), "dns.conf.check",
			map[string]any{"body": a.Body, "model": a.Model}, actor, &checked); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
			return
		}
		if ok, _ := checked["ok"].(bool); !ok {
			out, _ := checked["output"].(string)
			writeJSON(w, http.StatusOK, map[string]any{
				"error": "dnsmasq rejected the configuration: " + out})
			return
		}
		var out map[string]any
		if err := brk.Call(r.Context(), "dns.conf.commit",
			map[string]any{"body": a.Body, "model": a.Model, "note": a.Note},
			actor, &out); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, out)
	})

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
		if err := brk.Call(r.Context(), "dns.conf.pending", map[string]any{}, actorOf(r), &out); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"pending": nil})
			return
		}
		writeJSON(w, http.StatusOK, out)
	})

	/* Confirm and roll back, which the band at the top of every page
	 * posts to.
	 *
	 * These were missing from this module and from two others, while
	 * /pending was present -- so the band appeared, counted down to a
	 * number it could not refresh, and neither button did anything. The
	 * commit had happened; the model is only written on confirm, so the
	 * page went on reporting nothing was configured while the change was
	 * live. Reported after a real VPN commit hung at 7.
	 *
	 * A subject in PENDING_SUBJECTS needs all three, and there is now a
	 * check that says so.
	 */
	mux.HandleFunc("POST /confirm", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "dns.conf.confirm")
	})

	mux.HandleFunc("POST /rollback", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "dns.conf.rollback")
	})

	return mux
}

/* leaseView is a lease with what the panel can tell about the device
 * holding it -- see internal/devid. A separate type rather than a field on
 * dnsmasqleases.Lease, which is a parse of dnsmasq's file and should say
 * only what the file says. */
type leaseView struct {
	dnsmasqleases.Lease
	Device *devid.Identity `json:"device,omitempty"`
}

func withDevices(leases []dnsmasqleases.Lease, ident *devid.Identifier) []leaseView {
	out := make([]leaseView, 0, len(leases))
	for _, l := range leases {
		v := leaseView{Lease: l}
		if ident != nil && l.MAC != "" {
			if d := ident.Identify(l.MAC, l.Hostname); !d.Empty() {
				v.Device = &d
			}
		}
		out = append(out, v)
	}
	return out
}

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

/* applySandbox restricts this daemon to what it reads.
 *
 * Every write goes through the broker -- the DHCP page renders a model and
 * commits it through `dns.conf.*`, and this daemon never touches
 * dnsmasq's settings file itself. What it does on its own is read the lease
 * file, which is how "27 of 91 in use" is answered and the one thing that
 * cannot come from configuration.
 *
 * So it drops **every** capability. A compromised DHCP module can read a
 * lease file and talk to the broker, which will refuse anything its verbs
 * refuse.
 */
func applySandbox(logger *log.Logger, socketPath string) {
	for _, p := range []struct{ path, perms string }{
		// The lease file, and the directory it sits in -- dnsmasq
		// rewrites it by rename, so the file this daemon opened is not
		// always the file that is there a moment later.
		{"/var/lib/misc", "r"},
		{filepath.Dir(socketPath), "rwc"},
		// The broker's socket.
		{"/run/panel", "rwc"},
		// Its own /proc, so the sandbox can confirm itself on every
		// thread (1.92.3). Not /proc: nothing of any other process.
		{"/proc/self", "r"},
	} {
		if err := sandbox.Unveil(p.path, p.perms); err != nil {
			logger.Printf("WARNING: sandbox %s: %v", p.path, err)
		}
	}
	/* The IEEE registry, for a device's maker (1.91.8). Debian's ieee-data;
	 * granted only when installed, so a machine without it logs nothing
	 * and shows no makers rather than a sandbox warning. The records
	 * panel-dhcp-device writes are under /var/lib/misc, granted above. */
	if fi, err := os.Stat(devid.DefaultOUIDir); err == nil && fi.IsDir() {
		if err := sandbox.Unveil(devid.DefaultOUIDir, "r"); err != nil {
			logger.Printf("WARNING: sandbox %s: %v", devid.DefaultOUIDir, err)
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
