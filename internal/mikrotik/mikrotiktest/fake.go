/* Package mikrotiktest is a RouterOS REST API to test against: a MikroTik
 * AP as the panel sees it, out of the box (plain HTTP on, HTTPS off, one
 * radio per band) -- tables, logins, its certificate made and served.
 * Nothing here is RouterOS's own code; what it answers is what RouterOS's
 * manual and the REST API's documented shapes say it answers. */
package mikrotiktest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/mikrotik"
)

// quietLog drops the TLS server's complaints about a client that hung up on a certificate it did not like.
var quietLog = log.New(io.Discard, "", 0)

// Fake is one AP.
type Fake struct {
	mu sync.Mutex
	// Tables are RouterOS's, by path: "/user", "/interface/wifi", ...
	Tables   map[string][]map[string]string
	Identity string
	Version  string
	Board    string
	// NoREST answers as a RouterOS older than 7.9 over HTTP: no /rest.
	NoREST bool
	// NoRestPolicy refuses a group naming the "rest-api" policy, as an older RouterOS does.
	NoRestPolicy bool
	// FingerprintColons writes the certificate's fingerprint with colons, upper-case.
	FingerprintColons bool
	// Calls is every call made, "METHOD /path user".
	Calls []string
	// Down answers nothing: every connection is closed.
	Down bool
	/* Cap is /interface/wifi/cap, a single object (1.218.0): CAP mode is
	 * enabled=true. A radio whose configuration.manager is capsman does
	 * not run while it is ("no connection to CAPsMAN"). */
	Cap map[string]string

	plain, tls net.Listener
	cert       *tls.Certificate
	next       int
}

// Clock is what every fake AP's /system/clock says.
var Clock = time.Date(2026, 12, 2, 23, 58, 30, 0, time.UTC)

// Admin is the AP's admin login out of the box (RouterOS 7: a password on the sticker).
const (
	AdminUser = "admin"
	AdminPass = "sticker-pass"
)

/* New starts an AP on 127.0.0.1: plain HTTP on, HTTPS off (its port taken,
 * nothing served), two radios -- 2.4 GHz with "Home" set on the interface,
 * 5 GHz with its name and password from profiles -- and two devices. */
func New(t testing.TB) *Fake {
	f := &Fake{Identity: "Hallway AP", Version: "7.16.2 (stable)", Board: "cAP ax",
		Tables: map[string][]map[string]string{"/certificate": {}},
		Cap:    map[string]string{"enabled": "false", "discovery-interfaces": "", "slaves-datapath": ""}}
	f.add("/user/group", map[string]string{"name": "full", "policy": "local,telnet,ssh,ftp,reboot,read,write,policy,test,winbox,password,web,sniff,sensitive,api,romon,rest-api"})
	f.add("/user", map[string]string{"name": AdminUser, "group": "full", "password": AdminPass})
	f.add("/ip/service", map[string]string{"name": "www", "port": "80", "disabled": "false"})
	f.add("/ip/service", map[string]string{"name": "www-ssl", "port": "443", "disabled": "true", "certificate": "none"})
	f.add("/interface/wifi/configuration", map[string]string{"name": "cfg5", "ssid": "Home-5", "country": "Netherlands"})
	f.add("/interface/wifi/security", map[string]string{"name": "sec5", "authentication-types": "wpa2-psk,wpa3-psk", "passphrase": "profile-pass"})
	f.add("/interface/wifi", map[string]string{"name": "wifi1", "default-name": "wifi1", "mac-address": "48:A9:8A:00:00:01",
		"configuration.ssid": "Home", "configuration.mode": "ap", "security.passphrase": "correct horse", "channel.band": "2ghz-ax",
		"disabled": "false"})
	f.add("/interface/wifi", map[string]string{"name": "wifi2", "default-name": "wifi2", "mac-address": "48:A9:8A:00:00:02",
		"configuration": "cfg5", "security": "sec5", "disabled": "false"})
	f.add("/interface/wifi/registration-table", map[string]string{"interface": "wifi1", "mac-address": "AA:BB:CC:00:00:01",
		"signal": "-58", "uptime": "1h2m3s", "tx-rate": "286.7Mbps-20MHz/2S/SGI", "ssid": "Home"})
	f.add("/interface/wifi/registration-table", map[string]string{"interface": "wifi2", "mac-address": "AA:BB:CC:00:00:02",
		"signal": "-79", "uptime": "5m", "ssid": "Home-5"})
	// Its bridge, as RouterOS's default configuration makes it (1.223.0).
	f.add("/interface/bridge", map[string]string{"name": "bridgeLocal", "vlan-filtering": "false"})
	for _, p := range []string{"ether1", "wifi1", "wifi2"} {
		f.add("/interface/bridge/port", map[string]string{"bridge": "bridgeLocal", "interface": p})
	}
	f.Tables["/interface/bridge/vlan"] = []map[string]string{}
	f.Tables["/interface/wifi/access-list"] = []map[string]string{}
	f.Tables["/system/scheduler"] = []map[string]string{}

	var err error
	if f.plain, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	if f.tls, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	f.Set("/ip/service", "www-ssl", "port", strconv.Itoa(f.TLSPort()))
	f.Set("/ip/service", "www", "port", strconv.Itoa(f.HTTPPort()))
	go http.Serve(&gate{Listener: f.plain, f: f}, http.HandlerFunc(f.serve))
	go (&http.Server{Handler: http.HandlerFunc(f.serve), ErrorLog: quietLog}).Serve(&tlsGate{Listener: f.tls, f: f})
	t.Cleanup(f.Close)
	return f
}

