package relay

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log"
	"net"
	"sync"
	"time"
)

/* Client is a panel's side of the relay: it stays connected, and hands
 * over each connection the relay passes on (to Put), and asks the relay
 * for another panel (DialPanel). */
type Client struct {
	Relay    string // the relay's name
	Port     string // its port; "443" if empty
	Identity tls.Certificate
	// Roots checks the relay's certificate: nil, the system's.
	Roots *x509.CertPool
	// Dial makes the TCP connection: nil, net.Dialer's.
	Dial   func(ctx context.Context, network, addr string) (net.Conn, error)
	Logger *log.Logger

	mu      sync.Mutex
	status  Status
	current net.Conn
	kick    chan struct{}
	// wmu: one writer on the control connection at a time.
	wmu sync.Mutex
	// blocks: addresses this panel asked the relay to drop, and until when;
	// said again at each connection, so a relay started again keeps them.
	blocks map[string]time.Time
}

// Status is the client's state, for the page.
type Status struct {
	Connected bool      `json:"connected"`
	Since     time.Time `json:"since,omitzero"`
	Problem   string    `json:"problem,omitempty"`
	// Outside is the relay's word that it passes connections from outside.
	Outside bool `json:"outside"`
	// Held is the relay's word that its keeper switched From outside off for this panel (1.166.0).
	Held string `json:"held,omitempty"`
}

func (c *Client) logf(format string, args ...any) {
	if c.Logger != nil {
		c.Logger.Printf(format, args...)
	}
}

// connect meets the relay as this panel.
func (c *Client) connect(ctx context.Context) (*lineConn, error) {
	port := c.Port
	if port == "" {
		port = "443"
	}
	dial := c.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	}
	raw, err := dial(ctx, "tcp", net.JoinHostPort(c.Relay, port))
	if err != nil {
		return nil, err
	}
	tc := tls.Client(raw, &tls.Config{
		ServerName:             c.Relay,
		RootCAs:                c.Roots,
		Certificates:           []tls.Certificate{c.Identity},
		MinVersion:             tls.VersionTLS13,
		NextProtos:             []string{ALPN},
		SessionTicketsDisabled: true,
	})
	tc.SetDeadline(time.Now().Add(deadline))
	if err := tc.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, err
	}
	if tc.ConnectionState().NegotiatedProtocol != ALPN {
		tc.Close()
		return nil, errors.New(c.Relay + " is not a panel relay")
	}
	return newLineConn(tc), nil
}

// ask sends a hello and reads the answer.
func (c *Client) ask(ctx context.Context, h Hello) (*lineConn, error) {
	lc, _, err := c.askReply(ctx, h)
	return lc, err
}

// askReply is ask, with the answer.
func (c *Client) askReply(ctx context.Context, h Hello) (*lineConn, Reply, error) {
	lc, err := c.connect(ctx)
	if err != nil {
		return nil, Reply{}, err
	}
	var r Reply
	if err := writeJSON(lc, h); err != nil {
		lc.Close()
		return nil, r, err
	}
	if err := lc.readJSON(&r); err != nil {
		lc.Close()
		return nil, r, err
	}
	if !r.OK {
		lc.Close()
		if r.Problem == "" {
			r.Problem = "the relay refused"
		}
		return nil, r, errors.New(r.Problem)
	}
	return lc, r, nil
}

// Join joins the relay as name, with a join code.
func (c *Client) Join(ctx context.Context, code, name string) error {
	lc, err := c.ask(ctx, Hello{Op: "join", Code: NormalizeCode(code), Name: CleanName(name)})
	if err == nil {
		lc.Close()
	}
	return err
}

// Leave tells the relay this panel is gone.
func (c *Client) Leave(ctx context.Context) error {
	lc, err := c.ask(ctx, Hello{Op: "leave"})
	if err == nil {
		lc.Close()
	}
	return err
}

// Panels is the other panels connected to the relay now.
func (c *Client) Panels(ctx context.Context) ([]Peer, error) {
	lc, err := c.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer lc.Close()
	var r Reply
	if err := writeJSON(lc, Hello{Op: "panels"}); err != nil {
		return nil, err
	}
	if err := lc.readJSON(&r); err != nil {
		return nil, err
	}
	if !r.OK {
		return nil, errors.New(r.Problem)
	}
	return r.Panels, nil
}

// DialPanel is a connection to another panel through the relay, for the fleet.
func (c *Client) DialPanel(ctx context.Context, name string) (net.Conn, error) {
	lc, err := c.ask(ctx, Hello{Op: "dial", Name: CleanName(name)})
	if err != nil {
		return nil, err
	}
	lc.SetDeadline(time.Time{})
	return lc, nil
}

// say writes one line on the control connection.
func (c *Client) say(lc net.Conn, v Say) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	lc.SetWriteDeadline(time.Now().Add(deadline))
	return writeJSON(lc, v)
}

/* Block asks the relay to drop an address before it reaches this panel,
 * until a time (1.153.0, decision 250); kept, and said again whenever the
 * connection is made again. */
func (c *Client) Block(host string, until time.Time) {
	c.mu.Lock()
	if c.blocks == nil {
		c.blocks = map[string]time.Time{}
	}
	c.blocks[host] = until
	cur := c.current
	c.mu.Unlock()
	if cur != nil {
		c.say(cur, Say{Block: host, Until: until.Unix()})
	}
}

