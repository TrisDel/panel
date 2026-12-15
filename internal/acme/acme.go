/* Package acme gets a certificate from Let's Encrypt (1.150.0;
 * design/appliances.md, decisions 232 and 236): the ACME protocol of RFC
 * 8555, as much of it as a panel needs -- an account, one order for one
 * name, the DNS challenge, the certificate.
 *
 * Written here rather than taken from golang.org/x/crypto/acme: the
 * appliance has one dependency (SQLite), and this is a few hundred lines
 * of JSON and one signature, tested against a server in this package's
 * tests that checks every signature it is sent.
 *
 * Requests are JWS (RFC 7515) signed with ES256: the account's P-256 key,
 * named by its public key (jwk) to make the account and by the account's
 * URL (kid) after. Every request carries a fresh nonce from the server;
 * one refused as stale (badNonce) is sent again once with the new one. */
package acme

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"time"
)

// LetsEncrypt is Let's Encrypt's directory.
const LetsEncrypt = "https://acme-v02.api.letsencrypt.org/directory"

// Solver puts the DNS challenge's record in place, and takes it away.
type Solver interface {
	// Present puts TXT `value` at `fqdn` (_acme-challenge.<name>) and
	// returns once a resolver on the internet answers it.
	Present(ctx context.Context, fqdn, value string) error
	CleanUp(ctx context.Context, fqdn, value string) error
}

// Client talks to one ACME server as one account.
type Client struct {
	Directory string
	Key       *ecdsa.PrivateKey
	HTTP      *http.Client
	// Poll is the wait between looks at an order or authorization.
	Poll time.Duration

	dir   directory
	kid   string
	nonce string
}

type directory struct {
	NewNonce   string `json:"newNonce"`
	NewAccount string `json:"newAccount"`
	NewOrder   string `json:"newOrder"`
}

// Problem is an error the server sent (RFC 7807).
type Problem struct {
	Type   string `json:"type"`
	Detail string `json:"detail"`
	Status int    `json:"status"`
}

func (p *Problem) Error() string {
	t := strings.TrimPrefix(p.Type, "urn:ietf:params:acme:error:")
	if p.Detail != "" {
		return t + ": " + p.Detail
	}
	return t
}

// NewKey makes a P-256 key, for an account or a certificate.
func NewKey() (*ecdsa.PrivateKey, error) { return ecdsa.GenerateKey(elliptic.P256(), rand.Reader) }

// KeyPEM and ParseKey keep a key in a file.
func KeyPEM(k *ecdsa.PrivateKey) ([]byte, error) {
	der, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}), nil
}

func ParseKey(b []byte) (*ecdsa.PrivateKey, error) {
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, errors.New("no key in it")
	}
	return x509.ParseECPrivateKey(blk.Bytes)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// jwk is the account key's public half, its members in the order a thumbprint wants.
func jwk(k *ecdsa.PublicKey) string {
	pad := func(n *big.Int) []byte {
		b := n.Bytes()
		return append(make([]byte, 32-len(b)), b...)
	}
	return fmt.Sprintf(`{"crv":"P-256","kty":"EC","x":"%s","y":"%s"}`, b64(pad(k.X)), b64(pad(k.Y)))
}

// Thumbprint is the account key's (RFC 7638), which key authorizations end with.
func Thumbprint(k *ecdsa.PublicKey) string {
	h := sha256.Sum256([]byte(jwk(k)))
	return b64(h[:])
}