// Close stops it.
func (f *Fake) Close() { f.plain.Close(); f.tls.Close() }

// Addr is its address; HTTPPort and TLSPort its two ports.
func (f *Fake) Addr() netip.Addr { return netip.MustParseAddr("127.0.0.1") }
func (f *Fake) HTTPPort() int    { return f.plain.Addr().(*net.TCPAddr).Port }
func (f *Fake) TLSPort() int     { return f.tls.Addr().(*net.TCPAddr).Port }

// Login is the admin's, for Bootstrap.
func (f *Fake) Login() mikrotik.Login {
	return mikrotik.Login{Addr: f.Addr(), Port: uint16(f.TLSPort()), HTTPPort: uint16(f.HTTPPort()), User: AdminUser, Pass: AdminPass}
}

/* ResetToCAP is the AP as the reset button's CAP mode leaves it (1.218.0;
 * the operator's wAP ax, 2 December 2026): its identity MikroTik, CAP mode
 * on with the datapath capdp on bridgeLocal, both radios managed by a
 * controller that is not there, with no name or password, not running,
 * nothing connected; and its radios' table. */
func (f *Fake) ResetToCAP() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Identity, f.Board, f.Version = "MikroTik", "wAP ax", "7.25.2 (stable)"
	f.Cap = map[string]string{"enabled": "true", "discovery-interfaces": "bridgeLocal", "slaves-datapath": "capdp"}
	f.Tables["/interface/wifi"] = nil
	f.Tables["/interface/wifi/configuration"] = nil
	f.Tables["/interface/wifi/security"] = nil
	f.Tables["/interface/wifi/registration-table"] = []map[string]string{}
	f.Tables["/interface/wifi/datapath"] = nil
	f.add("/interface/wifi/datapath", map[string]string{"name": "capdp", "bridge": "bridgeLocal"})
	f.Tables["/interface/wifi/radio"] = nil
	f.add("/interface/wifi/radio", map[string]string{"radio-mac": "38:32:7A:00:CF:42", "bands": "2ghz-g,2ghz-n,2ghz-ax"})
	f.add("/interface/wifi/radio", map[string]string{"radio-mac": "38:32:7A:00:CF:43", "bands": "5ghz-a,5ghz-n,5ghz-ac,5ghz-ax"})
	f.add("/interface/wifi", map[string]string{"name": "wifi1", "default-name": "wifi1", "mac-address": "38:32:7A:00:CF:42",
		"radio-mac": "38:32:7A:00:CF:42", "configuration.manager": "capsman", "disabled": "false"})
	f.add("/interface/wifi", map[string]string{"name": "wifi2", "default-name": "wifi2", "mac-address": "38:32:7A:00:CF:43",
		"radio-mac": "38:32:7A:00:CF:43", "configuration.manager": "capsman", "disabled": "false"})
	f.Tables["/interface/bridge"] = nil
	f.add("/interface/bridge", map[string]string{"name": "bridgeLocal", "vlan-filtering": "false"})
	f.Tables["/interface/bridge/port"] = nil
	f.add("/interface/bridge/port", map[string]string{"bridge": "bridgeLocal", "interface": "ether1"})
}

/* running is whether a Wi-Fi interface runs, and if not, RouterOS's
 * reason: off, waiting for a controller in CAP mode, or a radar check
 * ("fake-dfs" on the row, for a test). */
