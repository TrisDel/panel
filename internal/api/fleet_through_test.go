package api

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	"panel/internal/fleet"
	"panel/internal/store"
)

/* Panels seen through another (1.177.0; decisions 334-336), and two-factor
 * across the fleet (337-338): real panels, their own TLS ports. */

// tellAll has every panel ask those paired with it, rounds times: a chain
// of n needs n-1 rounds to be told end to end.
func tellAll(ctx context.Context, rounds int, ps ...*testPanel) {
	for i := 0; i < rounds; i++ {
		for _, p := range ps {
			p.srv.refreshThrough(ctx, p.srv.fleetReady())
		}
	}
}

func seenRows(t *testing.T, p *testPanel) map[string]map[string]any {
	t.Helper()
	_, list := p.c.do("GET", "/api/fleet", "")
	out := map[string]map[string]any{}
	rows, _ := list["seen"].([]any)
	for _, r := range rows {
		m := r.(map[string]any)
		out[m["fingerprint"].(string)] = m
	}
	return out
}

// factsFrom asks q's facts as p, itself, as a paired panel would.
func factsFrom(ctx context.Context, p, q *testPanel) error {
	conn, _, err := p.srv.dialFleet(ctx, p.srv.fleetReady(), q.addr, q.fp())
	if err != nil {
		return err
	}
	return fleetDo(ctx, conn, http.MethodGet, "/fleet/v1/facts", nil, &Facts{})
}

func TestAPanelPairedWithAPairedOneIsSeen(t *testing.T) {
	a, b := twoPanels(t)
	c := mkTestPanel(t)
	d := mkTestPanel(t)
	ctx := context.Background()
	pairPanels(t, a, b)
	pairPanels(t, b, c)
	pairPanels(t, c, d)

	// Not before anything is told: C does not let A in.
	if err := factsFrom(ctx, a, c); err == nil {
		t.Fatal("C answered A before either was told of the other")
	}
	tellAll(ctx, 3, a, b, c, d)

	// A sees C through B, two away, and D three away; and is seen by both.
	rows := seenRows(t, a)
	if r := rows[c.fp()]; r == nil || r["via"] != b.srv.fleetReady().name || r["hops"] != float64(2) {
		t.Fatalf("A does not see C through B: %v", rows)
	}
	if r := rows[d.fp()]; r == nil || r["hops"] != float64(3) {
		t.Fatalf("A does not see D: %v", rows)
	}
	if len(rows) != 2 {
		t.Errorf("A sees more than C and D through others: %v", rows)
	}
	if r := seenRows(t, d)[a.fp()]; r == nil || r["via"] != c.srv.fleetReady().name {
		t.Fatalf("D does not see A through C: %v", seenRows(t, d))
	}
	// B is paired with A and C: it sees D through C, and none of them twice.
	if rb := seenRows(t, b); len(rb) != 1 || rb[d.fp()] == nil {
		t.Errorf("B: %v", rb)
	}

	// Seeing: A reads C's facts, C answers A itself.
	if err := factsFrom(ctx, a, c); err != nil {
		t.Fatalf("C does not answer A: %v", err)
	}
	if r := readUntilOnline(t, a, c); r["version"] != "1.101.0" {
		t.Errorf("C's facts on A: %v", r)
	}
	// What "see" is and nothing more: no accounts, no managing, no telling.
	conn, _, _ := a.srv.dialFleet(ctx, a.srv.fleetReady(), c.addr, c.fp())
	if err := fleetDo(ctx, conn, http.MethodGet, "/fleet/v1/panels", nil, nil); err == nil {
		t.Error("C told A, which it only sees, which panels it sees")
	}
	conn, _, _ = a.srv.dialFleet(ctx, a.srv.fleetReady(), c.addr, c.fp())
	if err := fleetDo(ctx, conn, http.MethodGet, "/fleet/v1/release", nil, nil); err == nil {
		t.Error("C offered A, which it only sees, a release")
	}

	// The chain broken at B-C: C and D go from A, and A from them (336).
	if code, out := b.c.do("DELETE", "/api/fleet/peers/"+c.fp(), ""); code != 200 {
		t.Fatalf("unpairing: %d %v", code, out)
	}
	// At once on B, before any telling: what C told of went with C.
	if ps, _ := b.st.ThroughPeers(ctx); len(ps) != 0 {
		t.Errorf("B still sees through C: %+v", ps)
	}
	tellAll(ctx, 3, a, b, c, d)
	if rows := seenRows(t, a); len(rows) != 0 {
		t.Errorf("A still sees through a broken chain: %v", rows)
	}
	if rows := seenRows(t, d); len(rows) != 0 {
		t.Errorf("D still sees through a broken chain: %v", rows)
	}
	if err := factsFrom(ctx, a, c); err == nil {
		t.Error("C still answers A")
	}
}

