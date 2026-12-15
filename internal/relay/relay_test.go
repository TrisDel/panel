package relay

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/fleet"
)

// testCA signs certificates for names, as Let's Encrypt would.
type testCA struct {
	key  *ecdsa.PrivateKey
	cert *x509.Certificate
	pool *x509.CertPool
}

func newTestCA(t *testing.T) *testCA {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(c)
	return &testCA{key: k, cert: c, pool: pool}
}

func (ca *testCA) issue(t *testing.T, name string) tls.Certificate {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &k.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}
}

type fakeRecords struct {
	mu     sync.Mutex
	points map[string]bool
	fail   bool
}

func (f *fakeRecords) Point(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("Cloudflare: no")
	}
	f.points[name] = true
	return nil
}

func (f *fakeRecords) Unpoint(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.points, name)
	return nil
}

func (f *fakeRecords) has(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.points[name]
}

type fixture struct {
	ca      *testCA
	srv     *Server
	addr    string
	records *fakeRecords
}

func newFixture(t *testing.T, tweak ...func(*Server)) *fixture {
	ca := newTestCA(t)
	relayCert := ca.issue(t, "relay.example.com")
	rec := &fakeRecords{points: map[string]bool{}}
	srv := &Server{Name: "relay.example.com",
		Certificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &relayCert, nil },
		Store:       &Store{Dir: t.TempDir()}, Records: rec, Ping: 50 * time.Millisecond,
		Logger: log.New(io.Discard, "", 0)}
	for _, f := range tweak {
		f(srv)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(srv.Close)
	return &fixture{ca: ca, srv: srv, addr: ln.Addr().String(), records: rec}
}

// dial reaches the relay whatever the name: the DNS, as the relay made it.
func (f *fixture) dial(ctx context.Context, network, _ string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, f.addr)
}

type panel struct {
	id     *fleet.Identity
	client *Client
	ln     *Listener
	name   string
	out    bool
	mu     sync.Mutex
}

func (f *fixture) panel(t *testing.T, name string) *panel {
	id, err := fleet.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &panel{id: id, name: name, ln: NewListener(),
		client: &Client{Relay: "relay.example.com", Identity: id.Cert, Roots: f.ca.pool, Dial: f.dial,
			Logger: log.New(io.Discard, "", 0)}}
}

func (p *panel) outside() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.out }

func (p *panel) run(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go p.client.Run(ctx, func() string { return p.name }, p.outside, func(c *Conn) { p.ln.Put(c) })
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("waited for %s", what)
}

/* A panel joins with a code, once; its name is its own; it stays
 * connected; and leaving takes it away (decisions 238, 239). */
func TestAPanelJoinsWithACodeOnce(t *testing.T) {
	f := newFixture(t)
	home := f.panel(t, "home.example.com")
	ctx := context.Background()
	if err := home.client.Join(ctx, "ABCD-EFGH-JKMN-PQRT", home.name); err == nil || !strings.Contains(err.Error(), "not a join code") {
		t.Errorf("a made-up code: %v", err)
	}
	code, _ := f.srv.Store.NewCode("")
	// As typed: lower case, spaces for dashes.
	if err := home.client.Join(ctx, strings.ToLower(strings.ReplaceAll(code, "-", " ")), "Home.Example.com."); err != nil {
		t.Fatal(err)
	}
	other := f.panel(t, "home.example.com")
	if err := other.client.Join(ctx, code, "else.example.com"); err == nil || !strings.Contains(err.Error(), "not a join code") {
		t.Errorf("a code used twice: %v", err)
	}
	// A day old: no longer.
	old, _ := f.srv.Store.NewCode("")
	f.srv.Store.Now = func() time.Time { return time.Now().Add(CodeTTL + time.Minute) }
	if err := other.client.Join(ctx, old, "else.example.com"); err == nil || !strings.Contains(err.Error(), "not a join code") {
		t.Errorf("a code a day old: %v", err)
	}
	f.srv.Store.Now = nil
	code2, _ := f.srv.Store.NewCode("")
	if err := other.client.Join(ctx, code2, other.name); err == nil || !strings.Contains(err.Error(), "panel-relay remove home.example.com") {
		t.Errorf("a name taken: %v", err)
	}
	// Not joined: no staying connected, and why.
	other.run(t)
	waitFor(t, "the refusal", func() bool { return strings.Contains(other.client.Status().Problem, "not joined") })
	home.run(t)
	waitFor(t, "connected", func() bool { return home.client.Status().Connected })
	if !f.srv.Connected()["home.example.com"] {
		t.Error("the relay does not have it")
	}
	// Renamed since it joined: told to join again.
	renamed := f.panel(t, "")
	renamed.client = home.client
	renamed.name = "house.example.com"
	if _, err := home.client.ask(ctx, Hello{Op: "control", Name: renamed.name}); err == nil || !strings.Contains(err.Error(), "join again") {
		t.Errorf("renamed: %v", err)
	}
	// Leaving with From outside on takes its record away.
	f.srv.Store.SetOutside(home.id.Fingerprint, true)
	f.records.Point(ctx, "home.example.com")
	if err := home.client.Leave(ctx); err != nil {
		t.Fatal(err)
	}
	if f.records.has("home.example.com") {
		t.Error("its record stayed after it left")
	}
	if _, ok := f.srv.Store.ByName("home.example.com"); ok {
		t.Error("still admitted after leaving")
	}
	waitFor(t, "dropped", func() bool { return !f.srv.Connected()["home.example.com"] })
}