func (f *Fake) running(it map[string]string) (bool, string) {
	switch {
	case it["disabled"] == "true":
		return false, ""
	case strings.HasPrefix(it["configuration.manager"], "capsman") && f.Cap["enabled"] == "true":
		return false, "no connection to CAPsMAN"
	case it["fake-dfs"] == "true":
		return false, "DFS channel availability check (10 min)"
	}
	return true, ""
}

func (f *Fake) add(path string, it map[string]string) map[string]string {
	f.next++
	it[".id"] = "*" + strings.ToUpper(strconv.FormatInt(int64(f.next), 16))
	f.Tables[path] = append(f.Tables[path], it)
	return it
}

// Row is a copy of a row of a table by its name, or nil.
func (f *Fake) Row(path, name string) map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	it := f.row(path, name)
	if it == nil {
		return nil
	}
	out := map[string]string{}
	for k, v := range it {
		out[k] = v
	}
	return out
}

func (f *Fake) row(path, name string) map[string]string {
	for _, it := range f.Tables[path] {
		if it["name"] == name {
			return it
		}
	}
	return nil
}

// Set sets one value of a named row.
func (f *Fake) Set(path, name, key, value string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if it := f.row(path, name); it != nil {
		if value == "\x00" {
			delete(it, key)
		} else {
			it[key] = value
		}
	}
}

// Enable switches HTTPS on as an AP already set up that way would have it, with its own certificate.
func (f *Fake) EnableHTTPS() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cert = makeCert("router")
	f.row("/ip/service", "www-ssl")["disabled"] = "false"
}

// Served is the fingerprint of the certificate HTTPS serves, or "".
func (f *Fake) Served() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cert == nil || f.row("/ip/service", "www-ssl")["disabled"] == "true" {
		return ""
	}
	return mikrotik.Fingerprint(f.cert.Certificate[0])
}

// ReplaceCert serves another certificate: the AP reset, or another machine at its address.
func (f *Fake) ReplaceCert() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cert = makeCert("someone-else")
}

// CallsFor is the calls made as user.
func (f *Fake) CallsFor(user string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.Calls {
		if strings.HasSuffix(c, " "+user) {
			out = append(out, strings.TrimSuffix(c, " "+user))
		}
	}
	return out
}

// gate closes every connection while the AP is Down.
type gate struct {
	net.Listener
	f *Fake
}

func (g *gate) Accept() (net.Conn, error) {
	for {
		c, err := g.Listener.Accept()
		if err != nil {
			return nil, err
		}
		g.f.mu.Lock()
		down := g.f.Down
		g.f.mu.Unlock()
		if down {
			c.Close()
			continue
		}
		return c, nil
	}
}

// tlsGate answers on the HTTPS port only while www-ssl is on with a certificate, with the one it has now.
type tlsGate struct {
	net.Listener
	f *Fake
}

func (g *tlsGate) Accept() (net.Conn, error) {
	for {
		c, err := g.Listener.Accept()
		if err != nil {
			return nil, err
		}
		g.f.mu.Lock()
		on := !g.f.Down && g.f.cert != nil && g.f.row("/ip/service", "www-ssl")["disabled"] != "true"
		cert := g.f.cert
		g.f.mu.Unlock()
		if !on {
			c.Close()
			continue
		}
		return tls.Server(c, &tls.Config{Certificates: []tls.Certificate{*cert}}), nil
	}
}

func makeCert(cn string) *tls.Certificate {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func (f *Fake) fail(w http.ResponseWriter, status int, msg, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"error": status, "message": msg, "detail": detail})
}

func answer(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// login is the user a request's basic auth names, if the password and address are right.
func (f *Fake) login(r *http.Request) (map[string]string, bool) {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Basic ") {
		return nil, false
	}
	b, err := base64.StdEncoding.DecodeString(h[6:])
	if err != nil {
		return nil, false
	}
	user, pass, _ := strings.Cut(string(b), ":")
	u := f.row("/user", user)
	if u == nil || u["password"] != pass || u["disabled"] == "true" {
		return nil, false
	}
	if a := u["address"]; a != "" {
		pfx, err := netip.ParsePrefix(a)
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		from, err2 := netip.ParseAddr(host)
		if err != nil || err2 != nil || !pfx.Contains(from) {
			return nil, false
		}
	}
	return u, true
}

