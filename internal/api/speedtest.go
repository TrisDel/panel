package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"panel/internal/httpx"
	"panel/internal/relay"
	"panel/internal/store"
)

/* The Wi-Fi speed test (1.220.0; the operator, 2 December 2026: "can you
 * add a wifi speedtest. So I can do wifi speedtests fromt clients. Either
 * from webpage or the app" -- "I mean from wifi client to panel"). The
 * speed between the device asking and this panel, over the Wi-Fi it is on;
 * never the internet, which the internet card says already.
 *
 * The device measures: it fetches /api/speedtest/down and posts to
 * /api/speedtest/up on several streams at once for some seconds, and sends
 * what it measured to /api/speedtest/result. The panel says who and where
 * it is -- the device at the asking address, the access point, network,
 * band and signal it is on now (wifiPlaces) -- and keeps the test with
 * that (store.SpeedTest, the last 100).
 *
 * Over plain HTTP on the home network (1.222.0), as the operator said
 * from the start ("using plain HTTP. is not a problem"). 1.220.0 used the
 * panel's HTTPS instead, on the guess that his NanoPi R5S would keep up;
 * it did not: every device stopped near 350 Mbit/s with panel-api at 190%
 * CPU, where iperf3 over the same Wi-Fi gave 630 up and 650 down ("I told
 * you the first time already to use http for it"). Now the HTTPS API hands
 * out a ticket (POST /api/speedtest/start) -- random, for this device's
 * address only, three minutes -- and the bytes go over port 80, which
 * already answers on the home network (the redirect, and /here/): no
 * session, no password, nothing but random data and the ticket. A browser
 * will not fetch plain HTTP from the panel's HTTPS page, so the web page
 * runs the test in a small window of its own (/speedtest/, web/speedtest.html);
 * the app asks the plain address itself. The HTTPS routes below stay, for
 * an app from before.
 *
 * Only from the home network: a device the panel cannot place (mobile
 * data, the relay, the VPN with no device behind it) is told so, and the
 * app shows no button. A grown-up (sortsDevices) sees every device's tests;
 * a child their own device's. At most speedStreams transfers at once. */

const (
	// speedChunkMax is the most one download or upload carries: 64 MB.
	speedChunkMax = 64 << 20
	// speedStreams is how many transfers may run at once, across everyone.
	speedStreams = 16
)

// speedNoise is what downloads carry: random, so nothing on the way can squeeze it.
var speedNoise = func() []byte {
	b := make([]byte, 1<<20)
	rand.Read(b)
	return b
}()

var speedSlots = make(chan struct{}, speedStreams)

// speedHere is the device asking, where it is now; nil off the home network.
type speedHere struct {
	MAC     string `json:"mac"`
	Name    string `json:"name"`
	Via     string `json:"via,omitempty"`
	Own     bool   `json:"own,omitempty"`
	Network string `json:"network,omitempty"`
	Band    string `json:"band,omitempty"`
	Signal  int    `json:"signal_dbm,omitempty"`
	// OnWiFi: on an access point the panel looks after, or its own Wi-Fi.
	OnWiFi bool `json:"on_wifi"`
}

func (s *Server) speedHereOf(ctx context.Context, r *http.Request) *speedHere {
	if _, ok := r.Context().Value(http.LocalAddrContextKey).(relay.Addr); ok {
		return nil // through the relay: away
	}
	ip := s.clientIP(r)
	if h, _, err := net.SplitHostPort(ip); err == nil {
		ip = h
	}
	mac := s.macOfAddr(ctx, ip)
	if mac == "" {
		return nil
	}
	d := s.describeDevice(ctx, mac, ip)
	h := &speedHere{MAC: mac, Name: d.Name}
	if h.Name == "" {
		h.Name = mac
	}
	if p, ok := s.wifiPlaces(ctx)[mac]; ok {
		h.Via, h.Own, h.Network, h.Band, h.Signal, h.OnWiFi = p.Via, p.Own, p.Network, p.Band, p.Signal, true
	}
	return h
}

/* atHomeNetwork says the device asking is one the panel can place on the
 * home network (the household data's at_home_network): the app shows its
 * Wi-Fi speed button then. The device alone, not its Wi-Fi: cheaper. */
func (s *Server) atHomeNetwork(ctx context.Context, r *http.Request) bool {
	if r == nil {
		return false
	}
	if _, ok := r.Context().Value(http.LocalAddrContextKey).(relay.Addr); ok {
		return false
	}
	ip := s.clientIP(r)
	if h, _, err := net.SplitHostPort(ip); err == nil {
		ip = h
	}
	return s.macOfAddr(ctx, ip) != ""
}