// browse is a browser asking the relay for name; it reads one line back.
func (f *fixture) browse(t *testing.T, name string) (string, error) {
	c, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", f.addr, &tls.Config{ServerName: name, RootCAs: f.ca.pool})
	if err != nil {
		return "", err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	io.WriteString(c, "hello\n")
	return bufio.NewReader(c).ReadString('\n')
}

/* From outside: a browser asking for the panel's name reaches the panel,
 * end to end, only while its From outside is on; the relay points the
 * name and takes it away; the browser's own address is what the panel
 * sees (decisions 238, 240, 242). */
func TestABrowserReachesAPanelOnlyWhenItIsOn(t *testing.T) {
	f := newFixture(t)
	home := f.panel(t, "home.example.com")
	code, _ := f.srv.Store.NewCode("")
	if err := home.client.Join(context.Background(), code, home.name); err != nil {
		t.Fatal(err)
	}
	// The panel's web server, with its own certificate for its name.
	web := f.ca.issue(t, "home.example.com")
	from := make(chan string, 4)
	go func() {
		tl := tls.NewListener(home.ln, &tls.Config{Certificates: []tls.Certificate{web}})
		for {
			c, err := tl.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadString('\n')
				from <- c.RemoteAddr().String() + " " + c.LocalAddr().String()
				io.WriteString(c, "panel: "+line)
			}(c)
		}
	}()
	home.run(t)
	waitFor(t, "connected", func() bool { return home.client.Status().Connected })
	if _, err := f.browse(t, "home.example.com"); err == nil {
		t.Error("reached from outside while it is off")
	}
	if f.records.has("home.example.com") {
		t.Error("pointed while off")
	}
	home.mu.Lock()
	home.out = true
	home.mu.Unlock()
	home.client.Kick()
	waitFor(t, "on", func() bool { return home.client.Status().Outside && home.client.Status().Connected })
	if !f.records.has("home.example.com") {
		t.Error("not pointed when switched on")
	}
	got, err := f.browse(t, "home.example.com")
	if err != nil || got != "panel: hello\n" {
		t.Fatalf("from outside: %q %v", got, err)
	}
	if seen := <-from; !strings.HasPrefix(seen, "127.0.0.1:") || !strings.HasSuffix(seen, " relay:outside") {
		t.Errorf("the panel saw %q", seen)
	}
	if _, err := f.browse(t, "nothere.example.com"); err == nil {
		t.Error("a name nobody has was answered")
	}
	home.mu.Lock()
	home.out = false
	home.mu.Unlock()
	home.client.Kick()
	waitFor(t, "off", func() bool { return !f.records.has("home.example.com") })
	waitFor(t, "connected again", func() bool { return home.client.Status().Connected && !home.client.Status().Outside })
	if _, err := f.browse(t, "home.example.com"); err == nil {
		t.Error("reached from outside after it was switched off")
	}
	// A record Cloudflare refuses: not on, and the panel is told why.
	f.records.mu.Lock()
	f.records.fail = true
	f.records.mu.Unlock()
	home.mu.Lock()
	home.out = true
	home.mu.Unlock()
	home.client.Kick()
	waitFor(t, "the refusal", func() bool { return strings.Contains(home.client.Status().Problem, "Cloudflare: no") })
	if p, _ := f.srv.Store.ByName("home.example.com"); p.Outside {
		t.Error("kept as on when it could not be pointed")
	}
}