func (f *Fake) policy(u map[string]string) string {
	if g := f.row("/user/group", u["group"]); g != nil {
		return g["policy"]
	}
	return ""
}

func has(policy, p string) bool {
	for _, x := range strings.Split(policy, ",") {
		if x == p {
			return true
		}
	}
	return false
}

// serve is RouterOS's /rest.
func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.HasPrefix(r.URL.Path, "/rest/") || f.NoREST && r.TLS == nil {
		f.fail(w, http.StatusNotFound, "Not Found", "")
		return
	}
	u, ok := f.login(r)
	if !ok {
		w.Header().Set("WWW-Authenticate", `Basic realm="REST API"`)
		f.fail(w, http.StatusUnauthorized, "Unauthorized", "")
		return
	}
	/* RouterOS reads the path as sent: an id's star escaped, %2A, is no
	 * id to it (1.210.5). Go's server would decode it, so the fake looks. */
	if strings.Contains(strings.ToUpper(r.URL.EscapedPath()), "%2A") {
		f.fail(w, http.StatusBadRequest, "Bad Request", "missing or invalid resource identifier")
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/rest")
	f.Calls = append(f.Calls, r.Method+" "+path+" "+u["name"])
	pol := f.policy(u)
	if !has(pol, "rest-api") && !(has(pol, "api") && has(pol, "web")) {
		f.fail(w, http.StatusForbidden, "Forbidden", "not enough permissions")
		return
	}
	write := r.Method != http.MethodGet && !strings.HasSuffix(path, "/monitor")
	if write && !has(pol, "write") || !has(pol, "read") {
		f.fail(w, http.StatusForbidden, "Forbidden", "not enough permissions (9)")
		return
	}
	// The users, the services and the certificates are the owner's: policy, which the panel's group has not.
	for _, p := range []string{"/user", "/certificate", "/ip/service"} {
		if (path == p || strings.HasPrefix(path, p+"/")) && !has(pol, "policy") {
			f.fail(w, http.StatusForbidden, "Forbidden", "not enough permissions (9)")
			return
		}
	}
	var body map[string]string
	if r.Body != nil && r.ContentLength != 0 {
		raw := map[string]any{}
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			f.fail(w, http.StatusBadRequest, "Bad Request", "JSON: "+err.Error())
			return
		}
		body = map[string]string{}
		for k, v := range raw {
			s, ok := v.(string)
			if !ok {
				f.fail(w, http.StatusBadRequest, "Bad Request", "expected a string for "+k)
				return
			}
			body[k] = s
		}
	}

	switch {
	case path == "/system/identity" && r.Method == http.MethodGet:
		answer(w, map[string]string{"name": f.Identity})
		return
	case path == "/system/identity/set" && r.Method == http.MethodPost:
		if body["name"] == "" {
			f.fail(w, http.StatusBadRequest, "Bad Request", "missing value for name")
			return
		}
		f.Identity = body["name"]
		answer(w, []any{})
		return
	case path == "/interface/wifi/cap" && r.Method == http.MethodGet:
		answer(w, f.Cap)
		return
	case path == "/interface/wifi/cap/set" && r.Method == http.MethodPost:
		for k, v := range body {
			if v == "no" {
				v = "false"
			} else if v == "yes" {
				v = "true"
			}
			f.Cap[k] = v
		}
		answer(w, []any{})
		return
	case path == "/system/clock" && r.Method == http.MethodGet:
		answer(w, map[string]string{"date": Clock.Format("2006-01-02"), "time": Clock.Format("15:04:05"), "time-zone-name": "Europe/Istanbul"})
		return
	case path == "/system/resource" && r.Method == http.MethodGet:
		answer(w, map[string]string{"board-name": f.Board, "version": f.Version, "uptime": "3d4h5m6s", "architecture-name": "arm64"})
		return
	case path == "/certificate/sign" && r.Method == http.MethodPost:
		c := f.row("/certificate", body["number"])
		if c == nil {
			f.fail(w, http.StatusBadRequest, "Bad Request", "no such item")
			return
		}
		/* What the operator's AP said to a certificate signing itself
		 * without key-cert-sign (1.210.3); and the CA named must exist,
		 * be signed and be able to sign. */
		if ca := body["ca"]; ca == "" {
			if !strings.Contains(c["key-usage"], "key-cert-sign") {
				f.fail(w, http.StatusBadRequest, "Bad Request", "failure: CA not found")
				return
			}
		} else if r := f.row("/certificate", ca); r == nil || r["fingerprint"] == "" || !strings.Contains(r["key-usage"], "key-cert-sign") {
			f.fail(w, http.StatusBadRequest, "Bad Request", "failure: CA not found")
			return
		}
		if strings.Contains(c["key-usage"], "key-cert-sign") {
			// A CA: signed, not served.
			c["fingerprint"], c["private-key"], c["trusted"], c["ca"] = "ca-"+c["common-name"], "true", "true", "true"
			answer(w, []map[string]string{{"progress": "done"}})
			return
		}
		f.cert = makeCert(c["common-name"])
		fp := mikrotik.Fingerprint(f.cert.Certificate[0])
		if f.FingerprintColons {
			var parts []string
			for i := 0; i < len(fp); i += 2 {
				parts = append(parts, strings.ToUpper(fp[i:i+2]))
			}
			fp = strings.Join(parts, ":")
		}
		c["fingerprint"], c["private-key"], c["trusted"] = fp, "true", "true"
		answer(w, []map[string]string{{"progress": "done"}})
		return
	case strings.HasSuffix(path, "/remove") && r.Method == http.MethodPost:
		table := strings.TrimSuffix(path, "/remove")
		it := f.byID(table, body["numbers"])
		if it == nil {
			f.fail(w, http.StatusBadRequest, "Bad Request", "missing or invalid resource identifier")
			return
		}
		for i, r := range f.Tables[table] {
			if r[".id"] == it[".id"] {
				f.Tables[table] = append(f.Tables[table][:i:i], f.Tables[table][i+1:]...)
				break
			}
		}
		answer(w, []any{})
		return
	case strings.HasSuffix(path, "/unset") && r.Method == http.MethodPost:
		it := f.byID(strings.TrimSuffix(path, "/unset"), body["numbers"])
		if it == nil {
			f.fail(w, http.StatusBadRequest, "Bad Request", "no such item")
			return
		}
		delete(it, body["value-name"])
		answer(w, []any{})
		return
	case strings.HasSuffix(path, "/monitor") && r.Method == http.MethodPost:
		it := f.byID(strings.TrimSuffix(path, "/monitor"), body["numbers"])
		if it == nil {
			f.fail(w, http.StatusBadRequest, "Bad Request", "no such item")
			return
		}
		if on, why := f.running(it); !on {
			if why == "" {
				why = "disabled"
			}
			answer(w, []map[string]string{{"state": why}})
			return
		}
		ch := "2437/ax/Ce"
		if it["name"] == "wifi2" {
			ch = "5180/ax/Ceee"
		}
		if fr := it["channel.frequency"]; fr != "" {
			ch = fr + "/ax/Ce"
		}
		answer(w, []map[string]string{{"channel": ch, "state": "running-ap"}})
		return
	}

	table, id := path, ""
	if i := strings.LastIndex(path, "/"); i >= 0 && strings.HasPrefix(path[i+1:], "*") {
		table, id = path[:i], path[i+1:]
	}
	rows, known := f.Tables[table]
	if !known && !(r.Method == http.MethodPut && (table == "/certificate" || table == "/user" || table == "/user/group")) {
		f.fail(w, http.StatusBadRequest, "Bad Request", "no such command or directory ("+strings.TrimPrefix(table, "/")+")")
		return
	}
	view := func(it map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range it {
			if k == "password" {
				continue
			}
			if table == "/interface/wifi" && k == "security.passphrase" && !has(pol, "sensitive") {
				continue
			}
			out[k] = v
		}
		if table == "/interface/wifi" || table == "/interface/wireless" {
			on, why := f.running(it)
			out["running"] = strconv.FormatBool(on)
			if why != "" {
				out[".about"] = why
			}
			delete(out, "fake-dfs")
		}
		return out
	}
	switch r.Method {
	case http.MethodGet:
		if id != "" {
			it := f.byID(table, id)
			if it == nil {
				f.fail(w, http.StatusNotFound, "Not Found", "no such item")
				return
			}
			answer(w, view(it))
			return
		}
		out := []map[string]string{}
		for _, it := range rows {
			match := true
			for k, v := range r.URL.Query() {
				if it[k] != v[0] {
					match = false
				}
			}
			if match {
				out = append(out, view(it))
			}
		}
		answer(w, out)
	case http.MethodPut:
		if body["name"] != "" && f.row(table, body["name"]) != nil {
			f.fail(w, http.StatusBadRequest, "Bad Request", "failure: item with such name already exists")
			return
		}
		if table == "/user/group" && f.NoRestPolicy && has(body["policy"], "rest-api") {
			f.fail(w, http.StatusBadRequest, "Bad Request", "unknown policy: rest-api")
			return
		}
		if m := body["master-interface"]; table == "/interface/wifi" && m != "" && f.row(table, m) == nil {
			f.fail(w, http.StatusBadRequest, "Bad Request", "input does not match any value of master-interface")
			return
		}
		if table == "/interface/bridge/vlan" {
			for _, p := range strings.Split(body["tagged"], ",") {
				if f.row("/interface/wifi", p) == nil && !f.portOf(p) {
					f.fail(w, http.StatusBadRequest, "Bad Request", "input does not match any value of interface")
					return
				}
			}
		}
		pb := body["place-before"]
		delete(body, "place-before")
		it := f.add(table, body)
		if pb != "" {
			rows := f.Tables[table]
			for i, x := range rows {
				if x[".id"] == pb {
					last := rows[len(rows)-1]
					copy(rows[i+1:], rows[i:len(rows)-1])
					rows[i] = last
					break
				}
			}
		}
		answer(w, view(it))
	case http.MethodPatch:
		it := f.byID(table, id)
		if it == nil {
			f.fail(w, http.StatusNotFound, "Not Found", "no such item")
			return
		}
		if table == "/user/group" && f.NoRestPolicy && has(body["policy"], "rest-api") {
			f.fail(w, http.StatusBadRequest, "Bad Request", "unknown policy: rest-api")
			return
		}
		if table == "/interface/wifi" {
			if fr := body["channel.frequency"]; fr == "5260" { // the fake's country refuses it
				f.fail(w, http.StatusBadRequest, "Bad Request", "failure: frequency not allowed in this country")
				return
			}
			if wd, ok := body["channel.width"]; ok && !strings.HasPrefix(wd, "20") {
				f.fail(w, http.StatusBadRequest, "Bad Request", "input does not match any value of width")
				return
			}
			if c, ok := body["configuration.country"]; ok && c == "Narnia" {
				f.fail(w, http.StatusBadRequest, "Bad Request", "input does not match any value of country")
				return
			}
		}
		for k, v := range body {
			it[k] = v
		}
		answer(w, view(it))
	case http.MethodDelete:
		for i, it := range rows {
			if it[".id"] == id {
				f.Tables[table] = append(rows[:i:i], rows[i+1:]...)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		f.fail(w, http.StatusNotFound, "Not Found", "no such item")
	default:
		f.fail(w, http.StatusBadRequest, "Bad Request", "no such command")
	}
}

// portOf: an interface is one of a bridge's ports.
func (f *Fake) portOf(name string) bool {
	for _, p := range f.Tables["/interface/bridge/port"] {
		if p["interface"] == name {
			return true
		}
	}
	return false
}

// byID is a row by ".id" or by name, as RouterOS's numbers= takes either.
func (f *Fake) byID(table, id string) map[string]string {
	for _, it := range f.Tables[table] {
		if it[".id"] == id || it["name"] == id {
			return it
		}
	}
	return nil
}

// Dump is a table, sorted, for a test's message.
func (f *Fake) Dump(table string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var lines []string
	for _, it := range f.Tables[table] {
		var kv []string
		for k, v := range it {
			if k != "password" {
				kv = append(kv, k+"="+v)
			}
		}
		sort.Strings(kv)
		lines = append(lines, strings.Join(kv, " "))
	}
	return fmt.Sprint(strings.Join(lines, "\n"))
}

// Like is the rows of a table whose name begins with prefix.
func (f *Fake) Like(path, prefix string) []map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]string
	for _, it := range f.Tables[path] {
		if strings.HasPrefix(it["name"], prefix) {
			out = append(out, it)
		}
	}
	return out
}

// AddRow adds a row to a table.
func (f *Fake) AddRow(table string, it map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.add(table, it)
}

// Rename moves a table and those under it: the AP running another Wi-Fi package.
func (f *Fake) Rename(from, to string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, v := range f.Tables {
		if k == from || strings.HasPrefix(k, from+"/") {
			delete(f.Tables, k)
			f.Tables[to+strings.TrimPrefix(k, from)] = v
		}
	}
}

// Clear empties a table.
func (f *Fake) Clear(table string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Tables[table] = []map[string]string{}
}

// With runs fn holding the AP's lock: for a test changing its fields (Down, NoREST, Version...) while it serves.
func (f *Fake) With(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}
