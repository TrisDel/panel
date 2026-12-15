// Command panel-mod-apps-linux is the Apps module (1.109.0;
// design/appliances.md, "Apps, from a catalogue"): the catalogue of apps
// the panel can run in containers -- Jellyfin, Syncthing -- the ones
// installed, their add-ons (Jellyfin's connection and what it is playing,
// Syncthing's password), and Home's Now playing card. It was the Media
// module, for Jellyfin alone, at 1.108.0.
//
// It holds nothing and runs nothing. The apps run in their own
// containers, set up by the installer; what the panel keeps of them is the
// broker's, and every read and action is a broker verb (apps.*). So this
// daemon drops every capability and sees no file but its own socket.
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
	"panel/internal/jellyfin"
	"panel/internal/rbac"
	"panel/internal/sandbox"
)

var version = "dev"

const (
	permRead    = "apps.access"
	permControl = "apps.control"
	permManage  = "apps.manage"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "panel-mod-apps-linux:", err)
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
	logger := log.New(os.Stderr, "apps: ", log.LstdFlags|log.Lmsgprefix)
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
		WriteTimeout: 90 * time.Second, // connecting signs in to Jellyfin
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

	/* The page's read: the catalogue, the apps installed and how they
	 * are, the disks for a folder, the job running, and what this account
	 * may do. */
	mux.HandleFunc("GET /catalogue", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		if brk == nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": "the privileged helper is not running"})
			return
		}
		var out map[string]any
		if err := brk.Call(r.Context(), "apps.catalogue", map[string]any{}, actorOf(r), &out); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": err.Error()})
			return
		}
		out["can_manage"] = allowed(r, permManage)
		out["can_control"] = allowed(r, permControl)
		writeJSON(w, http.StatusOK, out)
	})

	mux.HandleFunc("GET /sessions", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		if brk == nil {
			writeJSON(w, http.StatusOK, map[string]any{"problem": "the privileged helper is not running"})
			return
		}
		var out map[string]any
		if err := brk.Call(r.Context(), "apps.jellyfin.sessions", map[string]any{}, actorOf(r), &out); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"problem": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, out)
	})

	/* Home's card: what is playing, with pause, resume and stop for those
	 * who may (internal/homecards). */
	mux.HandleFunc("GET /cards", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		out := cards.Reply{Cards: map[string]cards.Card{}}
		if homecards.Wants(r, "nowplaying") {
			if brk == nil {
				out.Cards["nowplaying"] = homecards.NowPlaying(nil, true, "the privileged helper is not running")
			} else {
				var got struct {
					Connected bool               `json:"connected"`
					Sessions  []jellyfin.Session `json:"sessions"`
					Problem   string             `json:"problem"`
				}
				if err := brk.Call(r.Context(), "apps.jellyfin.sessions", map[string]any{}, actorOf(r), &got); err != nil {
					got.Connected, got.Problem = true, err.Error()
				}
				out.Cards["nowplaying"] = homecards.NowPlaying(got.Sessions, got.Connected, got.Problem)
			}
		}
		/* The apps installed, and how they are (1.167.0, decision 286):
		 * Home's Apps tile on a machine that runs them. */
		if homecards.Wants(r, "apps") {
			var got struct {
				Apps []struct {
					Name      string `json:"name"`
					Installed bool   `json:"installed"`
					On        bool   `json:"on"`
					Answering bool   `json:"answering"`
					Update    bool   `json:"update"`
					// A newer version out (1.212.0): an update too, for Home.
					Newer any `json:"newer"`
				} `json:"apps"`
			}
			if brk == nil || brk.Call(r.Context(), "apps.catalogue", map[string]any{}, actorOf(r), &got) != nil {
				out.Cards["apps"] = cards.Card{Type: cards.TypeStatus, Level: cards.LevelWarn, Msg: "the apps are not reporting",
					Status: &cards.Status{Text: "The apps are not reporting"}}
			} else {
				as := []homecards.App{}
				for _, a := range got.Apps {
					if a.Installed {
						as = append(as, homecards.App{Name: a.Name, On: a.On, Answering: a.Answering, Update: a.Update || a.Newer != nil})
					}
				}
				out.Cards["apps"] = homecards.Apps(as)
			}
		}
		writeJSON(w, http.StatusOK, out)
	})

	forward := func(perm, verb string, limit int64) http.HandlerFunc {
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
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(&args); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"error": map[string]string{"code": "bad_request", "message": "Expected a JSON object."}})
				return
			}
			var out map[string]any
			if err := brk.Call(r.Context(), verb, args, actorOf(r), &out); err != nil {
				// Never the arguments: install's and connect's may carry a password.
				logger.Printf("%s: %v", verb, err)
				writeJSON(w, http.StatusOK, map[string]any{"ok": false, "problem": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, out)
		}
	}
	mux.HandleFunc("POST /install", forward(permManage, "apps.install", 8192))
	mux.HandleFunc("POST /remove", forward(permManage, "apps.remove", 1024))
	mux.HandleFunc("POST /update", forward(permManage, "apps.update", 1024))
	/* Newer versions than the panel carries (1.212.0): moving to one,
	 * undoing it, keeping it; what a copy of the data needs; and the list,
	 * for the notifications. */
	mux.HandleFunc("POST /selfupdate", forward(permManage, "apps.selfupdate", 1024))
	mux.HandleFunc("POST /undo", forward(permManage, "apps.undo", 1024))
	mux.HandleFunc("POST /keep", forward(permManage, "apps.keep", 1024))
	mux.HandleFunc("POST /datasize", forward(permManage, "apps.datasize", 1024))
	mux.HandleFunc("GET /newer", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		var out map[string]any
		if brk == nil || brk.Call(r.Context(), "apps.newer", map[string]any{}, actorOf(r), &out) != nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": "the apps are not reporting"})
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
	mux.HandleFunc("POST /folders", forward(permManage, "apps.folders", 8192))
	// To a disk the NAS module mounts, and back; and an old copy removed (1.115.0).
	mux.HandleFunc("POST /move", forward(permManage, "apps.move", 1024))
	mux.HandleFunc("POST /drop", forward(permManage, "apps.drop", 2048))
	mux.HandleFunc("POST /start", forward(permControl, "apps.start", 1024))
	mux.HandleFunc("POST /stop", forward(permControl, "apps.stop", 1024))
	mux.HandleFunc("POST /jellyfin/connect", forward(permManage, "apps.jellyfin.connect", 4096))
	mux.HandleFunc("POST /jellyfin/disconnect", forward(permManage, "apps.jellyfin.disconnect", 256))
	mux.HandleFunc("POST /syncthing/account", forward(permManage, "apps.syncthing.account", 4096))
	// Plex (1.128.0): linked to a Plex account with a claim code.
	mux.HandleFunc("POST /plex/claim", forward(permManage, "apps.plex.claim", 1024))
	// Home's card posts here too (homecards.NowPlaying).
	mux.HandleFunc("POST /command", forward(permControl, "apps.jellyfin.command", 1024))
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