/* Where C does not answer A itself -- here because C has not been told of
 * A yet -- A sees it through B (335). */
func TestWhereItCannotBeReachedItIsSeenThroughTheThird(t *testing.T) {
	a, b := twoPanels(t)
	c := mkTestPanel(t)
	ctx := context.Background()
	pairPanels(t, a, b)
	pairPanels(t, b, c)
	tellAll(ctx, 1, b)
	a.srv.refreshThrough(ctx, a.srv.fleetReady()) // A is told of C; C not of A
	if err := factsFrom(ctx, a, c); err == nil {
		t.Fatal("C answered A itself, so this tries nothing")
	}
	p, err := a.st.ThroughPeer(ctx, c.fp())
	if err != nil {
		t.Fatal(err)
	}
	resp, addr, err := a.srv.seenOpen(ctx, a.srv.fleetReady(), p, "/fleet/v1/facts", throughMaxHops, "")
	if err != nil {
		t.Fatalf("not through B either: %v", err)
	}
	resp.Body.Close()
	if addr != "" {
		t.Errorf("said to be C itself at %q", addr)
	}
	readUntilOnline(t, a, c)

	// No budget left: B does not ask C.
	conn, _, _ := a.srv.dialFleet(ctx, a.srv.fleetReady(), b.addr, b.fp())
	if r, err := fleetGet(ctx, conn, "/fleet/v1/via/"+c.fp()+"/facts", map[string]string{headerHops: "0"}); err == nil {
		t.Errorf("a request with no panels left to pass went on: %v", r.Status)
	} else if !strings.Contains(err.Error(), "too far") {
		t.Errorf("refused, but for another reason: %v", err)
	}
	// Only facts and cards go through.
	conn, _, _ = a.srv.dialFleet(ctx, a.srv.fleetReady(), b.addr, b.fp())
	if _, err := fleetGet(ctx, conn, "/fleet/v1/via/"+c.fp()+"/panels", nil); err == nil {
		t.Error("B carried a request for more than seeing")
	}
	// A panel B does not see is not asked.
	conn, _, _ = a.srv.dialFleet(ctx, a.srv.fleetReady(), b.addr, b.fp())
	if _, err := fleetGet(ctx, conn, "/fleet/v1/via/"+a.fp()+"/facts", nil); err == nil {
		t.Error("B carried a request back to the panel asking")
	}
}

/* What a paired panel tells is checked: a key that is not the one named,
 * this panel itself, a distance out of range; the nearest telling of one
 * twice; and no more than maxThrough. */