// DNSValue is the TXT record's value for a challenge's token.
func DNSValue(token string, k *ecdsa.PublicKey) string {
	h := sha256.Sum256([]byte(token + "." + Thumbprint(k)))
	return b64(h[:])
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (c *Client) discover(ctx context.Context) error {
	if c.dir.NewOrder != "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Directory, nil)
	if err != nil {
		return err
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the ACME directory answered %s", resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(&c.dir)
}

func (c *Client) freshNonce(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, c.dir.NewNonce, nil)
	if err != nil {
		return err
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	c.nonce = resp.Header.Get("Replay-Nonce")
	if c.nonce == "" {
		return errors.New("the ACME server gave no nonce")
	}
	return nil
}

// sign makes the JWS for a request; payload nil is POST-as-GET.
func (c *Client) sign(url string, payload any, withJWK bool) ([]byte, error) {
	var protected string
	if withJWK {
		protected = fmt.Sprintf(`{"alg":"ES256","jwk":%s,"nonce":%q,"url":%q}`, jwk(&c.Key.PublicKey), c.nonce, url)
	} else {
		protected = fmt.Sprintf(`{"alg":"ES256","kid":%q,"nonce":%q,"url":%q}`, c.kid, c.nonce, url)
	}
	pl := ""
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		pl = b64(b)
	}
	in := b64([]byte(protected)) + "." + pl
	h := sha256.Sum256([]byte(in))
	r, s, err := ecdsa.Sign(rand.Reader, c.Key, h[:])
	if err != nil {
		return nil, err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return json.Marshal(map[string]string{"protected": b64([]byte(protected)), "payload": pl, "signature": b64(sig)})
}

// post sends a signed request, once more on a stale nonce; out, if not nil, gets the JSON body.
func (c *Client) post(ctx context.Context, url string, payload any, withJWK bool, out any) (*http.Response, []byte, error) {
	for try := 0; ; try++ {
		if c.nonce == "" {
			if err := c.freshNonce(ctx); err != nil {
				return nil, nil, err
			}
		}
		body, err := c.sign(url, payload, withJWK)
		if err != nil {
			return nil, nil, err
		}
		c.nonce = ""
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Content-Type", "application/jose+json")
		resp, err := c.http().Do(req)
		if err != nil {
			return nil, nil, err
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if err != nil {
			return nil, nil, err
		}
		c.nonce = resp.Header.Get("Replay-Nonce")
		if resp.StatusCode >= 400 {
			var p Problem
			json.Unmarshal(b, &p)
			if p.Type == "urn:ietf:params:acme:error:badNonce" && try == 0 {
				continue
			}
			if p.Type == "" {
				p.Type, p.Status = resp.Status, resp.StatusCode
			}
			return resp, b, &p
		}
		if out != nil && len(b) > 0 && strings.Contains(resp.Header.Get("Content-Type"), "json") {
			if err := json.Unmarshal(b, out); err != nil {
				return resp, b, err
			}
		}
		return resp, b, nil
	}
}

// Register makes the account, or finds it if the key has one already.
func (c *Client) Register(ctx context.Context, email string) error {
	if err := c.discover(ctx); err != nil {
		return err
	}
	acct := map[string]any{"termsOfServiceAgreed": true}
	if email != "" {
		acct["contact"] = []string{"mailto:" + email}
	}
	resp, _, err := c.post(ctx, c.dir.NewAccount, acct, true, nil)
	if err != nil {
		return fmt.Errorf("making the account: %w", err)
	}
	c.kid = resp.Header.Get("Location")
	if c.kid == "" {
		return errors.New("the ACME server did not say the account's address")
	}
	return nil
}

type order struct {
	Status         string   `json:"status"`
	Authorizations []string `json:"authorizations"`
	Finalize       string   `json:"finalize"`
	Certificate    string   `json:"certificate"`
	Error          *Problem `json:"error"`
}

type authz struct {
	Status     string `json:"status"`
	Identifier struct {
		Value string `json:"value"`
	} `json:"identifier"`
	Challenges []struct {
		Type   string   `json:"type"`
		URL    string   `json:"url"`
		Token  string   `json:"token"`
		Status string   `json:"status"`
		Error  *Problem `json:"error"`
	} `json:"challenges"`
}

func (c *Client) wait() time.Duration {
	if c.Poll > 0 {
		return c.Poll
	}
	return 2 * time.Second
}

func (c *Client) sleep(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(c.wait()):
		return nil
	}
}

/* Obtain gets a certificate for one name, its key certKey: returns the
 * chain, PEM. Register first. */
func (c *Client) Obtain(ctx context.Context, name string, certKey crypto.Signer, solve Solver) ([]byte, error) {
	if c.kid == "" {
		return nil, errors.New("no account: Register first")
	}
	var o order
	resp, _, err := c.post(ctx, c.dir.NewOrder, map[string]any{
		"identifiers": []map[string]string{{"type": "dns", "value": name}},
	}, false, &o)
	if err != nil {
		return nil, fmt.Errorf("ordering: %w", err)
	}
	orderURL := resp.Header.Get("Location")
	for _, au := range o.Authorizations {
		if err := c.authorize(ctx, au, solve); err != nil {
			return nil, err
		}
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
	}, certKey)
	if err != nil {
		return nil, err
	}
	if _, _, err := c.post(ctx, o.Finalize, map[string]string{"csr": b64(csr)}, false, &o); err != nil {
		return nil, fmt.Errorf("finishing the order: %w", err)
	}
	for i := 0; o.Status != "valid"; i++ {
		if o.Status == "invalid" || i > 60 {
			if o.Error != nil {
				return nil, fmt.Errorf("the order failed: %w", o.Error)
			}
			return nil, fmt.Errorf("the order is %s", o.Status)
		}
		if err := c.sleep(ctx); err != nil {
			return nil, err
		}
		if _, _, err := c.post(ctx, orderURL, nil, false, &o); err != nil {
			return nil, err
		}
	}
	_, chain, err := c.post(ctx, o.Certificate, nil, false, nil)
	if err != nil {
		return nil, fmt.Errorf("fetching the certificate: %w", err)
	}
	if blk, _ := pem.Decode(chain); blk == nil || blk.Type != "CERTIFICATE" {
		return nil, errors.New("what came back is not a certificate")
	}
	return chain, nil
}

func (c *Client) authorize(ctx context.Context, url string, solve Solver) error {
	var a authz
	if _, _, err := c.post(ctx, url, nil, false, &a); err != nil {
		return err
	}
	if a.Status == "valid" {
		return nil // proved recently
	}
	for _, ch := range a.Challenges {
		if ch.Type != "dns-01" {
			continue
		}
		// The name is the authorization's; the record goes under it.
		fqdn := "_acme-challenge." + strings.TrimPrefix(a.Identifier.Value, "*.")
		value := DNSValue(ch.Token, &c.Key.PublicKey)
		if err := solve.Present(ctx, fqdn, value); err != nil {
			return fmt.Errorf("the DNS record for the challenge: %w", err)
		}
		defer solve.CleanUp(context.Background(), fqdn, value)
		if _, _, err := c.post(ctx, ch.URL, map[string]any{}, false, nil); err != nil {
			return fmt.Errorf("answering the challenge: %w", err)
		}
		for i := 0; ; i++ {
			if err := c.sleep(ctx); err != nil {
				return err
			}
			if _, _, err := c.post(ctx, url, nil, false, &a); err != nil {
				return err
			}
			switch a.Status {
			case "valid":
				return nil
			case "invalid":
				for _, x := range a.Challenges {
					if x.Type == "dns-01" && x.Error != nil {
						return fmt.Errorf("the challenge failed: %w", x.Error)
					}
				}
				return errors.New("the challenge failed")
			}
			if i > 60 {
				return errors.New("the challenge was not decided in two minutes")
			}
		}
	}
	return errors.New("the ACME server offered no DNS challenge")
}
