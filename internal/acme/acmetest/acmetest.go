/* Package acmetest is an ACME server and a Cloudflare API for tests
 * (1.150.0): the server checks every request's signature and nonce, and
 * passes the DNS challenge only when the record holds what RFC 8555 says;
 * the Cloudflare API writes the records it is given where the server
 * looks for them. */
package acmetest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/acme"
)

/* fakeCA is an ACME server as strict as it needs to be: every request's
 * signature checked against the key it names, each nonce used once, the
 * URL signed for the one asked, and the challenge passed only when the
 * solver's record holds what RFC 8555 says it must. */
type CA struct {
	t   testing.TB
	srv *httptest.Server
	// Records is the DNS as the CA sees it: name -> TXT value.
	Records map[string]string
	// Contact, when set, is the one contact an account must ask for;
	// otherwise none, or one mailto: address.
	Contact  string
	mu       sync.Mutex
	nonces   map[string]bool
	n        int
	acctKey  *ecdsa.PublicKey
	authz    string // pending, valid, invalid
	order    string
	certPEM  []byte
	badOnce  bool // refuse the first new order with badNonce
	caKey    *ecdsa.PrivateKey
	caCert   *x509.Certificate
	name     string
	requests []string
	// addresses is the fake Cloudflare's A and AAAA records.
	addresses map[string]string
	txts      map[string]int
}

func NewCA(t testing.TB) *CA {
	f := &CA{t: t, nonces: map[string]bool{}, Records: map[string]string{}, authz: "pending", order: "pending", badOnce: true}
	f.caKey, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "Fake CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &f.caKey.PublicKey, f.caKey)
	f.caCert, _ = x509.ParseCertificate(der)
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *CA) nonce(w http.ResponseWriter) {
	f.n++
	n := fmt.Sprintf("nonce-%d", f.n)
	f.nonces[n] = true
	w.Header().Set("Replay-Nonce", n)
}

func (f *CA) problem(w http.ResponseWriter, code int, typ string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(code)
	fmt.Fprintf(w, `{"type":"urn:ietf:params:acme:error:%s","detail":"%s"}`, typ, typ)
}