func TestWhatIsToldIsChecked(t *testing.T) {
	a, b := twoPanels(t)
	fa, fb := a.srv.fleetReady(), b.srv.fleetReady()
	certA, certB := fa.id.Cert.Certificate[0], fb.id.Cert.Certificate[0]
	got := checkThrough([]throughWire{
		{Fingerprint: fb.id.Fingerprint, Cert: certB, Name: "b\x1b[31m", Address: "10.0.0.2:443", Hops: 3},
		{Fingerprint: fb.id.Fingerprint, Cert: certB, Name: "b", Address: "10.0.0.2:443", Hops: 2},
		{Fingerprint: fa.id.Fingerprint, Cert: certA, Name: "me", Hops: 1},               // this panel
		{Fingerprint: "ab" + fb.id.Fingerprint[2:], Cert: certB, Name: "liar", Hops: 1},  // not its key
		{Fingerprint: fb.id.Fingerprint, Cert: []byte("junk"), Name: "junk", Hops: 1},    // no key
		{Fingerprint: fb.id.Fingerprint, Cert: certB, Name: "far", Hops: throughMaxHops}, // too far
		{Fingerprint: fb.id.Fingerprint, Cert: certB, Name: "none", Hops: 0},             // not a distance
	}, fa.id.Fingerprint)
	if len(got) != 1 || got[0].Hops != 2 || got[0].Name != "b" || got[0].Address != "10.0.0.2:443" {
		t.Fatalf("%+v", got)
	}
	for in, want := range map[string]string{"10.0.0.2:443": "10.0.0.2:443", "relay:pi": "relay:pi", "relay:": "",
		"nowhere": "", ":443": "", "10.0.0.2:0": "", "10.0.0.2:99999": "", "relay:p\x1bi": ""} {
		if g := cleanAddress(in); g != want {
			t.Errorf("cleanAddress(%q) = %q", in, g)
		}
	}
	many := []throughWire{}
	for i := 0; i < maxThrough+10; i++ {
		many = append(many, throughWire{Fingerprint: fb.id.Fingerprint, Cert: certB, Hops: 1})
	}
	if got := checkThrough(many, fa.id.Fingerprint); len(got) != 1 {
		t.Errorf("one panel told of many times: %d", len(got))
	}
}

/* A panel from before 1.177.0 answers 404: it tells of none, which is
 * not "not answering" -- what it told of before (nothing) is replaced. */
func TestAPanelThatDoesNotTellIsTakenAsTellingOfNone(t *testing.T) {
	a, b := twoPanels(t)
	pairPanels(t, a, b)
	p, _ := a.st.Peer(context.Background(), b.fp())
	a.st.SetThrough(context.Background(), p.Fingerprint, []store.Through{{Fingerprint: "zz", Cert: []byte{1}, Hops: 1}})
	orig := b.ts.Config.Handler
	b.ts.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fleet/v1/panels" {
			http.NotFound(w, r)
			return
		}
		orig.ServeHTTP(w, r)
	})
	_, err := a.srv.askThrough(context.Background(), a.srv.fleetReady(), p)
	if !errors.Is(err, errNotTelling) {
		t.Fatalf("%v", err)
	}
	a.srv.refreshThrough(context.Background(), a.srv.fleetReady())
	if ps, _ := a.st.ThroughPeers(context.Background()); len(ps) != 0 {
		t.Errorf("kept: %+v", ps)
	}
}

/* Two-factor across the fleet (337-338): a code used on one panel is used
 * on every panel sharing accounts, down the chain; wrong codes are counted
 * on all of them. */
