package relay

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// joinTo joins p with a code for group and keeps it connected.
func (f *fixture) joinTo(t *testing.T, p *panel, group string) {
	t.Helper()
	code, err := f.srv.Store.NewCode(group)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.client.Join(context.Background(), code, p.name); err != nil {
		t.Fatal(err)
	}
}

/* Groups (decision 282): a panel sees and reaches only its own group's;
 * joined again with another group's code, it is that group's, also to the
 * panels connected already. */
func TestGroupsKeepTheirPanelsApart(t *testing.T) {
	f := newFixture(t)
	f.srv.Store.AddGroup("smith", "The Smiths")
	f.srv.Store.AddGroup("jones", "")
	home, office, cabin := f.panel(t, "home.smith.nl"), f.panel(t, "office.smith.nl"), f.panel(t, "cabin.jones.nl")
	f.joinTo(t, home, "smith")
	f.joinTo(t, office, "smith")
	f.joinTo(t, cabin, "jones")
	for _, p := range []*panel{home, office, cabin} {
		p.run(t)
	}
	waitFor(t, "all connected", func() bool { return len(f.srv.Connected()) == 3 })
	others, err := home.client.Panels(context.Background())
	if err != nil || len(others) != 1 || others[0].Name != "office.smith.nl" {
		t.Errorf("home sees %+v %v", others, err)
	}
	if others, err := cabin.client.Panels(context.Background()); err != nil || len(others) != 0 {
		t.Errorf("cabin sees %+v %v", others, err)
	}
	if c, err := home.client.DialPanel(context.Background(), "cabin.jones.nl"); err == nil {
		c.Close() // left open, the relay's Close waits for it
		t.Error("reached another group's panel")
	} else if !strings.Contains(err.Error(), "not connected") {
		t.Errorf("another group's panel: %v", err)
	}
	if c, err := cabin.client.DialPanel(context.Background(), "home.smith.nl"); err == nil {
		c.Close() // left open, the relay's Close waits for it
		t.Error("reached another group's panel")
	} else if !strings.Contains(err.Error(), "not connected") {
		t.Errorf("another group's panel: %v", err)
	}
	// Joined again into smith while connected: seen by home at the next look.
	f.joinTo(t, cabin, "smith")
	if p, _ := f.srv.Store.ByName("cabin.jones.nl"); p.Group != "smith" {
		t.Fatalf("its group: %q", p.Group)
	}
	waitFor(t, "cabin seen", func() bool {
		others, _ := home.client.Panels(context.Background())
		return len(others) == 2
	})
}

/* A second machine with the first's key -- a copied card -- is refused,
 * with what to do; the panel itself joining again is not (1.166.0). */
func TestACopiedCardIsRefused(t *testing.T) {
	f := newFixture(t)
	home := f.panel(t, "home.example.com")
	f.joinTo(t, home, "")
	home.run(t)
	waitFor(t, "connected", func() bool { return home.client.Status().Connected })
	copied := f.panel(t, "cabin.example.com")
	copied.client = &Client{Relay: home.client.Relay, Identity: home.client.Identity, Roots: home.client.Roots,
		Dial: home.client.Dial, Logger: home.client.Logger}
	code, _ := f.srv.Store.NewCode("")
	err := copied.client.Join(context.Background(), code, copied.name)
	if err == nil || !strings.Contains(err.Error(), "connected as home.example.com now") || !strings.Contains(err.Error(), "identity.key") {
		t.Errorf("a copy: %v", err)
	}
	if p, _ := f.srv.Store.ByFingerprint(home.id.Fingerprint); p.Name != "home.example.com" {
		t.Errorf("the copy took its place: %+v", p)
	}
	// The code was not spent on it, and the panel itself may join again.
	if err := home.client.Join(context.Background(), code, home.name); err != nil {
		t.Errorf("joining again as itself: %v", err)
	}
	if f.srv.connectedAs("nobody") != "" {
		t.Error("a key nobody has is connected")
	}
}

/* Held on the relay (decision 284): connected, switched off, its record
 * no longer used, and told why; let be, it switches on again. */
func TestAPanelHeldOffStaysOff(t *testing.T) {
	f := newFixture(t)
	home := f.panel(t, "home.example.com")
	f.joinTo(t, home, "")
	home.out = true
	home.run(t)
	waitFor(t, "on", func() bool { return home.client.Status().Outside })
	if _, err := f.srv.Store.Hold("home.example.com", true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "held", func() bool { return home.client.Status().Held == HeldWords })
	st := home.client.Status()
	if !st.Connected || st.Outside {
		t.Errorf("held: %+v", st)
	}
	if _, err := f.browse(t, "home.example.com"); err == nil {
		t.Error("reached from outside while held")
	}
	if p, _ := f.srv.Store.ByName("home.example.com"); p.Outside || !p.Held {
		t.Errorf("kept: %+v", p)
	}
	was, err := f.srv.Store.Hold("home.example.com", false)
	if err != nil || !was.Held {
		t.Errorf("as it was: %+v %v", was, err)
	}
	waitFor(t, "on again", func() bool { st := home.client.Status(); return st.Outside && st.Held == "" })
	if _, err := f.srv.Store.Hold("nobody.example.com", true); err == nil {
		t.Error("held a panel that is not there")
	}
}

