// Command panel-mod-containers-linux is the Containers module (1.107.0):
// the page that lists what runs in Podman, and starts, stops and restarts
// the panel's own containers.
//
// It holds nothing and runs nothing. Every read and every action is a
// broker verb (containers.state, containers.action), and the broker asks
// Podman's API socket -- so this daemon drops every capability and sees no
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
	"panel/internal/inherit"
	"panel/internal/rbac"
	"panel/internal/sandbox"
)

var version = "dev"

const (
	permRead   = "containers.access"
	permManage = "containers.manage"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "panel-mod-containers-linux:", err)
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
	logger := log.New(os.Stderr, "containers: ", log.LstdFlags|log.Lmsgprefix)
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
		WriteTimeout: 90 * time.Second, // a stop waits for the container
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

	/* The page's one read: Podman's version and every container, with
	 * whether this account may act on the panel's. */
	mux.HandleFunc("GET /overview", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		if brk == nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": "the privileged helper is not running"})
			return
		}
		var out map[string]any
		if err := brk.Call(r.Context(), "containers.state", map[string]any{}, actorOf(r), &out); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": err.Error()})
			return
		}
		out["can_manage"] = allowed(r, permManage)
		writeJSON(w, http.StatusOK, out)
	})

	mux.HandleFunc("POST /action", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permManage) {
			deny(w, permManage)
			return
		}
		if brk == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"error": map[string]string{"code": "no_broker", "message": "The privileged helper is not running."}})
			return
		}
		var args json.RawMessage
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&args); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": map[string]string{"code": "bad_request", "message": "Expected a JSON object."}})
			return
		}
		var out map[string]any
		if err := brk.Call(r.Context(), "containers.action", args, actorOf(r), &out); err != nil {
			logger.Printf("containers.action: %v", err)
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "problem": err.Error()})
			return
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
