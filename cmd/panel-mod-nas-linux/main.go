// Command panel-mod-nas-linux is the NAS module (1.115.0;
// design/appliances.md, "NAS, first part"): the disks plugged into the
// machine, formatted, mounted at /srv/<name> and ejected; the apps' data
// moves onto them from the Apps page.
//
// It holds nothing and runs nothing. The disks are read by the broker and
// formatted and mounted by the installer; every read and action is a
// broker verb (nas.*). So this daemon drops every capability and sees no
// file but its own socket.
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
	"strings"
	"syscall"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	"panel/internal/cards"
	"panel/internal/homecards"
	"panel/internal/inherit"
	"panel/internal/nas"
	"panel/internal/rbac"
	"panel/internal/sandbox"
)

var version = "dev"

const (
	permRead   = "nas.access"
	permManage = "nas.manage"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "panel-mod-nas-linux:", err)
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
	logger := log.New(os.Stderr, "nas: ", log.LstdFlags|log.Lmsgprefix)
	logger.Printf("timezone: %s", sandbox.PreloadTimezone())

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
		os.Remove(socketPath)
		old := syscall.Umask(0o177)
		got, err := net.Listen("unix", socketPath)
		syscall.Umask(old)
		if err != nil {
			return fmt.Errorf("listen on %s: %w", socketPath, err)
		}
		defer os.Remove(socketPath)
		ln = got
	}
	applySandbox(logger, socketPath)

	var brk *broker.Client
	if brokerSocket != "" {
		brk = broker.NewClient(brokerSocket, 60*time.Second)
		defer brk.Close()
	} else {
		logger.Printf("no -broker: this module can do nothing without it")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{
		Handler:      routes(logger, brk),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 30 * time.Second,
		ErrorLog:     logger,
	}
	logger.Printf("listening on %s", socketPath)
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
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

func routes(logger *log.Logger, brk *broker.Client) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": version})
	})

	// The page's read: the disks, the panel's mounts, the job, and what this account may do.
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		if brk == nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": "the privileged helper is not running"})
			return
		}
		var out map[string]any
		if err := brk.Call(r.Context(), "nas.state", map[string]any{}, actorOf(r), &out); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": err.Error()})
			return
		}
		out["can_manage"] = allowed(r, permManage)
		writeJSON(w, http.StatusOK, out)
	})

	/* Who is using the shares now (1.168.0, decision 291), for the page's
	 * Shares: by account and machine. Not read is nobody. */
	mux.HandleFunc("GET /sessions", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		out := map[string]any{"sessions": []nas.Session{}}
		if brk != nil {
			var who struct {
				Sessions []nas.Session `json:"sessions"`
			}
			// The broker's answer is a list, empty when nobody is on.
			if brk.Call(r.Context(), "nas.sessions", map[string]any{}, actorOf(r), &who) == nil {
				out["sessions"] = who.Sessions
			}
		}
		writeJSON(w, http.StatusOK, out)
	})

	forward := func(perm, verb string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !allowed(r, perm) {
				deny(w, perm)
				return
			}
			if brk == nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]any{
					"error": map[string]string{"code": "no_broker", "message": "The privileged helper is not running."}})
				return
			}
			var args json.RawMessage
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&args); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"error": map[string]string{"code": "bad_request", "message": "Expected a JSON object."}})
				return
			}
			var out map[string]any
			if err := brk.Call(r.Context(), verb, args, actorOf(r), &out); err != nil {
				logger.Printf("%s: %v", verb, err)
				writeJSON(w, http.StatusOK, map[string]any{"ok": false, "problem": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, out)
		}
	}
	mux.HandleFunc("POST /format", forward(permManage, "nas.format"))
	mux.HandleFunc("POST /mount", forward(permManage, "nas.mount"))
	mux.HandleFunc("POST /eject", forward(permManage, "nas.eject"))
	mux.HandleFunc("POST /share", forward(permManage, "nas.share.set"))
	mux.HandleFunc("POST /share/remove", forward(permManage, "nas.share.remove"))
	// Mirrors (1.119.0).
	mux.HandleFunc("POST /mirror", forward(permManage, "nas.mirror"))
	mux.HandleFunc("POST /replace", forward(permManage, "nas.replace"))
	mux.HandleFunc("POST /unmirror", forward(permManage, "nas.unmirror"))
	mux.HandleFunc("POST /unhold", forward(permManage, "nas.unhold"))
	mux.HandleFunc("POST /tryagain", forward(permManage, "nas.tryagain"))
	// Earlier versions (1.191.0, decision 380): a snapshot browsed, and something restored from it.
	mux.HandleFunc("POST /snapshots/browse", forward(permManage, "nas.snapshots.browse"))
	mux.HandleFunc("POST /snapshots/restore", forward(permManage, "nas.snapshots.restore"))
	// A folder listed, to choose one to share (1.215.0).
	mux.HandleFunc("POST /folders/browse", forward(permManage, "nas.folders.browse"))

	/* Home's Disks card (1.119.0; decision 113): a mirror missing a disk,
	 * a disk not plugged in, damage, errors -- or all well. And its Shares
	 * card (1.167.0, decision 288): who is using the shares now. */
	mux.HandleFunc("GET /cards", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		out := cards.Reply{Cards: map[string]cards.Card{}}
		disks, shares := homecards.Wants(r, "disks"), homecards.Wants(r, "shares")
		if !disks && !shares {
			writeJSON(w, http.StatusOK, out)
			return
		}
		var st struct {
			Mounts []struct {
				Name    string `json:"name"`
				Mounted bool   `json:"mounted"`
				Mirror  bool   `json:"mirror"`
				Missing int    `json:"missing"`
				Op      string `json:"op"`
				Copied  int    `json:"copied"`
				Errors  int64  `json:"errors"`
				Bytes   int64  `json:"bytes"`
				Free    int64  `json:"free"`
				Scrub   *struct {
					Uncorrectable int64 `json:"uncorrectable"`
				} `json:"scrub"`
			} `json:"mounts"`
			Shares []json.RawMessage `json:"shares"`
		}
		if brk == nil || brk.Call(r.Context(), "nas.state", map[string]any{}, actorOf(r), &st) != nil {
			if disks {
				out.Cards["disks"] = cards.Card{Type: cards.TypeStatus, Level: cards.LevelWarn, Msg: "the disks are not reporting",
					Status: &cards.Status{Text: "The disks are not reporting"}}
			}
			if shares {
				out.Cards["shares"] = cards.Card{Type: cards.TypeList, Level: cards.LevelWarn, Msg: "the shares are not reporting",
					List: &cards.List{Rows: []cards.Row{}, Empty: "The shares are not reporting"}}
			}
			writeJSON(w, http.StatusOK, out)
			return
		}
		if disks {
			ds := []homecards.NASDisk{}
			for _, x := range st.Mounts {
				d := homecards.NASDisk{Name: x.Name, Mounted: x.Mounted, Mirror: x.Mirror, Missing: x.Missing, Op: x.Op,
					Copied: x.Copied, Errors: x.Errors, Bytes: x.Bytes, Free: x.Free}
				if x.Scrub != nil {
					d.Damaged = x.Scrub.Uncorrectable
				}
				ds = append(ds, d)
			}
			out.Cards["disks"] = homecards.Disks(ds)
		}
		if shares {
			var who struct {
				Sessions []nas.Session `json:"sessions"`
			}
			// Not read: nobody said, rather than the card refused.
			brk.Call(r.Context(), "nas.sessions", map[string]any{}, actorOf(r), &who)
			out.Cards["shares"] = homecards.Shares(len(st.Shares), who.Sessions)
		}
		writeJSON(w, http.StatusOK, out)
	})
	return mux
}

/* applySandbox: its own socket's directory and its own /proc, nothing
 * else, and no capabilities. Everything it does is a broker verb. */
func applySandbox(logger *log.Logger, socketPath string) {
	for _, p := range []struct{ path, perms string }{
		{filepath.Dir(socketPath), "rwc"},
		{"/run/panel", "rwc"},
		{"/proc/self", "r"},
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