// speedSeesAll: a grown-up of the house, or who administers accounts, sees every device's tests.
func (s *Server) speedSeesAll(ctx context.Context) bool {
	return s.sortsDevices(ctx, httpx.User(ctx))
}

// handleSpeedTest is GET /api/speedtest: who and where this device is, and the tests it may see.
func (s *Server) handleSpeedTest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	here := s.speedHereOf(ctx, r)
	all := s.speedSeesAll(ctx)
	tests := []store.SpeedTest{}
	switch {
	case all:
		tests, _ = s.cfg.Store.SpeedTests(ctx, "")
	case here != nil:
		tests, _ = s.cfg.Store.SpeedTests(ctx, here.MAC)
	}
	out := map[string]any{"here": here, "tests": tests, "sees_all": all, "chunk_max": speedChunkMax}
	if u := s.usageView(ctx); u != nil {
		if v, ok := u["line_down_bps"]; ok {
			out["line_down_bps"] = v
		}
	}
	httpx.JSON(w, http.StatusOK, out)
}

func speedSlot(w http.ResponseWriter) bool {
	select {
	case speedSlots <- struct{}{}:
		return true
	default:
		httpx.JSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "problem": "Several speed tests are running. Try again in a minute."})
		return false
	}
}

// handleSpeedDown is GET /api/speedtest/down?bytes=N: N random bytes, at most speedChunkMax.
func (s *Server) handleSpeedDown(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.URL.Query().Get("bytes"))
	if err != nil || n <= 0 {
		n = 1 << 20
	}
	if n > speedChunkMax {
		n = speedChunkMax
	}
	if !speedSlot(w) {
		return
	}
	defer func() { <-speedSlots }()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Length", strconv.Itoa(n))
	w.WriteHeader(http.StatusOK)
	for n > 0 {
		k := min(n, len(speedNoise))
		if _, err := w.Write(speedNoise[:k]); err != nil {
			return
		}
		n -= k
	}
}

// handleSpeedUp is POST /api/speedtest/up: the body read and dropped; how much came.
func (s *Server) handleSpeedUp(w http.ResponseWriter, r *http.Request) {
	if !speedSlot(w) {
		return
	}
	defer func() { <-speedSlots }()
	got, err := io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, speedChunkMax))
	if err != nil && !strings.Contains(err.Error(), "EOF") {
		httpx.JSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "bytes": got})
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "bytes": got})
}