// Who is connected is written for `panel-relay list`, as they come and go.
func TestWhoIsConnectedIsWritten(t *testing.T) {
	f := newFixture(t)
	if _, _, err := (&Store{Dir: t.TempDir()}).ReadNow(); err == nil {
		t.Error("read before it was written")
	}
	home := f.panel(t, "home.example.com")
	f.joinTo(t, home, "")
	home.run(t)
	waitFor(t, "written", func() bool { here, _, _ := f.srv.Store.ReadNow(); return here["home.example.com"] })
	_, at, _ := f.srv.Store.ReadNow()
	if time.Since(at) > time.Minute || at.Location() != time.UTC {
		t.Errorf("said at %v", at)
	}
	f.srv.Store.Remove("home.example.com")
	waitFor(t, "gone", func() bool { here, _, _ := f.srv.Store.ReadNow(); return here != nil && !here["home.example.com"] })
	os.WriteFile(filepath.Join(f.srv.Store.Dir, "now.json"), []byte("{"), 0o600)
	if _, _, err := f.srv.Store.ReadNow(); err == nil {
		t.Error("read what is not JSON")
	}
}

// What was kept before groups is the default group's.
func TestOldStateIsTheDefaultGroups(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	os.WriteFile(filepath.Join(s.Dir, "state.json"), []byte(`{"panels":[{"fingerprint":"fp1","name":"home.example.com","joined":"2026-10-01T00:00:00Z"}],`+
		`"codes":[{"hash":"x","expires":"2999-01-01T00:00:00Z"}]}`), 0o600)
	ps, err := s.List(DefaultGroup)
	if err != nil || len(ps) != 1 || ps[0].Group != DefaultGroup {
		t.Errorf("%+v %v", ps, err)
	}
	gs, _ := s.Groups()
	if len(gs) != 1 || gs[0].ID != DefaultGroup || gs[0].Panels != 1 || gs[0].Codes != 1 {
		t.Errorf("groups: %+v", gs)
	}
	// The default group there already: not made again.
	again := &Store{Dir: t.TempDir()}
	os.WriteFile(filepath.Join(again.Dir, "state.json"), []byte(`{"groups":[{"id":"default"}],"panels":[{"fingerprint":"fp1","name":"home.example.com"}]}`), 0o600)
	if gs, _ := again.Groups(); len(gs) != 1 || gs[0].Panels != 1 {
		t.Errorf("default twice: %+v", gs)
	}
	// A group taken away takes its codes: they no longer join.
	again.AddGroup("smith", "")
	code, _ := again.NewCode("smith")
	keep, _ := again.NewCode("")
	again.RemoveGroup("smith")
	if _, err := again.Join(code, "fp2", "cabin.example.com"); err == nil {
		t.Error("joined with a code of a group taken away")
	}
	if _, err := again.Join(keep, "fp2", "cabin.example.com"); err != nil {
		t.Errorf("another group's code: %v", err)
	}
	// Nothing without a group: no default group made.
	empty := &Store{Dir: t.TempDir()}
	empty.AddGroup("smith", "")
	if gs, _ := empty.Groups(); len(gs) != 1 {
		t.Errorf("made: %+v", gs)
	}
	if _, err := empty.List("jones"); err == nil {
		t.Error("listed a group that is not there")
	}
	if _, err := empty.RemoveGroup("jones"); err == nil {
		t.Error("removed a group that is not there")
	}
	if !ValidGroup("a-1") || ValidGroup("-a") || ValidGroup("A") || ValidGroup(strings.Repeat("a", 33)) || !ValidGroup(strings.Repeat("a", 32)) || ValidGroup("") {
		t.Error("ValidGroup")
	}
}

/* Each domain's token, for the names in it: the longest domain a name
 * ends with; a name merely ending in the same letters is not in it. */
func TestADomainsToken(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	if ds, err := s.Domains(); err != nil || ds != nil {
		t.Errorf("none: %v %v", ds, err)
	}
	if token, d := s.TokenFor("home.smith.nl"); token != "" || d != "" {
		t.Error("a token when none is kept")
	}
	for domain, token := range map[string]string{"smith.nl": "tok2", "Home.Smith.NL": "tok3", "jones.nl": "tok4"} {
		if err := s.AddDomain(domain, " "+token+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range [][2]string{{"nodot", "t"}, {"smith.nl", ""}, {"smith.nl", "a b"}} {
		if err := s.AddDomain(bad[0], bad[1]); err == nil {
			t.Errorf("kept %q", bad)
		}
	}
	os.WriteFile(filepath.Join(s.domainDir(), "notes.txt"), nil, 0o600)
	if ds, _ := s.Domains(); strings.Join(ds, " ") != "home.smith.nl jones.nl smith.nl" {
		t.Errorf("domains: %v", ds)
	}
	if fi, _ := os.Stat(filepath.Join(s.domainDir(), "smith.nl.token")); fi.Mode().Perm() != 0o600 {
		t.Errorf("its mode: %v", fi.Mode())
	}
	for name, want := range map[string]string{"cabin.smith.nl": "tok2 smith.nl", "smith.nl": "tok2 smith.nl",
		"x.home.smith.nl": "tok3 home.smith.nl", "home.smith.nl": "tok3 home.smith.nl", "notsmith.nl": " ", "a.jones.nl": "tok4 jones.nl"} {
		if token, d := s.TokenFor(name); token+" "+d != want {
			t.Errorf("%s: %q %q", name, token, d)
		}
	}
	if err := s.RemoveDomain("Home.smith.nl"); err != nil {
		t.Fatal(err)
	}
	if token, _ := s.TokenFor("x.home.smith.nl"); token != "tok2" {
		t.Errorf("after: %q", token)
	}
	if err := s.RemoveDomain("home.smith.nl"); err == nil {
		t.Error("removed twice")
	}
}