/* Sites to each other: one panel reaches another by name through the
 * relay, and the second sees the first's name; a panel not joined is not
 * carried, and nor is one asking for a name nobody has (decision 238). */
func TestAPanelReachesAnotherThroughTheRelay(t *testing.T) {
	f := newFixture(t)
	home, office := f.panel(t, "home.example.com"), f.panel(t, "office.example.com")
	for _, p := range []*panel{home, office} {
		code, _ := f.srv.Store.NewCode("")
		if err := p.client.Join(context.Background(), code, p.name); err != nil {
			t.Fatal(err)
		}
		p.run(t)
	}
	waitFor(t, "both connected", func() bool { return len(f.srv.Connected()) == 2 })
	others, err := home.client.Panels(context.Background())
	if err != nil || len(others) != 1 || others[0].Name != "office.example.com" || others[0].Fingerprint != office.id.Fingerprint {
		t.Errorf("the others home sees: %+v %v", others, err)
	}
	if _, err := f.panel(t, "x.example.com").client.Panels(context.Background()); err == nil {
		t.Error("a panel that never joined was told who is connected")
	}
	got := make(chan string, 1)
	go func() {
		c, err := office.ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		line, _ := bufio.NewReader(c).ReadString('\n')
		got <- c.RemoteAddr().String() + " " + c.LocalAddr().String() + " " + line
		io.WriteString(c, "office: "+line)
	}()
	c, err := home.client.DialPanel(context.Background(), "office.example.com")
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(c, "hi\n")
	answer, _ := bufio.NewReader(c).ReadString('\n')
	c.Close()
	if answer != "office: hi\n" {
		t.Errorf("answer %q", answer)
	}
	if seen := <-got; seen != "relay:home.example.com relay:site hi\n" {
		t.Errorf("office saw %q", seen)
	}
	if _, err := home.client.DialPanel(context.Background(), "nobody.example.com"); err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Errorf("nobody: %v", err)
	}
	if _, err := home.client.DialPanel(context.Background(), "home.example.com"); err == nil {
		t.Error("a panel was carried to itself")
	}
	/* A connection waited for by one panel is not another's to give:
	 * home answers an id office was asked for. */
	w := &waiting{fp: office.id.Fingerprint, ch: make(chan net.Conn, 1)}
	f.srv.mu.Lock()
	f.srv.pending["0123"] = w
	f.srv.mu.Unlock()
	if lc, err := home.client.connect(context.Background()); err == nil {
		writeJSON(lc, Hello{Op: "data", ID: "0123"})
		time.Sleep(100 * time.Millisecond)
		lc.Close()
	}
	select {
	case <-w.ch:
		t.Error("another panel's connection was taken as office's")
	default:
	}
	stranger := f.panel(t, "stranger.example.com")
	if _, err := stranger.client.DialPanel(context.Background(), "office.example.com"); err == nil {
		t.Error("a panel that never joined was carried")
	}
	// Removed on the relay: dropped at the next look.
	f.srv.Store.Remove("office.example.com")
	waitFor(t, "office dropped", func() bool { return !f.srv.Connected()["office.example.com"] })
}

// A connection that is not TLS, or asks for nothing, is closed.
func TestWhatIsNotAHelloIsClosed(t *testing.T) {
	f := newFixture(t)
	c, err := net.Dial("tcp", f.addr)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(c, "GET / HTTP/1.1\r\nHost: home.example.com\r\n\r\n")
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if n, _ := c.Read(make([]byte, 10)); n != 0 {
		t.Error("plain HTTP was answered")
	}
	c.Close()
}

