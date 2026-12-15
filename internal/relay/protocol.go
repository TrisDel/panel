/* Package relay is panel-relay and a panel's side of it (1.151.0;
 * design/appliances.md, decisions 234-243).
 *
 * The relay is a small program on a VPS. Panels connect OUT to it, so no
 * port is opened at home, and it passes on connections it cannot read:
 *
 *   - From outside (decision 240): a browser asks the VPS for a panel's
 *     name (the relay made that name's public record, decision 242). The
 *     relay reads only the name the browser asked for -- the TLS
 *     ClientHello's server name -- and hands the whole connection, still
 *     encrypted, to that panel. Only for a panel whose From outside is on.
 *   - Sites to each other (decision 238): a panel asks the relay for
 *     another panel by name; the relay joins the two, and the panels speak
 *     their own fleet TLS inside, each pinning the other's key as on a LAN.
 *
 * # THE WIRE
 *
 * Everything is on the relay's port 443. A connection asking for the
 * relay's own name is the relay's: TLS 1.3 with the relay's certificate,
 * and the panel's fleet identity as its client certificate -- which is how
 * the relay knows which panel it is. The panel then sends one JSON line:
 *
 *   {"op":"join","code":...,"name":...}  joining, with a join code
 *   {"op":"control","name":...,"outside":bool}
 *                                        staying connected: the relay sends
 *                                        {"open":id,"kind":...,"from":...}
 *                                        for each connection to hand over,
 *                                        and pings; the panel pings back
 *   {"op":"data","id":...}               a connection asked for by "open":
 *                                        what follows is the connection
 *   {"op":"dial","name":...}             another panel, for the fleet
 *   {"op":"panels"}                      the other panels connected now
 *   {"op":"leave"}                       leaving
 *
 * On the control connection the panel says "ping" back, and may say
 * {"block":address,"until":unix} or {"unblock":address}: an address the
 * relay then drops, for that panel, before it is passed on.
 *
 * and gets one back, {"ok":true} or {"problem":"..."} (data has none: the
 * relay starts passing bytes). One connection per connection carried,
 * rather than many in one: TCP keeps each one's pace, and nothing here has
 * to. A connection asking for any other name is a browser's, passed on as
 * it is, ClientHello included. */
package relay

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"regexp"
	"strings"
	"time"
)

// ALPN is the protocol a panel asks the relay for.
const ALPN = "panel-relay/1"

// maxLine is the longest line either side sends.
const maxLine = 4096

// Hello is a panel's first line.
type Hello struct {
	Op      string `json:"op"`
	Code    string `json:"code,omitempty"`
	Name    string `json:"name,omitempty"`
	Outside bool   `json:"outside,omitempty"`
	ID      string `json:"id,omitempty"`
}

// Reply is the relay's answer to it.
type Reply struct {
	OK      bool   `json:"ok,omitempty"`
	Problem string `json:"problem,omitempty"`
	Name    string `json:"name,omitempty"`
	// Panels is the others connected, for "panels".
	Panels []Peer `json:"panels,omitempty"`
	/* Held, on a control connection asking for From outside: the relay's
	 * keeper has switched it off for this panel (1.166.0), so the panel is
	 * connected but not reached from outside, and this says why. */
	Held string `json:"held,omitempty"`
}

// HeldWords is what the relay says of From outside switched off by its keeper.
const HeldWords = "From outside is switched off for this panel on the relay, by whoever keeps it"

// Peer is another panel connected to the relay: its name, and its key.
type Peer struct {
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
}

// Open is the relay asking a connected panel for a data connection.
type Open struct {
	Open string `json:"open,omitempty"` // the id
	Kind string `json:"kind,omitempty"` // KindOutside or KindSite
	From string `json:"from,omitempty"` // the browser's address, or the other panel's name
	Ping bool   `json:"ping,omitempty"`
}

/* Say is what a connected panel sends on its control connection: a ping
 * back, or an address to drop before it reaches the panel -- one that
 * keeps failing to sign in (1.153.0, decision 250) -- until a time, or no
 * longer. */
type Say struct {
	Ping    bool   `json:"ping,omitempty"`
	Block   string `json:"block,omitempty"`
	Until   int64  `json:"until,omitempty"` // Unix seconds
	Unblock string `json:"unblock,omitempty"`
}

const (
	KindOutside = "outside"
	KindSite    = "site"
)

var nameRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// ValidName says a name is one a panel or the relay can be reached by.
func ValidName(name string) bool { return len(name) <= 253 && nameRE.MatchString(name) }

// CleanName lowercases a name and drops a trailing dot.
func CleanName(name string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
}

// lineConn reads lines without reading past them into what follows.
type lineConn struct {
	net.Conn
	r *bufio.Reader
}

func newLineConn(c net.Conn) *lineConn { return &lineConn{Conn: c, r: bufio.NewReaderSize(c, maxLine)} }

func (l *lineConn) Read(p []byte) (int, error) { return l.r.Read(p) }

func (l *lineConn) readJSON(v any) error {
	line, err := l.r.ReadSlice('\n')
	if err != nil {
		if errors.Is(err, bufio.ErrBufferFull) {
			return errors.New("a line too long")
		}
		return err
	}
	return json.Unmarshal(line, v)
}

func writeJSON(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

/* peekName reads a connection's TLS ClientHello far enough to know the
 * name it asks for, and returns what it read, to be sent on first: the
 * connection is passed on untouched. Go's own TLS server reads it, so a
 * malformed hello is refused by the parser everything else trusts. */
func peekName(c net.Conn) (string, []byte, error) {
	rc := &recording{Conn: c}
	var name string
	var seen bool
	err := tls.Server(rc, &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		name, seen = h.ServerName, true
		return nil, errPeeked
	}}).Handshake()
	if !seen {
		if err == nil {
			err = errors.New("no ClientHello")
		}
		return "", nil, err
	}
	return CleanName(name), rc.buf.Bytes(), nil
}

var errPeeked = errors.New("peeked")

// recording keeps what was read, and writes nothing (an alert, here).
type recording struct {
	net.Conn
	buf bytes.Buffer
}

func (r *recording) Read(p []byte) (int, error) {
	n, err := r.Conn.Read(p)
	r.buf.Write(p[:n])
	return n, err
}

func (r *recording) Write(p []byte) (int, error) { return len(p), nil }

// replay reads what was already read, then the rest.
type replay struct {
	net.Conn
	r io.Reader
}

func (p *replay) Read(b []byte) (int, error) { return p.r.Read(b) }

func withReplay(c net.Conn, first []byte) net.Conn {
	return &replay{Conn: c, r: io.MultiReader(bytes.NewReader(first), c)}
}

/* splice passes bytes both ways until either side ends, then closes
 * both: a connection half gone is gone. */
func splice(a, b net.Conn) {
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		io.Copy(dst, src)
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
	a.Close()
	b.Close()
	<-done
}

// deadline is how long a hello or an answer may take.
const deadline = 15 * time.Second
