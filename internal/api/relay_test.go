package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"panel/internal/fleet"
	"panel/internal/relay"
)

// relayCA signs certificates for names, as Let's Encrypt would.
type relayCA struct {
	key  *ecdsa.PrivateKey
	cert *x509.Certificate
	pool *x509.CertPool
}

func newRelayCA(t *testing.T) *relayCA {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	c, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(c)
	return &relayCA{key: k, cert: c, pool: pool}
}

func (ca *relayCA) issue(name string) tls.Certificate {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &k.PublicKey, ca.key)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}
}

type nullRecords struct{ fail *atomic.Bool }

func (n nullRecords) Point(context.Context, string) error {
	if n.fail != nil && n.fail.Load() {
		return errors.New("Cloudflare: refused")
	}
	return nil
}
func (nullRecords) Unpoint(context.Context, string) error { return nil }

type relayWorld struct {
	fail atomic.Bool
	ca   *relayCA
	srv  *relay.Server
	addr string
}

func newRelayWorld(t *testing.T) *relayWorld {
	ca := newRelayCA(t)
	rc := ca.issue("relay.example.com")
	w := &relayWorld{ca: ca}
	srv := &relay.Server{Name: "relay.example.com",
		Certificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &rc, nil },
		Store:       &relay.Store{Dir: t.TempDir()}, Records: nullRecords{fail: &w.fail}, Ping: 100 * time.Millisecond,
		Logger: log.New(io.Discard, "", 0)}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(srv.Close)
	w.srv, w.addr = srv, ln.Addr().String()
	return w
}

func (w *relayWorld) dial(ctx context.Context, network, _ string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, w.addr)
}

func (w *relayWorld) code(t *testing.T) string {
	c, err := w.srv.Store.NewCode("")
	if err != nil {
		t.Fatal(err)
	}
	return "relay.example.com/" + c
}

/* onRelay starts a test panel's relay side: what the relay passes on is
 * served by the panel's own handler, the name's certificate to a browser
 * and the fleet's to a panel, as panel-api does. */
func (w *relayWorld) onRelay(t *testing.T, p *testPanel, name string) {
	ln := relay.NewListener()
	cert := w.ca.issue(name)
	cfg := p.srv.FleetTLS(&tls.Config{Certificates: []tls.Certificate{cert}})
	hs := &http.Server{Handler: p.srv.Handler(), TLSConfig: cfg}
	go hs.ServeTLS(ln, "", "")
	t.Cleanup(func() { hs.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	p.srv.StartRelay(ctx, RelayOptions{Dir: filepath.Join(t.TempDir()), Name: func() string { return name },
		Put: ln.Put, Roots: w.ca.pool, Dial: w.dial})
}

// browse is a browser from outside asking the relay for name.
func (w *relayWorld) browse(name, path string) (int, error) {
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: w.ca.pool, ServerName: name},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) { return w.dial(ctx, network, "") }}
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Get("https://" + name + path)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("waited for %s", what)
}

/* Two panels at two sites: each joins the relay with a join code; each
 * finds the other through it; they pair through it, each pinning the
 * other's key as on a LAN; From outside lets a browser reach a panel by
 * its name, and only while on; leaving forgets it (decisions 238-243). */