func (f *CA) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	base := f.srv.URL
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	if r.URL.Path == "/directory" {
		json.NewEncoder(w).Encode(map[string]string{"newNonce": base + "/nonce", "newAccount": base + "/account", "newOrder": base + "/order"})
		return
	}
	f.nonce(w)
	if r.URL.Path == "/nonce" {
		return
	}
	// The JWS.
	var jws struct{ Protected, Payload, Signature string }
	if err := json.NewDecoder(r.Body).Decode(&jws); err != nil {
		f.problem(w, 400, "malformed")
		return
	}
	ph, _ := base64.RawURLEncoding.DecodeString(jws.Protected)
	var p struct {
		Alg, Nonce, URL, Kid string
		JWK                  struct{ Crv, Kty, X, Y string }
	}
	json.Unmarshal(ph, &p)
	if p.Alg != "ES256" || p.URL != base+r.URL.Path {
		f.t.Errorf("signed %q for %q, alg %q", p.URL, r.URL.Path, p.Alg)
		f.problem(w, 400, "malformed")
		return
	}
	if !f.nonces[p.Nonce] {
		f.t.Errorf("nonce %q used twice or never given", p.Nonce)
		f.problem(w, 400, "badNonce")
		return
	}
	delete(f.nonces, p.Nonce)
	key := f.acctKey
	if r.URL.Path == "/account" {
		x, _ := base64.RawURLEncoding.DecodeString(p.JWK.X)
		y, _ := base64.RawURLEncoding.DecodeString(p.JWK.Y)
		key = &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
	} else if p.Kid != base+"/acct/1" {
		f.t.Errorf("kid %q", p.Kid)
	}
	sig, _ := base64.RawURLEncoding.DecodeString(jws.Signature)
	h := sha256.Sum256([]byte(jws.Protected + "." + jws.Payload))
	if key == nil || len(sig) != 64 || !ecdsa.Verify(key, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		f.t.Errorf("a bad signature on %s", r.URL.Path)
		f.problem(w, 401, "unauthorized")
		return
	}
	payload, _ := base64.RawURLEncoding.DecodeString(jws.Payload)
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/account":
		f.acctKey = key
		var a struct {
			Terms   bool     `json:"termsOfServiceAgreed"`
			Contact []string `json:"contact"`
		}
		json.Unmarshal(payload, &a)
		ok := a.Terms && len(a.Contact) <= 1
		if len(a.Contact) == 1 && !strings.HasPrefix(a.Contact[0], "mailto:") {
			ok = false
		}
		if f.Contact != "" && (len(a.Contact) != 1 || a.Contact[0] != "mailto:"+f.Contact) {
			ok = false
		}
		if !ok {
			f.t.Errorf("the account asked for: %s", payload)
		}
		w.Header().Set("Location", base+"/acct/1")
		w.WriteHeader(201)
		w.Write([]byte(`{"status":"valid"}`))
	case r.URL.Path == "/order":
		if f.badOnce {
			f.badOnce = false
			f.problem(w, 400, "badNonce")
			return
		}
		var o struct {
			Identifiers []struct{ Type, Value string }
		}
		json.Unmarshal(payload, &o)
		f.name = o.Identifiers[0].Value
		w.Header().Set("Location", base+"/order/1")
		w.WriteHeader(201)
		f.writeOrder(w)
	case r.URL.Path == "/order/1":
		f.writeOrder(w)
	case r.URL.Path == "/authz/1":
		fmt.Fprintf(w, `{"status":%q,"identifier":{"type":"dns","value":%q},"challenges":[{"type":"http-01","url":"%s/x","token":"no"},{"type":"dns-01","url":"%s/chall/1","token":"tok-123","status":%q}]}`,
			f.authz, f.name, base, base, f.authz)
	case r.URL.Path == "/chall/1":
		want := acme.DNSValue("tok-123", f.acctKey)
		if f.Records["_acme-challenge."+f.name] == want {
			f.authz = "valid"
		} else {
			f.authz = "invalid"
		}
		w.Write([]byte(`{"status":"processing"}`))
	case r.URL.Path == "/finalize/1":
		var fin struct{ CSR string }
		json.Unmarshal(payload, &fin)
		der, _ := base64.RawURLEncoding.DecodeString(fin.CSR)
		csr, err := x509.ParseCertificateRequest(der)
		if err != nil || csr.CheckSignature() != nil || len(csr.DNSNames) != 1 || csr.DNSNames[0] != f.name || f.authz != "valid" {
			f.problem(w, 403, "unauthorized")
			return
		}
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: f.name}, DNSNames: csr.DNSNames,
			NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(90 * 24 * time.Hour)}
		cert, _ := x509.CreateCertificate(rand.Reader, tmpl, f.caCert, csr.PublicKey, f.caKey)
		f.certPEM = append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}),
			pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.caCert.Raw})...)
		f.order = "processing" // valid at the next look
		f.writeOrder(w)
		f.order = "valid"
	case r.URL.Path == "/cert/1":
		w.Header().Set("Content-Type", "application/pem-certificate-chain")
		w.Write(f.certPEM)
	default:
		f.problem(w, 404, "malformed")
	}
}

func (f *CA) writeOrder(w http.ResponseWriter) {
	base := f.srv.URL
	cert := ""
	if f.order == "valid" {
		cert = base + "/cert/1"
	}
	fmt.Fprintf(w, `{"status":%q,"authorizations":["%s/authz/1"],"finalize":"%s/finalize/1","certificate":%q}`, f.order, base, base, cert)
}

// Directory is the CA's directory URL.
func (f *CA) Directory() string { return f.srv.URL + "/directory" }

// Record is what the CA's DNS holds for a name.
func (f *CA) Record(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Records[name]
}

// SetRecord puts a record in the CA's DNS.
func (f *CA) SetRecord(name, value string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Records[name] = value
}

// Requests are what the CA was asked, in order.
func (f *CA) Requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.requests...)
}

/* Cloudflare is a Cloudflare API for two zones: example.com with the
 * token "tok", and smith.nl with "tok2" (1.166.0: a relay's domains, each
 * with its own token). Each token sees its own zone alone; TXT records go
 * into the CA's DNS. */
