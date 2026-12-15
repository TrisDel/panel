// Command panel-mod-sys-linux is the Linux implementation of the
// "sys" module: the machine's own vitals, read from /proc.
//
// Written beside cmd/panel-mod-sys, the OpenBSD implementation that read
// sysctl; that one was removed at 0.98.0 and this is the only sys module.
//
// # WHAT IT SERVES
//
// /health and /overview, and nothing else. The OpenBSD sys module also
// serves /services, /sensors and /patches; none of those have a Linux
// collector yet (systemd's unit state and /sys/class/hwmon are each their
// own piece of work), so this daemon does not claim them. Its manifest
// declares only what is here -- see etc/module-sys.json.
//
// # SANDBOXING
//
// Same as panel-mod-net-linux: internal/sandbox's portable stub reports
// unsupported on Linux and this logs the standard warning. There is no real
// Linux sandbox behind that abstraction yet. This daemon reads /proc and
// nothing else, which is a smaller surface than net's shelling out to ip(8),
// but it is unsandboxed all the same and says so.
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
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"panel/internal/apps"
	"panel/internal/broker/proto"
	"panel/internal/cards"
	"panel/internal/homecards"
	"panel/internal/inherit"
	"panel/internal/linuxsysinfo"
	"panel/internal/sandbox"
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "panel-mod-sys-linux:", err)
		os.Exit(1)
	}
}

// firmwareMemory is -memory.
var firmwareMemory string

func run() error {
	var socketPath, brokerSocket string
	flag.StringVar(&socketPath, "socket", "", "unix socket to listen on")
	// Accepted because panel-masterd passes it to every module it starts,
	// unconditionally. This daemon makes no broker calls -- reading /proc
	// needs no privilege -- but a module that rejects the flag exits on
	// exec and the master crash-loops it, which is how 0.93.0 was found.
	flag.StringVar(&brokerSocket, "broker", "", "broker socket (accepted; not used yet)")
	/* The memory's kind as the firmware says it, which only root reads:
	 * the master reads it at start and passes it (1.148.0). */
	flag.StringVar(&firmwareMemory, "memory", "", "the memory's kind, as the firmware's tables say it")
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
	logger := log.New(os.Stderr, "sys: ", log.LstdFlags|log.Lmsgprefix)
	logger.Printf("timezone: %s", sandbox.PreloadTimezone())
	if !sandbox.Supported() {
		logger.Printf("WARNING: the sandbox (Landlock) is unavailable on this machine; running unsandboxed")
	}

	/* The listener comes from the master when there is one. Creating its
	 * own would delete the socket the master had already chowned to the
	 * panel group, leaving it owned by this process instead and locking
	 * panel-api out -- see 0.94.1, where exactly that shipped. */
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
		// The umask rather than a chmod afterwards: between Listen and
		// Chmod the socket would be briefly world-writable.
		old := syscall.Umask(0o177)
		got, err := net.Listen("unix", socketPath)
		syscall.Umask(old)
		if err != nil {
			return fmt.Errorf("listen on %s: %w", socketPath, err)
		}
		defer os.Remove(socketPath)
		ln = got
	}

	/* After everything is open, which is the discipline unveil always
	 * asked for -- applying it before the listener exists costs the
	 * daemon its own socket. */
	applySandbox(logger, socketPath)

	sampler := linuxsysinfo.NewSampler()
	/* Primed once at startup, and again on a ticker.
	 *
	 * A CPU percentage needs two readings of a cumulative counter, so the
	 * first request after start would otherwise get "no previous sample
	 * yet" and the System card would show nothing until somebody reloaded.
	 * The ticker keeps a recent baseline so the figure is the last few
	 * seconds rather than the whole time since the last page view -- an
	 * average over an hour is not what "processor load" means on a
	 * dashboard. */
	sampler.Full()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				sampler.Full()
			}
		}
	}()

	srv := &http.Server{
		Handler:      routes(sampler, logger),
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

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// actorOf builds the caller's identity from the headers panel-api attaches
// to every proxied request. Unused so far -- this daemon makes no broker
// calls -- but every module main is required to have it
// (internal/broker/server/actor_remote_test.go) precisely so a module that
// starts making them later cannot forget to carry RemoteAddr and silently
// break lockout prediction, which is what shipped in 0.33.1.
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

func routes(sampler *linuxsysinfo.Sampler, logger *log.Logger) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": version})
	})

	mux.HandleFunc("GET /overview", func(w http.ResponseWriter, r *http.Request) {
		rep := sampler.Full()
		rep.Hardware = sampler.Hardware(firmwareMemory)
		writeJSON(w, http.StatusOK, rep)
	})

	/* What is using the machine, by app and service (1.121.0): the
	 * Status page asks with its own refresh; the processor time is what
	 * was used since the last time anybody asked. */
	procs := &linuxsysinfo.Procs{NCPU: runtime.NumCPU(), Name: unitName, User: userNames()}
	mux.HandleFunc("GET /processes", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"groups": procs.Read(), "processors": runtime.NumCPU()})
	})

	/* Home's card (1.99.0; internal/homecards): the processor, memory, the
	 * fullest disk and the uptime, in the card's own shape. */
	mux.HandleFunc("GET /cards", func(w http.ResponseWriter, r *http.Request) {
		out := cards.Reply{Cards: map[string]cards.Card{}}
		if homecards.Wants(r, "status") {
			out.Cards["status"] = homecards.Status(sampler.Full())
		}
		writeJSON(w, http.StatusOK, out)
	})

	return mux
}