func TestTwoSitesThroughTheRelay(t *testing.T) {
	w := newRelayWorld(t)
	home, office := mkTestPanel(t), mkTestPanel(t)
	/* Office at another site: it hears nobody on its network, so what it
	 * finds, it finds through the relay. (Both are on this machine, where
	 * each would hear the other.) */
	of := office.srv.fleetReady()
	of.mdns = fleet.NewMDNS(fleet.Announce{Instance: "office", Port: 1}, func(net.Interface) bool { return false }, func() {})
	w.onRelay(t, home, "home.example.com")
	w.onRelay(t, office, "office.example.com")

	code, out := home.c.do("GET", "/api/relay", "")
	if code != 200 || out["joined"] != false || out["name"] != "home.example.com" {
		t.Fatalf("before: %d %v", code, out)
	}
	if code, out = home.c.do("POST", "/api/relay/join", `{"code":"K7QM-2XWD-9FPA-ZT3R"}`); code != 400 {
		t.Errorf("a code without its relay: %d %v", code, out)
	}
	if code, out = home.c.do("POST", "/api/relay/join", `{"code":"relay.example.com/AAAA-BBBB-CCCC-DDDD"}`); code != 502 || !strings.Contains(out["error"].(map[string]any)["message"].(string), "not a join code") {
		t.Errorf("a made-up code: %d %v", code, out)
	}
	if code, _ = home.c.do("POST", "/api/relay/outside", `{"on":true}`); code != 409 {
		t.Errorf("From outside before joining: %d", code)
	}
	for _, p := range []*testPanel{home, office} {
		code, out = p.c.do("POST", "/api/relay/join", `{"code":"`+w.code(t)+`"}`)
		if code != 200 || out["joined"] != true || out["connected"] != true || out["outside"] != false {
			t.Fatalf("joining: %d %v", code, out)
		}
	}
	// A watcher may not.
	home.c.signIn("watcher", "watcher pass 1")
	if code, _ = home.c.do("GET", "/api/relay", ""); code != 403 {
		t.Errorf("a watcher reads the relay: %d", code)
	}
	home.c.signIn("admin1", "admin pass 1")

	// Each finds the other through the relay.
	var found map[string]any
	waitUntil(t, "office to find home", func() bool {
		_, f := office.c.do("GET", "/api/fleet", "")
		for _, x := range f["found"].([]any) {
			if x.(map[string]any)["address"] == "relay:home.example.com" {
				found = x.(map[string]any)
				return true
			}
		}
		return false
	})
	if found["fingerprint"] != home.fp() || found["interface"] != "the relay" {
		t.Errorf("found: %v", found)
	}

	// Paired through it: home shows a code, office types it.
	code, out = home.c.do("POST", "/api/fleet/code", "")
	shown, _ := out["code"].(string)
	code, out = office.c.do("POST", "/api/fleet/pair", `{"address":"relay:home.example.com","fingerprint":"`+home.fp()+`","code":"`+shown+`"}`)
	if code != 200 {
		t.Fatalf("pairing through the relay: %d %v", code, out)
	}
	ctx := context.Background()
	po, err := office.st.Peer(ctx, home.fp())
	if err != nil || po.Address != "relay:home.example.com" {
		t.Errorf("office has home at %q %v", po.Address, err)
	}
	ph, err := home.st.Peer(ctx, office.fp())
	if err != nil || ph.Address != "relay:office.example.com" {
		t.Errorf("home has office at %q %v", ph.Address, err)
	}
	// And reads it through the relay: its facts.
	waitUntil(t, "office to read home", func() bool {
		p, _ := office.st.Peer(ctx, home.fp())
		return !p.LastSeen.IsZero() && p.Address == "relay:home.example.com"
	})

	// From outside: off, a browser does not reach it.
	if _, err := w.browse("home.example.com", "/api/health"); err == nil {
		t.Error("reached from outside while off")
	}
	code, out = home.c.do("POST", "/api/relay/outside", `{"on":true}`)
	if code != 200 || out["outside"] != true || out["connected"] != true {
		t.Fatalf("switching on: %d %v", code, out)
	}
	if status, err := w.browse("home.example.com", "/api/session"); err != nil || status == 0 {
		t.Errorf("from outside, on: %d %v", status, err)
	}
	// The fleet is never reached from outside, even asked for by the panel's name.
	if status, _ := w.browse("home.example.com", "/fleet/v1/facts"); status != 404 {
		t.Errorf("the fleet from outside: %d", status)
	}
	// On at the relay but off here: this panel does not rely on the relay.
	hr := home.srv.relayReady()
	hr.mu.Lock()
	hr.conf.Outside = false
	hr.mu.Unlock()
	if _, err := w.browse("home.example.com", "/api/session"); err == nil {
		t.Error("served from outside while off here")
	}
	hr.mu.Lock()
	hr.conf.Outside = true
	hr.mu.Unlock()
	code, out = home.c.do("POST", "/api/relay/outside", `{"on":false}`)
	if code != 200 || out["outside"] != false {
		t.Fatalf("switching off: %d %v", code, out)
	}
	if _, err := w.browse("home.example.com", "/api/session"); err == nil {
		t.Error("reached from outside after it was switched off")
	}
	// Refused at Cloudflare: put back off, still connected, and why.
	w.fail.Store(true)
	code, out = home.c.do("POST", "/api/relay/outside", `{"on":true}`)
	if code != 502 || !strings.Contains(out["error"].(map[string]any)["message"].(string), "Cloudflare: refused") {
		t.Errorf("refused: %d %v", code, out)
	}
	w.fail.Store(false)
	waitUntil(t, "connected again, off", func() bool {
		_, v := home.c.do("GET", "/api/relay", "")
		return v["outside"] == false && v["connected"] == true
	})
	// Held off on the relay (1.166.0): switching on is refused with why, and said.
	w.srv.Store.Hold("home.example.com", true)
	code, out = home.c.do("POST", "/api/relay/outside", `{"on":true}`)
	if code != 502 || out["error"].(map[string]any)["message"] != relay.HeldWords {
		t.Errorf("held: %d %v", code, out)
	}
	waitUntil(t, "held said", func() bool {
		_, v := home.c.do("GET", "/api/relay", "")
		return v["held"] == relay.HeldWords && v["outside"] == false && v["connected"] == true
	})
	if hr.conf.Outside {
		t.Error("kept as on while held")
	}
	// Switching off while held is no refusal.
	if code, out = home.c.do("POST", "/api/relay/outside", `{"on":false}`); code != 200 || out["outside"] != false {
		t.Errorf("off while held: %d %v", code, out)
	}
	w.srv.Store.Hold("home.example.com", false)
	waitUntil(t, "no longer held", func() bool {
		_, v := home.c.do("GET", "/api/relay", "")
		return v["held"] == nil && v["connected"] == true
	})

	// Paired: no longer among those found.
	_, f := office.c.do("GET", "/api/fleet", "")
	for _, x := range f["found"].([]any) {
		if x.(map[string]any)["fingerprint"] == home.fp() {
			t.Error("a paired panel is still offered to pair")
		}
	}
	/* Recorded at an address it is no longer at -- its LAN's, before it
	 * moved -- it is read through the relay, and recorded there. */
	office.st.PeerSeen(ctx, home.fp(), "", "127.0.0.1:1", "", time.Now())
	moved, _ := office.st.Peer(ctx, home.fp())
	if moved.Address != "127.0.0.1:1" {
		t.Fatalf("the test's move: %q", moved.Address)
	}
	office.srv.readPeer(ctx, office.srv.fleetReady(), moved)
	if again, _ := office.st.Peer(ctx, home.fp()); again.Address != "relay:home.example.com" {
		t.Errorf("not found through the relay: %q", again.Address)
	}

	// Leaving: forgotten here and there.
	code, out = home.c.do("POST", "/api/relay/leave", "")
	if code != 200 || out["joined"] != false || out["note"] != nil {
		t.Fatalf("leaving: %d %v", code, out)
	}
	if _, ok := w.srv.Store.ByName("home.example.com"); ok {
		t.Error("the relay still has it")
	}
}

