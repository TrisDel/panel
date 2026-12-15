// Command panel-mod-wifi-linux is the Wi-Fi module's daemon (1.145.0;
// design/appliances.md, decisions 216-219): the Wi-Fi page's reading of
// the radio, its settings and the devices on it, and its changes, all
// through the broker's wifi verbs -- this daemon writes nothing itself.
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
	"panel/internal/dnsmasqleases"
	"panel/internal/hostapdconf"
	"panel/internal/inherit"
	"panel/internal/qr"
	"panel/internal/rbac"
	"panel/internal/sandbox"
)

var version = "dev"

const (
	permRead  = "wifi.access"
	permWrite = "wifi.write"
	// window is the time to join again and keep a change (decision 218).
	window = 180
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "panel-mod-wifi-linux:", err)
		os.Exit(1)
	}
}

func run() error {
	var socketPath, brokerSocket, leaseFile string
	flag.StringVar(&socketPath, "socket", "", "unix socket to listen on")
	flag.StringVar(&brokerSocket, "broker", "", "broker socket")
	flag.StringVar(&leaseFile, "leases", "/var/lib/misc/dnsmasq.leases", "dnsmasq's lease file, for the devices' names")
	flag.Parse()
	if socketPath == "" {
		return errors.New("-socket is required")
	}
	logger := log.New(os.Stderr, "wifi: ", log.LstdFlags|log.Lmsgprefix)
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
	applySandbox(logger, socketPath, leaseFile)

	var brk *broker.Client
	if brokerSocket != "" {
		brk = broker.NewClient(brokerSocket, 60*time.Second)
		defer brk.Close()
	} else {
		logger.Printf("no -broker: the Wi-Fi cannot be read or changed")
	}
	srv := &http.Server{Handler: routes(logger, leaseFile, brk), ReadTimeout: 15 * time.Second,
		WriteTimeout: 90 * time.Second, ErrorLog: logger}
	logger.Printf("listening on %s", socketPath)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(c)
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
	writeJSON(w, http.StatusForbidden, map[string]any{"error": map[string]string{"code": "forbidden",
		"message": "Your account does not have permission for that.", "hint": "Required permission: " + perm}})
}

func actorOf(r *http.Request) proto.Actor {
	var id int64
	fmt.Sscanf(r.Header.Get("X-Panel-User-Id"), "%d", &id)
	return proto.Actor{User: r.Header.Get("X-Panel-User"), UserID: id,
		RemoteAddr: r.Header.Get("X-Panel-Remote"), RequestID: r.Header.Get("X-Panel-Request-Id")}
}

// state is the broker's wifi.state, as this daemon reads it.
type state struct {
	Iface       string                `json:"iface"`
	Radio       *hostapdconf.Radio    `json:"radio"`
	Channels    map[string][]int      `json:"channels"`
	Settings    *hostapdconf.Settings `json:"settings"`
	HandWritten bool                  `json:"hand_written"`
	Running     bool                  `json:"running"`
	Lan         bool                  `json:"lan"`
	Problems    []string              `json:"problems"`
	Stations    []hostapdconf.Station `json:"stations"`
}

// station is a device on the Wi-Fi, with the name it gave for its address.
type station struct {
	hostapdconf.Station
	Name    string `json:"name,omitempty"`
	Address string `json:"address,omitempty"`
}

// joinCode is the QR code that joins the network: its rows, for the page to draw.
func joinCode(s *hostapdconf.Settings) []string {
	if s == nil || s.SSID == "" {
		return nil
	}
	c, err := qr.Encode(hostapdconf.QRText(s.SSID, s.Passphrase))
	if err != nil {
		return nil
	}
	return c.Rows()
}

func routes(logger *log.Logger, leaseFile string, brk *broker.Client) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": version})
	})

	/* The page's reading: the broker's, the devices named from their
	 * leases, the countries to choose from, and the join code. */
	mux.HandleFunc("GET /overview", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		if brk == nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": "no broker connection"})
			return
		}
		var st state
		if err := brk.Call(r.Context(), "wifi.state", map[string]any{}, actorOf(r), &st); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": err.Error()})
			return
		}
		byMAC := map[string]dnsmasqleases.Lease{}
		if b, err := os.ReadFile(leaseFile); err == nil {
			byMAC = dnsmasqleases.ByMAC(dnsmasqleases.Parse(string(b)))
		}
		stations := []station{}
		for _, s := range st.Stations {
			v := station{Station: s}
			if l, ok := byMAC[s.MAC]; ok {
				v.Name, v.Address = l.Hostname, l.Address
			}
			stations = append(stations, v)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"iface": st.Iface, "radio": st.Radio != nil, "ap": st.Radio == nil || st.Radio.AP, "channels": st.Channels,
			"settings": st.Settings, "hand_written": st.HandWritten, "running": st.Running, "lan": st.Lan,
			"problems": st.Problems, "stations": stations, "join_code": joinCode(st.Settings),
			"window_seconds": window,
		})
	})

	/* A change: the settings, rendered and checked by the broker, applied
	 * with three minutes to join again and keep it. */
	mux.HandleFunc("POST /apply", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		if brk == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "The privileged helper is not running."})
			return
		}
		var a struct {
			Settings hostapdconf.Settings `json:"settings"`
		}
		if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Expected the Wi-Fi's settings."})
			return
		}
		var out map[string]any
		note := "Wi-Fi: " + a.Settings.SSID + ", " + a.Settings.Band + " GHz"
		if err := brk.Call(r.Context(), "wifi.conf.commit", map[string]any{"model": a.Settings, "window_sec": window, "note": note},
			actorOf(r), &out); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
			return
		}
		if ok, has := out["ok"].(bool); has && !ok {
			p, _ := out["problem"].(string)
			writeJSON(w, http.StatusOK, map[string]any{"error": p})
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
		if err := brk.Call(r.Context(), "wifi.conf.pending", map[string]any{}, actorOf(r), &out); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"pending": nil})
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
	/* Keep, more time, undo: the band at the top of every page posts to
	 * these. Written out, not made in a loop: scripts/pending-band-check.mjs
	 * reads the routes from this file. */
	write := func(verb string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !allowed(r, permWrite) {
				deny(w, permWrite)
				return
			}
			forward(w, r, brk, logger, verb)
		}
	}
	mux.HandleFunc("POST /confirm", write("wifi.conf.confirm"))
	mux.HandleFunc("POST /extend", write("wifi.conf.extend"))
	mux.HandleFunc("POST /rollback", write("wifi.conf.rollback"))
	return mux
}

func forward(w http.ResponseWriter, r *http.Request, brk *broker.Client, logger *log.Logger, verb string) {
	if brk == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": "no_broker",
			"message": "The privileged helper is not running."}})
		return
	}
	var args json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&args); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "bad_request",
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

// applySandbox: the lease file's directory read, its own socket's and the broker's.
func applySandbox(logger *log.Logger, socketPath, leaseFile string) {
	for _, p := range []struct{ path, perms string }{
		{filepath.Dir(leaseFile), "r"},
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