func Cloudflare(t testing.TB, ca *CA) string {
	type rec struct {
		ID      string `json:"id"`
		Type    string `json:"type"`
		Name    string `json:"name"`
		Content string `json:"content"`
		Proxied bool   `json:"proxied"`
	}
	var mu sync.Mutex
	var recs []rec
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		zone, ok := map[string][2]string{"Bearer tok": {"example.com", "z1"}, "Bearer tok2": {"smith.nl", "z2"}}[r.Header.Get("Authorization")]
		if !ok {
			w.WriteHeader(403)
			w.Write([]byte(`{"success":false,"errors":[{"message":"Invalid API Token"}]}`))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		sync := func() {
			ca.mu.Lock()
			ca.addresses = map[string]string{}
			ca.txts = map[string]int{}
			for _, x := range recs {
				if x.Type == "TXT" {
					ca.txts[x.Name]++
				}
				if x.Type != "TXT" {
					ca.addresses[x.Type+" "+x.Name] = x.Content
				}
			}
			ca.mu.Unlock()
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/zones":
			if r.URL.Query().Get("name") == zone[0] {
				w.Write([]byte(`{"success":true,"result":[{"id":"` + zone[1] + `","name":"` + zone[0] + `"}]}`))
				return
			}
			w.Write([]byte(`{"success":true,"result":[]}`))
		case r.Method == "GET" && r.URL.Path == "/zones/"+zone[1]+"/dns_records":
			out := []rec{}
			for _, x := range recs {
				if x.Type == r.URL.Query().Get("type") && x.Name == r.URL.Query().Get("name") {
					out = append(out, x)
				}
			}
			b, _ := json.Marshal(out)
			w.Write([]byte(`{"success":true,"result":` + string(b) + `}`))
		case r.Method == "POST" && r.URL.Path == "/zones/"+zone[1]+"/dns_records":
			var body struct {
				Type, Name, Content, Comment string
				Proxied                      *bool
			}
			json.NewDecoder(r.Body).Decode(&body)
			// "by hand": a test's own record, as somebody made it in Cloudflare's page.
			byHand := body.Comment == "by hand"
			if body.Type != "TXT" && !byHand && (body.Proxied == nil || *body.Proxied) {
				// Proxied, Cloudflare would end the TLS itself: never wanted.
				w.WriteHeader(400)
				w.Write([]byte(`{"success":false,"errors":[{"message":"proxied not said false"}]}`))
				return
			}
			for _, x := range recs {
				if x.Type == body.Type && x.Name == body.Name && x.Content == body.Content {
					// As Cloudflare: code 81058.
					w.WriteHeader(400)
					w.Write([]byte(`{"success":false,"errors":[{"code":81058,"message":"An identical record already exists."}]}`))
					return
				}
			}
			n++
			x := rec{ID: fmt.Sprintf("r%d", n), Type: body.Type, Name: body.Name, Content: body.Content,
				Proxied: body.Proxied != nil && *body.Proxied}
			recs = append(recs, x)
			if body.Type == "TXT" {
				ca.SetRecord(body.Name, body.Content)
			}
			sync()
			w.Write([]byte(`{"success":true,"result":{"id":"` + x.ID + `"}}`))
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/zones/"+zone[1]+"/dns_records/"):
			id := strings.TrimPrefix(r.URL.Path, "/zones/"+zone[1]+"/dns_records/")
			for i, x := range recs {
				if x.ID == id {
					recs = append(recs[:i], recs[i+1:]...)
					break
				}
			}
			sync()
			w.Write([]byte(`{"success":true,"result":{}}`))
		default:
			w.WriteHeader(404)
			w.Write([]byte(`{"success":false,"errors":[{"message":"no route"}]}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

/* TXTCount is how many TXT records the fake Cloudflare has at name. */
func (f *CA) TXTCount(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.txts[name]
}

/* Address is the fake Cloudflare's address record, "A name" or
 * "AAAA name"; empty if none. */
func (f *CA) Address(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addresses[key]
}