/* applySandbox restricts this daemon to what it reads.
 *
 * The sys module is the simplest case in the tree: it parses /proc and
 * /sys and answers questions. It executes nothing, signals nothing and
 * writes nothing of its own -- so it drops **every** capability.
 *
 * That is the strongest result available here and worth stating plainly:
 * a compromised sys module -- in its own account, _panel-sys, since
 * 1.147.0 -- can read kernel state anybody could read and do nothing else
 * at all.
 */
func applySandbox(logger *log.Logger, socketPath string) {
	for _, p := range []struct{ path, perms string }{
		{"/proc", "r"},
		{"/sys", "r"},
		// The accounts' names, for whose each process is (1.121.0).
		{"/etc/passwd", "r"},
		/* The system's name, for the Machine card (1.148.0): never
		 * unveiled, so every machine was "Linux" there. */
		{"/etc/os-release", "r"},
		{"/usr/lib/os-release", "r"},
		// Its own socket, taken from the path it was given rather than
		// assumed -- the smoke test runs the stack from a temporary tree.
		{filepath.Dir(socketPath), "rwc"},
	} {
		if err := sandbox.Unveil(p.path, p.perms); err != nil {
			logger.Printf("WARNING: sandbox %s: %v", p.path, err)
		}
	}
	if err := sandbox.UnveilBlock(); err != nil {
		/* Not fatal: a daemon that refuses to start over a sandbox takes
		 * the System page down for a measure meant to be defence in
		 * depth. Loud, and carries on. */
		logger.Printf("WARNING: could not apply the sandbox: %v", err)
		return
	}
	// Nothing. This daemon needs no capability whatsoever.
	if err := sandbox.DropTo(); err != nil {
		logger.Printf("WARNING: could not drop capabilities: %v", err)
	}
	logger.Printf("sandbox: %s", sandbox.Applied())
}

// unitName is an app's name for its unit: Jellyfin for panel-jellyfin.service.
func unitName(unit string) string {
	id, ok := strings.CutPrefix(strings.TrimSuffix(unit, ".service"), "panel-")
	if !ok {
		return ""
	}
	if a, ok := apps.Get(id); ok {
		return a.Name
	}
	return ""
}

/* userNames are the accounts' names from /etc/passwd, read again at most
 * once a minute: an app's account is made when it is installed. */
func userNames() func(uid uint32) string {
	var mu sync.Mutex
	var names map[uint32]string
	var at time.Time
	return func(uid uint32) string {
		mu.Lock()
		defer mu.Unlock()
		if names == nil || time.Since(at) > time.Minute {
			names, at = map[uint32]string{}, time.Now()
			b, _ := os.ReadFile("/etc/passwd")
			for _, line := range strings.Split(string(b), "\n") {
				f := strings.Split(line, ":")
				if len(f) > 2 {
					if n, err := strconv.ParseUint(f[2], 10, 32); err == nil {
						names[uint32(n)] = f[0]
					}
				}
			}
		}
		if n, ok := names[uid]; ok {
			return n
		}
		return strconv.FormatUint(uint64(uid), 10)
	}
}