// Unblock lets an address through again.
func (c *Client) Unblock(host string) {
	c.mu.Lock()
	delete(c.blocks, host)
	cur := c.current
	c.mu.Unlock()
	if cur != nil {
		c.say(cur, Say{Unblock: host})
	}
}

// Status is how it is now.
func (c *Client) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.status
}

// Kick drops the connection to the relay and makes it again at once: after the outside switch changed.
func (c *Client) Kick() {
	c.mu.Lock()
	if c.kick == nil {
		c.kick = make(chan struct{}, 1)
	}
	cur := c.current
	c.mu.Unlock()
	select {
	case c.kick <- struct{}{}:
	default:
	}
	if cur != nil {
		cur.Close()
	}
}

/* Run stays connected until ctx ends: name and outside are read at each
 * connection, put is given each connection the relay passes on. */
func (c *Client) Run(ctx context.Context, name func() string, outside func() bool, put func(*Conn)) {
	c.mu.Lock()
	if c.kick == nil {
		c.kick = make(chan struct{}, 1)
	}
	kick := c.kick
	c.mu.Unlock()
	wait := 2 * time.Second
	for ctx.Err() == nil {
		on := outside()
		lc, r, err := c.askReply(ctx, Hello{Op: "control", Name: name(), Outside: on})
		if err != nil {
			c.mu.Lock()
			if c.status.Problem != err.Error() {
				c.logf("relay %s: %v", c.Relay, err)
			}
			c.status = Status{Problem: err.Error()}
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-kick:
				wait = 2 * time.Second
			case <-time.After(wait):
				if wait *= 2; wait > time.Minute {
					wait = time.Minute
				}
			}
			continue
		}
		wait = 2 * time.Second
		c.mu.Lock()
		c.status = Status{Connected: true, Since: time.Now().UTC(), Outside: on && r.Held == "", Held: r.Held}
		c.current = lc
		var again []Say
		for h, until := range c.blocks {
			if time.Now().Before(until) {
				again = append(again, Say{Block: h, Until: until.Unix()})
			} else {
				delete(c.blocks, h)
			}
		}
		c.mu.Unlock()
		for _, sy := range again {
			c.say(lc, sy)
		}
		c.logf("relay %s: connected (from outside: %v)", c.Relay, on)
		stop := context.AfterFunc(ctx, func() { lc.Close() })
		lc.SetDeadline(time.Time{})
		for {
			lc.SetReadDeadline(time.Now().Add(3 * time.Minute))
			var o Open
			if err := lc.readJSON(&o); err != nil {
				break
			}
			if o.Ping {
				if c.say(lc, Say{Ping: true}) != nil {
					break
				}
				continue
			}
			if o.Open != "" && (o.Kind == KindOutside || o.Kind == KindSite) {
				go c.data(ctx, o, put)
			}
		}
		stop()
		lc.Close()
		c.mu.Lock()
		c.current = nil
		c.status = Status{Problem: "the connection to the relay ended; making it again"}
		c.mu.Unlock()
		select {
		case <-kick:
		default:
		}
		if ctx.Err() == nil {
			c.logf("relay %s: disconnected", c.Relay)
		}
	}
}

func (c *Client) data(ctx context.Context, o Open, put func(*Conn)) {
	lc, err := c.connect(ctx)
	if err != nil {
		return
	}
	if err := writeJSON(lc, Hello{Op: "data", ID: o.Open}); err != nil {
		lc.Close()
		return
	}
	lc.SetDeadline(time.Time{})
	put(&Conn{Conn: lc, Kind: o.Kind, From: o.From})
}

/* Conn is a connection the relay passed on: from outside, with the
 * browser's address; or from another panel, with its name. */
type Conn struct {
	net.Conn
	Kind, From string
}

func (c *Conn) RemoteAddr() net.Addr { return Addr{Kind: c.Kind, From: c.From} }
func (c *Conn) LocalAddr() net.Addr  { return Addr{Kind: c.Kind, Local: true} }

// Addr is where a relayed connection came from, or that it was relayed.
type Addr struct {
	Kind, From string
	Local      bool
}

func (Addr) Network() string { return "relay" }

/* String is a browser's own address, so what logs and limits by address
 * sees the browser rather than the relay; another panel's is relay:<name>. */
func (a Addr) String() string {
	if a.Local {
		return "relay:" + a.Kind
	}
	if a.Kind == KindOutside {
		return a.From
	}
	return "relay:" + a.From
}

// Listener hands relayed connections to a server's Serve.
type Listener struct {
	ch     chan net.Conn
	done   chan struct{}
	closed sync.Once
}

func NewListener() *Listener {
	return &Listener{ch: make(chan net.Conn), done: make(chan struct{})}
}

// Put gives the server a connection, or closes it if the listener is closed.
func (l *Listener) Put(c net.Conn) {
	select {
	case l.ch <- c:
	case <-l.done:
		c.Close()
	}
}

func (l *Listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *Listener) Close() error {
	l.closed.Do(func() { close(l.done) })
	return nil
}

func (l *Listener) Addr() net.Addr { return Addr{Kind: "listener", Local: true} }
