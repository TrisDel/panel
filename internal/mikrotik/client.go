/* Package mikrotik is the panel's side of a MikroTik access point (1.194.0;
 * design/appliances.md, decisions 384-387): RouterOS's REST API, reached
 * over HTTPS with the AP's own certificate pinned.
 *
 * # WHAT THE PANEL DOES WITH AN AP
 *
 * It reads it -- its name, model and RouterOS version, its Wi-Fi networks
 * and the devices on them with their signal -- and changes a network's
 * name, password and channel, and switches one on or off. Everything else
 * on the AP stays its owner's: the panel's account there may read and
 * write, and nothing it sends touches more than the Wi-Fi interface it
 * was asked to change.
 *
 * # HOW IT GETS IN
 *
 * Once, with the AP's admin login, typed by the person adding it
 * (Bootstrap): the panel makes a certificate on the AP and switches its
 * HTTPS service on with it, unless HTTPS already answers; it makes a user
 * group and a user "panel" with a long random password, allowed to log in
 * only from the address the panel reached the AP from; and it pins the
 * certificate. The admin password is used for those calls and then
 * forgotten: it is in no file and no log.
 *
 * RouterOS answers REST over plain HTTP too, from 7.9, and most APs come
 * with only that on. Bootstrap uses it when HTTPS does not answer -- the
 * admin password crosses the home network once, in the clear -- and never
 * again: from then on everything is HTTPS, to the certificate pinned. The
 * certificate's fingerprint is read from the AP over the same session the
 * password went over, so a pin is exactly as trustworthy as that one
 * session was.
 *
 * # THE API
 *
 * GET reads (print), PUT adds, PATCH sets, DELETE removes, POST runs a
 * command; every value comes back as a string. An error is a status and
 * {"error":404,"message":"Not Found","detail":"no such command"}.
 */
package mikrotik

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Error is RouterOS refusing a call: its status and what it said.
type Error struct {
	Status  int
	Message string
	Detail  string
}

func (e *Error) Error() string {
	s := strings.TrimSpace(e.Message)
	if e.Detail != "" {
		if s != "" {
			s += ": "
		}
		s += e.Detail
	}
	if s == "" {
		s = http.StatusText(e.Status)
	}
	return "the access point said " + strconv.Itoa(e.Status) + " " + s
}

// IsStatus reports whether err is RouterOS answering with status.
func IsStatus(err error, status int) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == status
}

// ErrPin is an AP answering with a certificate other than the one pinned.
var ErrPin = errors.New("the access point answered with a certificate other than the one the panel knows: " +
	"it was reset, or something else answers at its address")

/* ParseAddr is an AP's address as a person types it: an IP address, with
 * a port or without. A name is refused: the broker resolves nothing (its
 * sandbox has no resolver), and an AP's address had better not move -- a
 * reservation on the DHCP page keeps it. */
func ParseAddr(s string) (netip.Addr, uint16, error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	s = strings.TrimSuffix(s, "/")
	if ap, err := netip.ParseAddrPort(s); err == nil {
		if ap.Port() == 0 {
			return netip.Addr{}, 0, fmt.Errorf("%q: the port cannot be 0", s)
		}
		return usable(ap.Addr(), ap.Port(), s)
	}
	a, err := netip.ParseAddr(strings.Trim(s, "[]"))
	if err != nil {
		return netip.Addr{}, 0, fmt.Errorf("%q is not an IP address: type the access point's address, such as 192.168.1.2", s)
	}
	return usable(a, 0, s)
}

func usable(a netip.Addr, port uint16, s string) (netip.Addr, uint16, error) {
	a = a.Unmap()
	if a.IsUnspecified() || a.IsMulticast() || a.IsLoopback() || a.Zone() != "" {
		return netip.Addr{}, 0, fmt.Errorf("%q is not an access point's address", s)
	}
	return a, port, nil
}