func TestTwoFactorCodesAreSharedAcrossTheFleet(t *testing.T) {
	a, b := twoPanels(t)
	c := mkTestPanel(t)
	ctx := context.Background()
	sharePanels(t, a, b)
	sharePanels(t, b, c)
	const seed = "JBSWY3DPEHPK3PXP"
	if err := a.st.EnrolTOTP(ctx, userID(t, a.st, "admin1"), seed); err != nil {
		t.Fatal(err)
	}
	// Asked at home too (decision 376): these tests are about the codes a sign-in at home uses.
	if err := a.st.SetTOTPHomeAsk(ctx, userID(t, a.st, "admin1"), true); err != nil {
		t.Fatal(err)
	}
	a.srv.syncAccounts(ctx, a.srv.fleetReady(), "")
	b.srv.syncAccounts(ctx, b.srv.fleetReady(), "")
	for _, p := range []*testPanel{b, c} {
		if u := hasUser(t, p.st, "admin1"); u == nil || !u.TOTPEnabled {
			t.Fatalf("the second factor did not reach every panel: %+v", u)
		}
	}
	heard := func(p *testPanel, n int) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			p.srv.totpNews.mu.Lock()
			got := len(p.srv.totpNews.seen)
			p.srv.totpNews.mu.Unlock()
			if got >= n {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("news of a code did not reach the panel (%d)", n)
	}

	// Used on A: refused on C, two panels on, as used.
	code := totpNow(seed)
	if _, err := a.st.AuthenticateFrom(ctx, "admin1", "admin pass 1", code, false); err != nil {
		t.Fatalf("signing in on A: %v", err)
	}
	heard(c, 1)
	if _, err := c.st.AuthenticateFrom(ctx, "admin1", "admin pass 1", code, false); !errors.Is(err, store.ErrTOTPUsed) {
		t.Fatalf("the code used on A, given on C: %v", err)
	}
	heard(a, 2) // C's refusal is a wrong code, and comes back

	// Wrong codes: five in all lock the account everywhere.
	for p, n := range map[*testPanel]int{a: 2, b: 2} {
		for i := 0; i < n; i++ {
			p.st.AuthenticateFrom(ctx, "admin1", "admin pass 1", "000000", false)
		}
	}
	heard(a, 6) // its sign-in, C's refusal, two of its own, two of B's
	heard(b, 6)
	heard(c, 6)
	time.Sleep(200 * time.Millisecond) // the last news, taken
	for name, p := range map[string]*testPanel{"a": a, "b": b, "c": c} {
		u, _ := p.st.GetUser(ctx, userID(t, p.st, "admin1"))
		if u.LockedUntil == nil || u.LockedUntil.Before(time.Now()) {
			t.Errorf("%s: not locked after five wrong codes across the fleet", name)
		}
	}

	// From outside, counted as from outside there too (decision 248).
	outside := func(p *testPanel) (n, home int) {
		p.st.DB().QueryRow(`SELECT outside_failed_logins, failed_logins FROM users WHERE username = 'admin1'`).Scan(&n, &home)
		return
	}
	_, homeWas := outside(c)
	a.st.AuthenticateFrom(ctx, "admin1", "admin pass 1", "000000", true)
	heard(c, 7)
	time.Sleep(200 * time.Millisecond)
	if n, home := outside(c); n != 1 || home != homeWas {
		t.Errorf("a wrong code from outside on A, on C: %d from outside, %d at home (was %d)", n, home, homeWas)
	}
}

/* Only a panel sharing accounts may say a code was used: one that only
 * sees cannot spend or lock anybody's. */
func TestOnlyAPanelSharingAccountsSpeaksOfCodes(t *testing.T) {
	a, b := twoPanels(t)
	pairPanels(t, a, b)
	ctx := context.Background()
	conn, _, _ := a.srv.dialFleet(ctx, a.srv.fleetReady(), b.addr, b.fp())
	w := totpWire{ID: "0123456789abcdef01234567", Event: store.TOTPEvent{Username: "admin1", Wrong: true}}
	if err := fleetDo(ctx, conn, http.MethodPost, "/fleet/v1/totp", w, nil); err == nil {
		t.Fatal("a panel that only sees spoke of a code")
	}
}

/* A's Home follows C's cards through B where C does not answer A itself;
 * C tells B's own stream apart from the one B carries for A. */