/* The fleet answers a panel the relay passed on, and never a browser it
 * passed on, router or not. */
func TestTheFleetAnswersOnlyRelayedPanels(t *testing.T) {
	p := mkTestPanel(t)
	f := p.srv.fleetReady()
	for kind, wan := range map[string]bool{relay.KindSite: false, relay.KindOutside: true} {
		for _, router := range []bool{false, true} {
			f.mu.Lock()
			f.router, f.known = router, true
			f.mu.Unlock()
			r := httptest.NewRequest("GET", "/fleet/v1/facts", nil)
			r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, relay.Addr{Kind: kind, Local: true}))
			if got := p.srv.onWAN(f, r); got != wan {
				t.Errorf("%s, router %v: on the WAN %v", kind, router, got)
			}
		}
	}
}

// A panel with no name is told to give it one first.
func TestARelayNeedsThePanelsName(t *testing.T) {
	w := newRelayWorld(t)
	p := mkTestPanel(t)
	w.onRelay(t, p, "")
	code, out := p.c.do("POST", "/api/relay/join", `{"code":"`+w.code(t)+`"}`)
	if code != 409 || !strings.Contains(out["error"].(map[string]any)["message"].(string), "Its name") {
		t.Errorf("no name: %d %v", code, out)
	}
}

// outside is a browser from outside, with its own cookies, through the relay.
func (w *relayWorld) outside(name string) *http.Client {
	jar, _ := cookiejar.New(nil)
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: w.ca.pool, ServerName: name},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) { return w.dial(ctx, network, "") }}
	return &http.Client{Transport: tr, Jar: jar, Timeout: 5 * time.Second}
}