// handleSpeedPing is GET /api/speedtest/ping: as little as an answer can be, for the response time.
func (s *Server) handleSpeedPing(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// handleSpeedResult is POST /api/speedtest/result: what the device measured, kept with where it is.
func (s *Server) handleSpeedResult(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req struct {
		DownKbit int64 `json:"down_kbit"`
		UpKbit   int64 `json:"up_kbit"`
		PingMS   int   `json:"ping_ms"`
		App      bool  `json:"app"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "Say what was measured."})
		return
	}
	here := s.speedHereOf(ctx, r)
	if here == nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "This device isn't on the home network, so there's no Wi-Fi here to test."})
		return
	}
	by := ""
	if u := httpx.User(ctx); u != nil {
		by = u.Username
	}
	t, err := s.cfg.Store.AddSpeedTest(ctx, store.SpeedTest{MAC: here.MAC, Device: here.Name, Via: here.Via, Network: here.Network,
		Band: here.Band, Signal: here.Signal, Cable: false, DownKbit: req.DownKbit, UpKbit: req.UpKbit, PingMS: req.PingMS, App: req.App, By: by})
	if err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "It wasn't kept: " + err.Error()})
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "test": t, "here": here})
}

/* --- plain HTTP (1.222.0) ---------------------------------------------- */

const speedTicketLife = 3 * time.Minute

type speedTicket struct {
	ip   string
	here speedHere
	user string
	exp  time.Time
}

type speedTickets struct {
	mu sync.Mutex
	m  map[string]*speedTicket
}

func (t *speedTickets) put(tok string, k *speedTicket) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil {
		t.m = map[string]*speedTicket{}
	}
	now := time.Now()
	for x, v := range t.m {
		if now.After(v.exp) {
			delete(t.m, x)
		}
	}
	t.m[tok] = k
}

// get is a ticket still good, asked for from its own address.
func (t *speedTickets) get(tok, ip string) *speedTicket {
	t.mu.Lock()
	defer t.mu.Unlock()
	k := t.m[tok]
	if k == nil || time.Now().After(k.exp) || k.ip != ip {
		return nil
	}
	return k
}

func addrOnly(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return hostport
}

/* handleSpeedStart is POST /api/speedtest/start: a ticket for this device
 * to test over plain HTTP, and where -- this panel's address as the device
 * reached it, port 80. */
func (s *Server) handleSpeedStart(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	here := s.speedHereOf(ctx, r)
	if here == nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "This device isn't on the home network, so there's no Wi-Fi here to test."})
		return
	}
	/* The address this request came in on, not the name it used: a name
	 * may be one the world has a certificate for, which the phone would
	 * not fetch plain HTTP from (iOS allows plain HTTP to addresses on
	 * the home network). The name as asked when there is no address. */
	host := addrOnly(r.Host)
	if la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if ip, err := netip.ParseAddrPort(la.String()); err == nil && !ip.Addr().IsLoopback() && !ip.Addr().IsUnspecified() {
			host = ip.Addr().Unmap().WithZone("").String()
		}
	}
	if host == "" {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "The panel can't tell which address you reached it by."})
		return
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	b := make([]byte, 16)
	rand.Read(b)
	tok := hex.EncodeToString(b)
	ip := addrOnly(s.clientIP(r))
	user := ""
	if u := httpx.User(ctx); u != nil {
		user = u.Username
	}
	s.speedTickets.put(tok, &speedTicket{ip: ip, here: *here, user: user, exp: time.Now().Add(speedTicketLife)})
	base := "http://" + host
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "token": tok, "base": base, "url": base + "/speedtest/?t=" + tok,
		"chunk_max": speedChunkMax})
}

/* SpeedPlainHandler is /speedtest/ on plain HTTP (port 80, beside the
 * redirect and /here/): the test's window and its script, and the bytes,
 * each asked with a ticket from this device's own address. */
func (s *Server) SpeedPlainHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		path := r.URL.Path
		// The window and its scripts: files of the web page, nothing else.
		files := map[string]string{"/speedtest/": "speedtest.html", "/speedtest/speed.js": "speed.js", "/speedtest/run.js": "speedtest-run.js"}
		if name, ok := files[path]; ok && r.Method == http.MethodGet {
			if s.cfg.WebDir == "" {
				http.NotFound(w, r)
				return
			}
			h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'")
			http.ServeFile(w, r, filepath.Join(s.cfg.WebDir, name))
			return
		}
		k := s.speedTickets.get(r.URL.Query().Get("t"), addrOnly(r.RemoteAddr))
		if k == nil {
			httpx.JSON(w, http.StatusForbidden, map[string]any{"ok": false, "problem": "This test has run out. Start it again from the panel."})
			return
		}
		// A slow device's request may take longer than the port's ten seconds.
		rc := http.NewResponseController(w)
		rc.SetReadDeadline(time.Now().Add(time.Minute))
		rc.SetWriteDeadline(time.Now().Add(time.Minute))
		switch {
		case path == "/speedtest/ping" && r.Method == http.MethodGet:
			s.handleSpeedPing(w, r)
		case path == "/speedtest/down" && r.Method == http.MethodGet:
			s.handleSpeedDown(w, r)
		case path == "/speedtest/up" && r.Method == http.MethodPost:
			s.handleSpeedUp(w, r)
		case path == "/speedtest/info" && r.Method == http.MethodGet:
			out := map[string]any{"ok": true, "here": k.here, "chunk_max": speedChunkMax}
			if u := s.usageView(r.Context()); u != nil {
				if v, ok := u["line_down_bps"]; ok {
					out["line_down_bps"] = v
				}
			}
			httpx.JSON(w, http.StatusOK, out)
		case path == "/speedtest/result" && r.Method == http.MethodPost:
			var req struct {
				DownKbit int64 `json:"down_kbit"`
				UpKbit   int64 `json:"up_kbit"`
				PingMS   int   `json:"ping_ms"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
				httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "Say what was measured."})
				return
			}
			// Where it is now, should it have moved since the ticket.
			here := k.here
			if p, ok := s.wifiPlaces(r.Context())[here.MAC]; ok {
				here.Via, here.Own, here.Network, here.Band, here.Signal, here.OnWiFi = p.Via, p.Own, p.Network, p.Band, p.Signal, true
			}
			t, err := s.cfg.Store.AddSpeedTest(r.Context(), store.SpeedTest{MAC: here.MAC, Device: here.Name, Via: here.Via,
				Network: here.Network, Band: here.Band, Signal: here.Signal, DownKbit: req.DownKbit, UpKbit: req.UpKbit, PingMS: req.PingMS, By: k.user})
			if err != nil {
				httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "It wasn't kept: " + err.Error()})
				return
			}
			httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "test": t})
		default:
			http.NotFound(w, r)
		}
	})
}