func TestCardsComeThroughTheThird(t *testing.T) {
	a, b := twoPanels(t)
	c := mkTestPanel(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pairPanels(t, a, b)
	pairPanels(t, b, c)
	tellAll(ctx, 1, b)
	a.srv.refreshThrough(ctx, a.srv.fleetReady())
	p, err := a.st.ThroughPeer(ctx, c.fp())
	if err != nil {
		t.Fatal(err)
	}
	resp, _, err := a.srv.seenOpen(ctx, a.srv.fleetReady(), p, "/fleet/v1/cards", throughMaxHops, "")
	if err != nil {
		t.Fatalf("C's cards not through B: %v", err)
	}
	defer resp.Body.Close()
	line, err := bufio.NewReader(resp.Body).ReadBytes('\n')
	var l peerLine
	if err != nil || json.Unmarshal(line, &l) != nil || l.Catalog == nil {
		t.Fatalf("the first line: %q %v", line, err)
	}
	ph := c.srv.peerHome()
	ph.mu.Lock()
	_, carried := ph.serving[b.fp()+"|"+a.fp()]
	ph.mu.Unlock()
	if !carried {
		t.Errorf("C does not know the stream is for A: %v", ph.serving)
	}
}

// testCert is a self-signed certificate for key, as a panel's identity is.
func testCert(t *testing.T, key ed25519.PrivateKey, serial int64) []byte {
	t.Helper()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "panel fleet identity"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

/* The checks one by one, each alone (told of together, a nearer telling
 * of the same panel hides a check that failed); and at most maxThrough
 * panels, however many are told of. */
func TestEachCheckOnWhatIsTold(t *testing.T) {
	a, b := twoPanels(t)
	fa, fb := a.srv.fleetReady(), b.srv.fleetReady()
	certB := fb.id.Cert.Certificate[0]
	for _, w := range []throughWire{
		{Fingerprint: fb.id.Fingerprint, Cert: certB, Hops: throughMaxHops},
		{Fingerprint: fb.id.Fingerprint, Cert: certB, Hops: 0},
		{Fingerprint: fa.id.Fingerprint, Cert: fa.id.Cert.Certificate[0], Hops: 1},
	} {
		if got := checkThrough([]throughWire{w}, fa.id.Fingerprint); len(got) != 0 {
			t.Errorf("kept %+v", w)
		}
	}
	if got := checkThrough([]throughWire{{Fingerprint: fb.id.Fingerprint, Cert: certB, Hops: throughMaxHops - 1}}, fa.id.Fingerprint); len(got) != 1 {
		t.Error("the farthest that is told of was not kept")
	}
	many := []throughWire{}
	for i := 0; i < maxThrough+5; i++ {
		_, key, _ := ed25519.GenerateKey(rand.Reader)
		der := testCert(t, key, int64(i+1))
		c, _ := x509.ParseCertificate(der)
		many = append(many, throughWire{Fingerprint: fleet.Fingerprint(c), Cert: der, Hops: 1})
	}
	if got := checkThrough(many, fa.id.Fingerprint); len(got) != maxThrough {
		t.Errorf("%d kept of %d told", len(got), len(many))
	}
}

/* A panel is not told of itself, nor of what it is seen through. */
func TestAPanelIsNotToldOfItself(t *testing.T) {
	a, b := twoPanels(t)
	c := mkTestPanel(t)
	ctx := context.Background()
	pairPanels(t, a, b)
	pairPanels(t, b, c)
	tellAll(ctx, 2, a, b, c)
	conn, _, _ := a.srv.dialFleet(ctx, a.srv.fleetReady(), b.addr, b.fp())
	var got struct {
		Panels []throughWire `json:"panels"`
	}
	if err := fleetDo(ctx, conn, http.MethodGet, "/fleet/v1/panels", nil, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Panels) != 1 || got.Panels[0].Fingerprint != c.fp() || got.Panels[0].Hops != 1 {
		t.Errorf("B told A: %+v", got.Panels)
	}
}

/* A key is pinned whole: the same key in another certificate is not the
 * panel seen. */
func TestASeenPanelIsPinnedByItsCertificate(t *testing.T) {
	a, b := twoPanels(t)
	c := mkTestPanel(t)
	ctx := context.Background()
	pairPanels(t, a, b)
	pairPanels(t, b, c)
	tellAll(ctx, 2, a, b, c)
	if err := factsFrom(ctx, a, c); err != nil {
		t.Fatalf("C does not answer A: %v", err)
	}
	key := a.srv.fleetReady().id.Cert.PrivateKey.(ed25519.PrivateKey)
	other := tls.Certificate{Certificate: [][]byte{testCert(t, key, 77)}, PrivateKey: key}
	conn, err := tls.Dial("tcp", c.addr, &tls.Config{ServerName: fleet.ServerName, Certificates: []tls.Certificate{other},
		InsecureSkipVerify: true, MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := fleetDo(ctx, conn, http.MethodGet, "/fleet/v1/facts", nil, &Facts{}); err == nil {
		t.Error("the same key in another certificate was let in")
	}
}

/* With no panels left to pass, a panel seen through another that cannot
 * be reached itself is not asked through the third. */
func TestNoBudgetNoWayThrough(t *testing.T) {
	a, b := twoPanels(t)
	c := mkTestPanel(t)
	ctx := context.Background()
	pairPanels(t, a, b)
	pairPanels(t, b, c)
	tellAll(ctx, 1, b)
	a.srv.refreshThrough(ctx, a.srv.fleetReady())
	p, _ := a.st.ThroughPeer(ctx, c.fp())
	if _, _, err := a.srv.seenOpen(ctx, a.srv.fleetReady(), p, "/fleet/v1/facts", 0, ""); err == nil {
		t.Error("asked through B with nothing left to pass")
	}
}

/* Two-factor news goes on, not back: the panel it came from is not told
 * it again. */
func TestCodeNewsIsNotSentBack(t *testing.T) {
	a, b := twoPanels(t)
	c := mkTestPanel(t)
	ctx := context.Background()
	sharePanels(t, a, b)
	sharePanels(t, b, c)
	a.srv.totpNews.first("0123456789abcdef01234567") // its own, as startTOTPNews takes it
	a.srv.passTOTP(ctx, a.srv.fleetReady(), totpWire{ID: "0123456789abcdef01234567",
		Event: store.TOTPEvent{Username: "admin1", Step: time.Now().Unix() / 30}}, "")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c.srv.totpNews.mu.Lock()
		n := len(c.srv.totpNews.seen)
		c.srv.totpNews.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	for name, p := range map[string]*testPanel{"a": a, "b": b, "c": c} {
		p.srv.totpNews.mu.Lock()
		d := p.srv.totpNews.again
		p.srv.totpNews.mu.Unlock()
		if d != 0 {
			t.Errorf("%s was told %d times again", name, d)
		}
	}
}

/* readUntilOnline reads q's facts on p until p says it answers: a read
 * the page started in the background (GET /api/fleet asks again) can
 * hold one asked for here, which then waits for nothing. */
func readUntilOnline(t *testing.T, p, q *testPanel) map[string]any {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		p.srv.readPeers(context.Background(), p.srv.fleetReady(), true)
		r := seenRows(t, p)[q.fp()]
		if r["online"] == true {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("not seen answering: %v", r)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

/* A code given to take one's own second factor away is used as well:
 * not good on another panel after. */
func TestACodeUsedToRemoveIsUsedEverywhere(t *testing.T) {
	a, b := twoPanels(t)
	ctx := context.Background()
	sharePanels(t, a, b)
	const seed = "JBSWY3DPEHPK3PXP"
	a.st.EnrolTOTP(ctx, userID(t, a.st, "admin1"), seed)
	a.st.SetTOTPHomeAsk(ctx, userID(t, a.st, "admin1"), true) // asked at home too (decision 376)
	a.srv.syncAccounts(ctx, a.srv.fleetReady(), "")
	code := totpNow(seed)
	if !a.st.CheckUserTOTP(ctx, userID(t, a.st, "admin1"), code) {
		t.Fatal("the code was not right on A")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		b.srv.totpNews.mu.Lock()
		n := len(b.srv.totpNews.seen)
		b.srv.totpNews.mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := b.st.AuthenticateFrom(ctx, "admin1", "admin pass 1", code, false); !errors.Is(err, store.ErrTOTPUsed) {
		t.Errorf("the code used on A, on B: %v", err)
	}
}