// outsidePanel is home joined, From outside on, answering browsers.
func (f *fixture) outsidePanel(t *testing.T) *panel {
	home := f.panel(t, "home.example.com")
	code, _ := f.srv.Store.NewCode("")
	if err := home.client.Join(context.Background(), code, home.name); err != nil {
		t.Fatal(err)
	}
	home.out = true
	web := f.ca.issue(t, "home.example.com")
	go func() {
		tl := tls.NewListener(home.ln, &tls.Config{Certificates: []tls.Certificate{web}})
		for {
			c, err := tl.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadString('\n')
				io.WriteString(c, "panel: "+line)
			}(c)
		}
	}()
	home.run(t)
	waitFor(t, "connected, from outside", func() bool { st := home.client.Status(); return st.Connected && st.Outside })
	return home
}

/* An address the panel asks to be dropped never reaches it, for that
 * panel, until the time asked or unblocked -- never longer than a day --
 * and a relay that forgot is told again when the panel connects again
 * (decision 250). */
func TestTheRelayDropsWhatAPanelBlocks(t *testing.T) {
	f := newFixture(t)
	home := f.outsidePanel(t)
	if got, err := f.browse(t, "home.example.com"); err != nil || got != "panel: hello\n" {
		t.Fatalf("before: %q %v", got, err)
	}
	home.client.Block("127.0.0.1", time.Now().Add(48*time.Hour))
	waitFor(t, "blocked", func() bool { return !f.srv.Blocked("home.example.com")["127.0.0.1"].IsZero() })
	if until := f.srv.Blocked("home.example.com")["127.0.0.1"]; until.After(time.Now().Add(24*time.Hour + time.Minute)) {
		t.Errorf("blocked until %v: more than a day", until)
	}
	if _, err := f.browse(t, "home.example.com"); err == nil {
		t.Error("a blocked address reached the panel")
	}
	home.client.Unblock("127.0.0.1")
	waitFor(t, "unblocked", func() bool { return f.srv.Blocked("home.example.com")["127.0.0.1"].IsZero() })
	if _, err := f.browse(t, "home.example.com"); err != nil {
		t.Errorf("unblocked, still dropped: %v", err)
	}
	// The relay forgets (started again); the panel says it again on connecting.
	home.client.Block("127.0.0.1", time.Now().Add(time.Hour))
	waitFor(t, "blocked again", func() bool { return !f.srv.Blocked("home.example.com")["127.0.0.1"].IsZero() })
	f.srv.mu.Lock()
	f.srv.blocked = map[string]map[string]time.Time{}
	f.srv.mu.Unlock()
	home.client.Kick()
	waitFor(t, "told again", func() bool { return !f.srv.Blocked("home.example.com")["127.0.0.1"].IsZero() })
	// A time passed: through again.
	f.srv.mu.Lock()
	f.srv.blocked["home.example.com"]["127.0.0.1"] = time.Now().Add(-time.Second)
	f.srv.mu.Unlock()
	if _, err := f.browse(t, "home.example.com"); err != nil {
		t.Errorf("after its time: %v", err)
	}
}

/* No more than so many new connections a minute from one address, then
 * dropped until the minute is over (decision 251). */
func TestTheRelayLimitsNewConnectionsPerAddress(t *testing.T) {
	var mu sync.Mutex
	now := time.Now()
	f := newFixture(t, func(s *Server) {
		s.PerMinute = 3
		s.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	})
	f.outsidePanel(t)
	for i := 0; i < 3; i++ {
		if _, err := f.browse(t, "home.example.com"); err != nil {
			t.Fatalf("connection %d: %v", i+1, err)
		}
	}
	if _, err := f.browse(t, "home.example.com"); err == nil {
		t.Error("a fourth in the minute was let through")
	}
	mu.Lock()
	now = now.Add(61 * time.Second)
	mu.Unlock()
	if _, err := f.browse(t, "home.example.com"); err != nil {
		t.Errorf("the next minute: %v", err)
	}
}