func call(t *testing.T, c *http.Client, method, url, body string, cookie *http.Cookie) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func errCode(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

/* From outside, signing in needs a second factor (decision 244): an
 * account without one is refused once its password is right; with one,
 * let in; a session made at home without one is asked to sign in again
 * from outside, and still works at home; a phone paired without one is
 * refused from outside, one paired with one let in; and the card names
 * who has none. */
func TestFromOutsideASecondFactorIsNeeded(t *testing.T) {
	w := newRelayWorld(t)
	home := mkTestPanel(t)
	w.onRelay(t, home, "home.example.com")
	if code, out := home.c.do("POST", "/api/relay/join", `{"code":"`+w.code(t)+`"}`); code != 200 {
		t.Fatalf("joining: %d %v", code, out)
	}
	_, view := home.c.do("GET", "/api/relay", "")
	if fmt.Sprint(view["without_second_factor"]) != "[admin1 watcher]" {
		t.Errorf("who has none: %v", view["without_second_factor"])
	}
	if code, out := home.c.do("POST", "/api/relay/outside", `{"on":true}`); code != 200 {
		t.Fatalf("switching on: %d %v", code, out)
	}
	base := "https://home.example.com"
	b := w.outside("home.example.com")
	ctx := context.Background()

	// No second factor: the right password, and still refused.
	code, out := call(t, b, "POST", base+"/api/session", `{"username":"admin1","password":"admin pass 1"}`, nil)
	if code != 403 || errCode(out) != "second_factor_needed" {
		t.Errorf("without one: %d %v", code, out)
	}
	// The wrong password says only that.
	code, out = call(t, b, "POST", base+"/api/session", `{"username":"admin1","password":"wrong"}`, nil)
	if errCode(out) != "bad_credentials" {
		t.Errorf("a wrong password: %d %v", code, out)
	}
	// A phone paired at home without one.
	pc := &panelClient{t: t, h: home.srv.Handler()}
	_, got := pc.do("POST", "/api/session", `{"username":"admin1","password":"admin pass 1","device":{"name":"old"}}`)
	oldPhone := got["phone"].(map[string]any)["token"].(string)
	// A session made at home before there was one.
	homeCookie := home.c.cookie

	const seed = "JBSWY3DPEHPK3PXP"
	home.st.EnrolTOTP(ctx, userID(t, home.st, "admin1"), seed)
	_, view = home.c.do("GET", "/api/relay", "")
	if fmt.Sprint(view["without_second_factor"]) != "[watcher]" {
		t.Errorf("who has none, after: %v", view["without_second_factor"])
	}

	code, out = call(t, b, "POST", base+"/api/session", `{"username":"admin1","password":"admin pass 1","totp":"`+totpNow(seed)+`"}`, nil)
	if code != 200 {
		t.Fatalf("with one: %d %v", code, out)
	}
	if code, out = call(t, b, "GET", base+"/api/session", "", nil); code != 200 {
		t.Errorf("its session from outside: %d %v", code, out)
	}
	// The session from home: asked to sign in again from outside, kept at home.
	nb := w.outside("home.example.com")
	if code, out = call(t, nb, "GET", base+"/api/relay", "", homeCookie); code != 401 || errCode(out) != "second_factor_needed" {
		t.Errorf("a session from home, from outside: %d %v", code, out)
	}
	if code, _ = home.c.do("GET", "/api/relay", ""); code != 200 {
		t.Errorf("that session at home: %d", code)
	}
	// The old phone: refused from outside. One paired with the second factor: let in.
	if code, out = call(t, nb, "POST", base+"/api/session/device", `{"token":"`+oldPhone+`"}`, nil); code != 403 || errCode(out) != "second_factor_needed" {
		t.Errorf("a phone paired without one, from outside: %d %v", code, out)
	}
	_, got = pc.do("POST", "/api/session", `{"username":"admin1","password":"admin pass 1","totp":"`+totpAt(seed, 1)+`","device":{"name":"new"}}`)
	newPhone := got["phone"].(map[string]any)["token"].(string)
	pb := w.outside("home.example.com")
	if code, out = call(t, pb, "POST", base+"/api/session/device", `{"token":"`+newPhone+`"}`, nil); code != 200 {
		t.Fatalf("a phone paired with one, from outside: %d %v", code, out)
	}
	if code, out = call(t, pb, "GET", base+"/api/session", "", nil); code != 200 {
		t.Errorf("its session from outside: %d %v", code, out)
	}
}
