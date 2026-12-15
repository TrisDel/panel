// Command panel-mod-ap-linux is the Access points module's daemon
// (1.194.0; design/appliances.md, decisions 384-387): the page's reading
// of the MikroTik access points the panel looks after, and its changes to
// their Wi-Fi, all through the broker's ap verbs. It keeps nothing: the
// panel's login on each AP is the broker's, in a file only root reads.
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
	"panel/internal/dnsmasqleases"
	"panel/internal/homecards"
	"panel/internal/hostapdconf"
	"panel/internal/inherit"
	"panel/internal/qr"
	"panel/internal/rbac"
	"panel/internal/sandbox"
)

var version = "dev"

const (
	permRead  = "ap.access"
	permWrite = "ap.write"
	// window is the time to join again and keep a change, as the panel's own Wi-Fi's (decision 218).
	window = 180
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "panel-mod-ap-linux:", err)
		os.Exit(1)
	}
}

// caller is the broker as this daemon uses it; a test's otherwise.
type caller interface {
	Call(ctx context.Context, verb string, args any, actor proto.Actor, out any) error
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
	logger := log.New(os.Stderr, "ap: ", log.LstdFlags|log.Lmsgprefix)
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

	var brk caller
	if brokerSocket != "" {
		c := broker.NewClient(brokerSocket, 120*time.Second) // setting an AP up signs a certificate on it
		defer c.Close()
		brk = c
	} else {
		logger.Printf("no -broker: the access points cannot be read or changed")
	}
	srv := &http.Server{Handler: routes(logger, leaseFile, brk), ReadTimeout: 15 * time.Second,
		WriteTimeout: 150 * time.Second, ErrorLog: logger}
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

// listing is the broker's ap.list, as this daemon reads it: devices are named here.
type listing struct {
	APs []struct {
		ID       string            `json:"id"`
		Addr     string            `json:"addr"`
		Name     string            `json:"name"`
		Board    string            `json:"board,omitempty"`
		Version  string            `json:"version,omitempty"`
		Uptime   int64             `json:"uptime_sec,omitempty"`
		Online   bool              `json:"online"`
		Problem  string            `json:"problem,omitempty"`
		Package  string            `json:"package,omitempty"`
		ReadOnly bool              `json:"read_only,omitempty"`
		Radios   []json.RawMessage `json:"radios"`
		Stations []station         `json:"stations"`
		From     string            `json:"from,omitempty"`
		Added    string            `json:"added,omitempty"`
	} `json:"aps"`
	Pending  json.RawMessage `json:"pending"`
	Channels json.RawMessage `json:"channels"`
	// Widths, Found and Offer: 1.218.0 (the broker's ap_setup.go).
	Widths json.RawMessage `json:"widths,omitempty"`
	Found  json.RawMessage `json:"found,omitempty"`
	Offer  json.RawMessage `json:"offer,omitempty"`
	// Guest and Networks: Wi-Fi for guests, and the router's networks on (1.223.0).
	Guest    *guest          `json:"guest,omitempty"`
	Networks json.RawMessage `json:"networks,omitempty"`
	VLANs    json.RawMessage `json:"vlans,omitempty"`
}

// guest is Wi-Fi for guests as the broker keeps it.
type guest struct {
	On         bool   `json:"on"`
	SSID       string `json:"ssid"`
	Passphrase string `json:"passphrase"`
}

// joinCode is the code a phone's camera joins a network by, as rows; nil for none.
func joinCode(ssid, pass string) []string {
	if ssid == "" {
		return nil
	}
	c, err := qr.Encode(hostapdconf.QRText(ssid, pass))
	if err != nil {
		return nil
	}
	return c.Rows()
}

/* mikrotikOUIs are hardware address prefixes MikroTik's devices carry
 * (Routerboard.com's registrations; 38:32:7A is the operator's wAP ax).
 * Not every one: a MikroTik just reset gives the name "MikroTik" when it
 * asks for an address, which is what finds it first. */
var mikrotikOUIs = map[string]bool{
	"00:0c:42": true, "04:f4:1c": true, "08:55:31": true, "18:fd:74": true, "2c:c8:1b": true, "38:32:7a": true,
	"48:8f:5a": true, "48:a9:8a": true, "4c:5e:0c": true, "64:d1:54": true, "6c:3b:6b": true, "74:4d:28": true,
	"78:9a:18": true, "b8:69:f4": true, "c4:ad:34": true, "cc:2d:e0": true, "d4:01:c3": true, "d4:ca:6d": true,
	"dc:2c:6e": true, "e4:8d:8c": true, "f4:1e:57": true,
}

// seenMikroTiks is the leases that look like MikroTiks: by their name, or their hardware address.
func seenMikroTiks(leases []dnsmasqleases.Lease) []map[string]string {
	out := []map[string]string{}
	for _, le := range leases {
		if le.IsV6() || le.MAC == "" || len(le.MAC) < 8 {
			continue
		}
		if strings.HasPrefix(strings.ToLower(le.Hostname), "mikrotik") || mikrotikOUIs[le.MAC[:8]] {
			out = append(out, map[string]string{"mac": le.MAC, "address": le.Address, "hostname": le.Hostname})
		}
		if len(out) == 64 {
			break
		}
	}
	return out
}

// station is a device on an AP's network, with the name it gave for its address.
type station struct {
	MAC    string `json:"mac"`
	Radio  string `json:"radio"`
	SSID   string `json:"ssid,omitempty"`
	Signal int    `json:"signal_dbm,omitempty"`
	Uptime int64  `json:"connected_sec"`
	TxRate string `json:"tx_rate,omitempty"`
	RxRate string `json:"rx_rate,omitempty"`
	// Its connection (1.221.0): the mode, the link each way, the channel it is on.
	Mode         string          `json:"mode,omitempty"`
	Generation   string          `json:"generation,omitempty"`
	Down         json.RawMessage `json:"down,omitempty"`
	Up           json.RawMessage `json:"up,omitempty"`
	Channel      int             `json:"channel,omitempty"`
	ChannelWidth int             `json:"channel_width_mhz,omitempty"`
	// VLAN is the network the AP put it on (1.223.0): 0 Home.
	VLAN    int    `json:"vlan,omitempty"`
	Name    string `json:"name,omitempty"`
	Address string `json:"address,omitempty"`
}

/* read is the broker's listing, its devices named from the leases. The
 * page's (seen) also hands the broker the MikroTiks in the leases, for a
 * new one to be offered (1.218.0). */
func read(ctx context.Context, brk caller, actor proto.Actor, leaseFile string, fresh, seen bool) (*listing, error) {
	var leases []dnsmasqleases.Lease
	if b, err := os.ReadFile(leaseFile); err == nil {
		leases = dnsmasqleases.Parse(string(b))
	}
	args := map[string]any{"fresh": fresh}
	if seen {
		args["seen"] = seenMikroTiks(leases)
	}
	var l listing
	if err := brk.Call(ctx, "ap.list", args, actor, &l); err != nil {
		return nil, err
	}
	byMAC := dnsmasqleases.ByMAC(leases)
	for i := range l.APs {
		for j := range l.APs[i].Stations {
			s := &l.APs[i].Stations[j]
			s.MAC = strings.ToLower(s.MAC)
			if le, ok := byMAC[s.MAC]; ok {
				s.Name, s.Address = le.Hostname, le.Address
			}
		}
	}
	return &l, nil
}

// apCard is Home's: how many APs, how many devices on them, and any that does not answer.
func apCard(l *listing) cards.Card {
	c := cards.Card{Type: cards.TypeStatus, Level: cards.LevelGood, Status: &cards.Status{}}
	if len(l.APs) == 0 {
		c.Status.Text = "No access points added"
		return c
	}
	devices, down := 0, []string{}
	for _, a := range l.APs {
		devices += len(a.Stations)
		row := cards.Row{Name: a.Name, Detail: fmt.Sprintf("%d on it", len(a.Stations))}
		if a.Name == "" {
			row.Name = a.Addr
		}
		if !a.Online {
			down = append(down, row.Name)
			row.Detail, row.Level = "not answering", cards.LevelBad
		}
		if len(c.Status.Rows) < 12 {
			c.Status.Rows = append(c.Status.Rows, row)
		}
	}
	aps := "1 access point"
	if len(l.APs) != 1 {
		aps = fmt.Sprintf("%d access points", len(l.APs))
	}
	dev := "1 device"
	if devices != 1 {
		dev = fmt.Sprintf("%d devices", devices)
	}
	c.Status.Text = aps + ", " + dev + " on them"
	if len(down) > 0 {
		c.Level = cards.LevelBad
		if len(down) == 1 {
			c.Msg = down[0] + " is not answering"
		} else {
			c.Msg = fmt.Sprintf("%d access points are not answering", len(down))
		}
		c.Status.Text = strings.ToUpper(c.Msg[:1]) + c.Msg[1:]
		c.Status.Detail = aps + ", " + dev + " on those that answer"
	}
	return c
}

// guestJoin is the code to join Wi-Fi for guests by, while it is on.
func guestJoin(g *guest) []string {
	if g == nil || !g.On {
		return nil
	}
	return joinCode(g.SSID, g.Passphrase)
}

func routes(logger *log.Logger, leaseFile string, brk caller) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": version})
	})

	// The page's reading: every AP, its networks and devices, the devices named from their leases.
	mux.HandleFunc("GET /overview", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		if brk == nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": "no broker connection"})
			return
		}
		l, err := read(r.Context(), brk, actorOf(r), leaseFile, r.URL.Query().Get("fresh") == "1", true)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"aps": l.APs, "pending": l.Pending, "channels": l.Channels,
			"widths": l.Widths, "found": l.Found, "offer": l.Offer, "guest": l.Guest, "networks": l.Networks, "vlans": l.VLANs,
			"guest_join": guestJoin(l.Guest), "window_seconds": window, "may_change": allowed(r, permWrite)})
	})

	mux.HandleFunc("GET /cards", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		out := cards.Reply{Cards: map[string]cards.Card{}}
		if homecards.Wants(r, "aps") {
			if brk == nil {
				out.Cards["aps"] = cards.Card{Type: cards.TypeStatus, Level: cards.LevelWarn, Msg: "not reporting",
					Status: &cards.Status{Text: "Not reporting"}}
			} else if l, err := read(r.Context(), brk, actorOf(r), leaseFile, false, false); err != nil {
				out.Cards["aps"] = cards.Card{Type: cards.TypeStatus, Level: cards.LevelWarn, Msg: "not reporting",
					Status: &cards.Status{Text: "Not reporting", Detail: err.Error()}}
			} else {
				out.Cards["aps"] = apCard(l)
			}
		}
		writeJSON(w, http.StatusOK, out)
	})

	/* Setting one up: the address and its admin login, passed on and
	 * forgotten. The broker makes the panel's own account there. */
	mux.HandleFunc("POST /add", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		var a struct {
			Address  string `json:"address"`
			User     string `json:"user"`
			Password string `json:"password"`
			// A new one found (1.218.0): its hardware address, and what to set up.
			MAC   string `json:"mac,omitempty"`
			Setup *struct {
				Name       string `json:"name"`
				Same       bool   `json:"same"`
				SSID       string `json:"ssid,omitempty"`
				Passphrase string `json:"passphrase,omitempty"`
			} `json:"setup,omitempty"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&a); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Expected the access point's address and admin login."})
			return
		}
		call(w, r, brk, logger, "ap.add", a)
	})

	// "Not now" for a new MikroTik found (1.218.0).
	mux.HandleFunc("POST /dismiss", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		var a struct {
			MAC string `json:"mac"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&a); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Which MikroTik?"})
			return
		}
		call(w, r, brk, logger, "ap.dismiss", a)
	})

	// "Turn its Wi-Fi on": an AP waiting for a central controller (1.218.0).
	mux.HandleFunc("POST /takeover", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		var a struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&a); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Which access point?"})
			return
		}
		call(w, r, brk, logger, "ap.takeover", a)
	})

	mux.HandleFunc("POST /forget", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		var a struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&a); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Which access point?"})
			return
		}
		call(w, r, brk, logger, "ap.forget", a)
	})

	/* A change to one network: made on the AP at once, with three minutes
	 * to join again and keep it. */
	mux.HandleFunc("POST /apply", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		var a struct {
			AP         string  `json:"ap"`
			Radio      string  `json:"radio"`
			SSID       *string `json:"ssid,omitempty"`
			Passphrase *string `json:"passphrase,omitempty"`
			Channel    *int    `json:"channel,omitempty"`
			On         *bool   `json:"on,omitempty"`
			Width      *string `json:"width,omitempty"`
			WindowSec  int     `json:"window_sec"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&a); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Expected the change."})
			return
		}
		a.WindowSec = window
		call(w, r, brk, logger, "ap.wifi.commit", a)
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
		if err := brk.Call(r.Context(), "ap.wifi.pending", map[string]any{}, actorOf(r), &out); err != nil {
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
			var args json.RawMessage
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&args); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "bad_request",
					"message": "Expected a JSON object."}})
				return
			}
			call(w, r, brk, logger, verb, args)
		}
	}
	/* Wi-Fi for guests on every access point (1.223.0): on or off, its
	 * name and password, to be kept as an AP's network is. */
	mux.HandleFunc("POST /guest", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		var a struct {
			On         bool   `json:"on"`
			SSID       string `json:"ssid"`
			Passphrase string `json:"passphrase"`
			WindowSec  int    `json:"window_sec"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&a); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "Expected on, a name and a password."})
			return
		}
		a.WindowSec = window
		call(w, r, brk, logger, "ap.guest.commit", a)
	})
	mux.HandleFunc("POST /confirm", write("ap.wifi.confirm"))
	mux.HandleFunc("POST /extend", write("ap.wifi.extend"))
	mux.HandleFunc("POST /rollback", write("ap.wifi.rollback"))
	return mux
}

// call is a verb with args, its answer passed on; a refusal as {"error": its words}.
func call(w http.ResponseWriter, r *http.Request, brk caller, logger *log.Logger, verb string, args any) {
	if brk == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": map[string]string{"code": "no_broker",
			"message": "The privileged helper is not running."}})
		return
	}
	var out map[string]any
	if err := brk.Call(r.Context(), verb, args, actorOf(r), &out); err != nil {
		logger.Printf("%s: %v", verb, err)
		msg := err.Error()
		var pe *proto.Error
		if errors.As(err, &pe) {
			msg = pe.Message
		}
		writeJSON(w, http.StatusOK, map[string]any{"error": msg})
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