// HostPort is an address and port as a URL's host.
func HostPort(a netip.Addr, port uint16) string {
	return netip.AddrPortFrom(a, port).String()
}

// Fingerprint is a certificate's pin: SHA-256 of its DER, in lower-case hex.
func Fingerprint(der []byte) string {
	h := sha256.Sum256(der)
	return hex.EncodeToString(h[:])
}

// normPin is a fingerprint as RouterOS or a person may write it: colons, case.
func normPin(s string) string {
	return strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(strings.TrimSpace(s)))
}

// Client is one AP, reached as one user.
type Client struct {
	// Base is "https://192.168.1.2" or "http://192.168.1.2:8080", no path.
	Base string
	User string
	Pass string
	/* Pin is the certificate's Fingerprint. Empty only during Bootstrap,
	 * which records what it was shown instead (Seen). */
	Pin string

	http *http.Client

	mu    sync.Mutex
	seen  string     // the fingerprint the last TLS connection presented
	name  string     // and its certificate's common name
	local netip.Addr // the panel's own address on the last connection
}

/* NewClient is a client for base as user, its certificate pinned (pin
 * ""; only Bootstrap: anything is accepted and recorded). */
func NewClient(base, user, pass, pin string) *Client {
	c := &Client{Base: strings.TrimSuffix(base, "/"), User: user, Pass: pass, Pin: normPin(pin)}
	tr := &http.Transport{
		Proxy: nil, // the AP is on the home network; a proxy in the environment is not for it
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			d := net.Dialer{Timeout: 8 * time.Second}
			conn, err := d.DialContext(ctx, network, addr)
			if err == nil {
				if la, ok := conn.LocalAddr().(*net.TCPAddr); ok {
					if a, ok := netip.AddrFromSlice(la.IP); ok {
						c.mu.Lock()
						c.local = a.Unmap()
						c.mu.Unlock()
					}
				}
			}
			return conn, err
		},
		TLSClientConfig: &tls.Config{
			/* Not the system's CAs: an AP's certificate is its own,
			 * signed by itself. The pin is the whole of the check. */
			InsecureSkipVerify: true,
			MinVersion:         tls.VersionTLS12,
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return ErrPin
				}
				got := Fingerprint(cs.PeerCertificates[0].Raw)
				c.mu.Lock()
				c.seen, c.name = got, cs.PeerCertificates[0].Subject.CommonName
				pin := c.Pin
				c.mu.Unlock()
				if pin != "" && got != pin {
					return ErrPin
				}
				return nil
			},
		},
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: 70 * time.Second, // RouterOS's own limit on a call is 60 seconds
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       30 * time.Second,
	}
	c.http = &http.Client{Transport: tr, Timeout: 75 * time.Second,
		// An AP does not redirect its API; following one would send the login elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return c
}

// Seen is the fingerprint of the certificate the last HTTPS connection presented.
func (c *Client) Seen() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seen
}

// SeenName is the common name of the certificate the last HTTPS connection presented.
func (c *Client) SeenName() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.name
}

// Local is the panel's address on the last connection: where the AP sees it from.
func (c *Client) Local() netip.Addr {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.local
}

// Close lets the connections go.
func (c *Client) Close() { c.http.CloseIdleConnections() }

// pinned: the pin, read under the lock (Bootstrap sets it once it knows it).
func (c *Client) setPin(pin string) {
	c.mu.Lock()
	c.Pin = normPin(pin)
	c.mu.Unlock()
	c.http.CloseIdleConnections()
}

/* Do calls the API: method, a path under /rest ("/system/identity"), a
 * body (nil for none) and where to decode the answer (nil to drop it). */
func (c *Client) Do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+"/rest"+path, rd)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.User, c.Pass)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, ErrPin) {
			return ErrPin
		}
		return quiet(err, c.Pass)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		e := &Error{Status: resp.StatusCode}
		var m struct {
			Message string `json:"message"`
			Detail  string `json:"detail"`
		}
		if json.Unmarshal(b, &m) == nil {
			e.Message, e.Detail = m.Message, m.Detail
		}
		return e
	}
	if out == nil || len(bytes.TrimSpace(b)) == 0 {
		return nil
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("the access point's answer to %s %s could not be read: %w", method, path, err)
	}
	return nil
}

/* quiet is a transport error with nothing of the login in it: url.Error
 * carries the URL, which has none, but be sure. */
func quiet(err error, pass string) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if pass != "" && strings.Contains(err.Error(), pass) {
		return errors.New("the access point could not be reached")
	}
	return err
}

// Get reads a path into out.
func (c *Client) Get(ctx context.Context, path string, out any) error {
	return c.Do(ctx, http.MethodGet, path, nil, out)
}

// Item is one row of a RouterOS table: every value a string.
type Item map[string]string

/* Items reads a table. A row's values are strings, but a few are not
 * (a list, a number from an older RouterOS): those are kept as their JSON. */
func (c *Client) Items(ctx context.Context, path string) ([]Item, error) {
	var raw []map[string]json.RawMessage
	if err := c.Get(ctx, path, &raw); err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(raw))
	for _, r := range raw {
		it := Item{}
		for k, v := range r {
			var s string
			if json.Unmarshal(v, &s) == nil {
				it[k] = s
			} else {
				it[k] = strings.TrimSpace(string(v))
			}
		}
		out = append(out, it)
	}
	return out, nil
}

// One reads a path that answers one object (/system/identity).
func (c *Client) One(ctx context.Context, path string) (Item, error) {
	var raw map[string]json.RawMessage
	if err := c.Get(ctx, path, &raw); err != nil {
		return nil, err
	}
	it := Item{}
	for k, v := range raw {
		var s string
		if json.Unmarshal(v, &s) == nil {
			it[k] = s
		} else {
			it[k] = strings.TrimSpace(string(v))
		}
	}
	return it, nil
}

// Bool is RouterOS's "true"/"yes".
func (it Item) Bool(k string) bool {
	switch it[k] {
	case "true", "yes":
		return true
	}
	return false
}

/* Duration reads RouterOS's "1w2d3h4m5s" (and "250ms", "00:01:02") as
 * seconds. Anything else is 0. */
func Duration(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if strings.Count(s, ":") == 2 { // hh:mm:ss
		var h, m, sec int64
		if _, err := fmt.Sscanf(s, "%d:%d:%d", &h, &m, &sec); err == nil {
			return h*3600 + m*60 + sec
		}
		return 0
	}
	var total, n int64
	digits := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch >= '0' && ch <= '9':
			n = n*10 + int64(ch-'0')
			digits = true
		case !digits:
			return 0
		default:
			mult := int64(0)
			switch ch {
			case 'w':
				mult = 7 * 86400
			case 'd':
				mult = 86400
			case 'h':
				mult = 3600
			case 'm':
				if i+1 < len(s) && s[i+1] == 's' { // milliseconds: none of a second's worth
					i++
					n, digits = 0, false
					continue
				}
				mult = 60
			case 's':
				mult = 1
			case '.': // "1.5s": the fraction dropped
				for i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9' {
					i++
				}
				continue
			default:
				return 0
			}
			total += n * mult
			n, digits = 0, false
		}
	}
	return total
}

/* itemID is a row's .id ("*1A") as it goes in a path (1.210.5). Go's
 * url.PathEscape writes the star as %2A, and RouterOS's REST server
 * doesn't read that back: "400 Bad Request: missing or invalid resource
 * identifier", to every change of a row by its id -- the operator's first
 * access point, at removing a certificate and then at switching HTTPS on.
 * The star is fine in a path as it is. */
func itemID(id string) string {
	return strings.ReplaceAll(url.PathEscape(id), "%2A", "*")
}
