package api

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	bserver "panel/internal/broker/server"
	"panel/internal/secret"
	"panel/internal/store"
)

/* A share from the NAS, asked for (1.182.0; decisions 362-365): two
 * panels, a NAS and one with apps, each with a broker that keeps only what
 * these verbs touch. */

type fakeNAS struct {
	mu      sync.Mutex
	shares  []map[string]any
	logins  []map[string]any
	sets    []map[string]any
	refuse  string // nas.share.set says no
	mounts  []map[string]any
	unmount []string
	mountNo string // apps.share.unmount says no
	noMount string // apps.share.mount says no
}

func fakeBroker(t *testing.T, verbs map[string]func(proto.Request) (any, error)) *broker.Client {
	t.Helper()
	reg := bserver.NewRegistry()
	for name, run := range verbs {
		run := run
		reg.Add(&bserver.Verb{Name: name, Module: strings.SplitN(name, ".", 2)[0], AlsoFor: []string{"core"}, Mutates: true,
			Run: func(_ context.Context, req proto.Request) (any, error) { return run(req) }})
	}
	dir, _ := os.MkdirTemp("", "brk")
	t.Cleanup(func() { os.RemoveAll(dir) })
	aud, _ := bserver.NewAuditor(filepath.Join(dir, "audit.log"))
	srv, err := bserver.New(bserver.Config{SocketPath: filepath.Join(dir, "b.sock"), SocketGroup: -1,
		Registry: reg, Auditor: aud, Logger: log.New(io.Discard, "", 0),
		Callers: []bserver.Caller{{UID: uint32(os.Getuid()), Module: "core"}}})
	if err != nil {
		t.Fatal(err)
	}
	srv.Listen()
	go srv.Serve()
	t.Cleanup(func() { srv.Close() })
	c := broker.NewClient(filepath.Join(dir, "b.sock"), 5*time.Second)
	t.Cleanup(func() { c.Close() })
	return c
}

func (n *fakeNAS) verbs() map[string]func(proto.Request) (any, error) {
	return map[string]func(proto.Request) (any, error){
		"nas.state": func(proto.Request) (any, error) {
			n.mu.Lock()
			defer n.mu.Unlock()
			return map[string]any{"shares": n.shares}, nil
		},
		"nas.logins": func(req proto.Request) (any, error) {
			var a struct {
				Accounts []map[string]any `json:"accounts"`
			}
			json.Unmarshal(req.Args, &a)
			n.mu.Lock()
			n.logins = a.Accounts
			n.mu.Unlock()
			return map[string]any{"ok": true}, nil
		},
		"nas.share.set": func(req proto.Request) (any, error) {
			var a map[string]any
			json.Unmarshal(req.Args, &a)
			n.mu.Lock()
			defer n.mu.Unlock()
			n.sets = append(n.sets, a)
			if n.refuse != "" {
				return map[string]any{"ok": false, "problem": n.refuse}, nil
			}
			for _, sh := range n.shares {
				if sh["name"] == a["was"] {
					sh["access"] = a["access"]
				}
			}
			return map[string]any{"ok": true, "job": map[string]any{}}, nil
		},
		"apps.share.mount": func(req proto.Request) (any, error) {
			var a map[string]any
			json.Unmarshal(req.Args, &a)
			n.mu.Lock()
			defer n.mu.Unlock()
			n.mounts = append(n.mounts, a)
			if n.noMount != "" {
				return map[string]any{"ok": false, "problem": n.noMount}, nil
			}
			return map[string]any{"ok": true, "at": "/srv/" + a["name"].(string)}, nil
		},
		"apps.share.unmount": func(req proto.Request) (any, error) {
			var a map[string]any
			json.Unmarshal(req.Args, &a)
			n.mu.Lock()
			defer n.mu.Unlock()
			n.unmount = append(n.unmount, a["name"].(string))
			if n.mountNo != "" {
				return map[string]any{"ok": false, "problem": n.mountNo}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	}
}

func (n *fakeNAS) accessOf(share string) map[string]any {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, sh := range n.shares {
		if sh["name"] == share {
			a, _ := sh["access"].(map[string]any)
			if a == nil {
				if m, ok := sh["access"].(map[string]string); ok {
					a = map[string]any{}
					for k, v := range m {
						a[k] = v
					}
				}
			}
			return a
		}
	}
	return nil
}

// aNASAndMedia is a NAS with Films (writable) and Music (not), and a panel with apps, paired.
func aNASAndMedia(t *testing.T) (nasP, media *testPanel, n *fakeNAS) {
	t.Helper()
	fleetGroup(t)
	n = &fakeNAS{shares: []map[string]any{
		{"name": "Films", "path": "/srv/disk1/Films", "comment": "the films", "access": map[string]any{"anna": "write"}, "writable": true},
		{"name": "Music", "path": "/srv/old/Music", "access": map[string]any{"anna": "read"}, "writable": false},
		// Not a name a share may have: not passed on to the panel asking.
		{"name": "x/../y", "path": "/srv/old/y", "access": map[string]any{"anna": "read"}}}}
	nasP = mkTestPanelWith(t, func(c *Config) { c.Broker = fakeBroker(t, n.verbs()) })
	withModules(t, nasP, map[string]bool{"nas": true})
	media = mkTestPanelWith(t, func(c *Config) { c.Broker = fakeBroker(t, n.verbs()) })
	withModules(t, media, map[string]bool{"apps": true})
	pairPanels(t, media, nasP)
	return nasP, media, n
}

func failText(got map[string]any) string {
	e, _ := got["error"].(map[string]any)
	m, _ := e["message"].(string)
	return m
}

func TestAPanelAsksTheNASForAShareAndUsesIt(t *testing.T) {
	nasP, media, n := aNASAndMedia(t)
	ctx := context.Background()
	// Which shares it could ask for.
	code, got := media.c.do("GET", "/api/fleet/peers/"+nasP.fp()+"/shares", "")
	if b, _ := json.Marshal(got["shares"]); code != 200 || string(b) != `[{"comment":"the films","name":"Films","writable":true},{"name":"Music","writable":false}]` {
		t.Fatalf("the shares: %d %s", code, b)
	}
	// Asked, to read.
	code, got = media.c.do("POST", "/api/fleet/requests", `{"to":"`+nasP.fp()+`","kind":"share","name":"Films"}`)
	if code != 200 || got["state"] != "waiting" || got["kind"] != "share" || got["write"] != nil {
		t.Fatalf("asking: %d %v", code, got)
	}
	id := got["id"].(string)
	out, _ := media.st.FleetRequest(ctx, "out", id)
	pw := out.Secret
	if len(pw) != 24 {
		t.Fatalf("the password kept: %q", pw)
	}
	mp, _ := media.st.Peer(ctx, nasP.fp())
	np, _ := nasP.st.Peer(ctx, media.fp())
	in, _ := nasP.st.FleetRequest(ctx, "in", id)
	if in.Secret != secret.NTHash(pw) || in.Account != shareAccountFor(np) || in.Write || in.Name != "Films" {
		t.Fatalf("on the NAS: %+v", in)
	}
	if out.Account != in.Account {
		t.Errorf("the account, as told: %q %q", out.Account, in.Account)
	}
	// Its Home says so.
	if c := nasP.srv.requestsCard(ctx); c.Level != "warn" || !strings.Contains(c.Msg, "asks for the share Films") || c.List.Rows[0].Detail != "to read" {
		t.Errorf("Home: %+v", c)
	}
	// Asked twice: no. Another share meanwhile: yes.
	if code, got := media.c.do("POST", "/api/fleet/requests", `{"to":"`+nasP.fp()+`","kind":"share","name":"Films"}`); code != 502 || !strings.Contains(failText(got), "asked for Films already") {
		t.Errorf("asked twice: %d %v", code, got)
	}
	code, got = media.c.do("POST", "/api/fleet/requests", `{"to":"`+nasP.fp()+`","kind":"share","name":"Music"}`)
	if code != 200 {
		t.Errorf("another share meanwhile: %d %v", code, got)
	} else {
		nasP.c.do("POST", "/api/fleet/requests/in/"+got["id"].(string)+"/refuse", "")
	}
	// Another panel cannot end it.
	other := mkTestPanel(t)
	pairPanels(t, other, nasP)
	op, _ := other.st.Peer(ctx, nasP.fp())
	if err := other.srv.askPeer(ctx, other.srv.fleetReady(), op, "POST", "/fleet/v1/requests/"+id+"/end", nil, &requestSaid{}); err == nil {
		t.Error("another panel ended it")
	}
	// Approved: the account made with that password, Samba told, the share given to read.
	code, got = nasP.c.do("POST", "/api/fleet/requests/in/"+id+"/approve", "")
	if code != 200 || got["state"] != "done" {
		t.Fatalf("approving: %d %v", code, got)
	}
	found := false
	for _, l := range n.logins {
		if l["username"] == in.Account && l["nt_hash"] == secret.NTHash(pw) && l["share_only"] == true {
			found = true
		}
	}
	if !found {
		t.Errorf("Samba's logins: %v", n.logins)
	}
	if a := n.accessOf("Films"); a[in.Account] != "read" || a["anna"] != "write" {
		t.Errorf("the share's access: %v", a)
	}
	if s := n.sets[0]; s["path"] != "/srv/disk1/Films" || s["comment"] != "the films" || s["was"] != "Films" {
		t.Errorf("the share as set: %v", s)
	}
	// On media: done, and mounted for the apps, from the NAS as it reaches it.
	/* Films's, by name: asked in the same second as another, the two are
	 * listed in either order. */
	var films map[string]any
	for _, x := range requestsOf(t, media, "out") {
		if x["name"] == "Films" {
			films = x
		}
	}
	outs := []map[string]any{films}
	if films == nil || outs[0]["state"] != "done" || outs[0]["mount"] == nil {
		t.Fatalf("media: %v", outs)
	}
	if len(n.mounts) != 1 {
		t.Fatalf("mounted %d times", len(n.mounts))
	}
	m := n.mounts[0]
	if m["server"] != "127.0.0.1" || m["share"] != "Films" || m["user"] != in.Account || m["password"] != pw || m["write"] != false ||
		outs[0]["mount"] != "/srv/"+m["name"].(string) {
		t.Errorf("the mount: %v (%s)", m, mp.Address)
	}
	// Read again: mounted once.
	requestsOf(t, media, "out")
	if len(n.mounts) != 1 {
		t.Errorf("mounted again: %d", len(n.mounts))
	}
	// Not unmounted while an app holds it: said, and it stays.
	n.mountNo = "Jellyfin keeps a folder on Films; give it another first"
	if code, got := media.c.do("POST", "/api/fleet/requests/out/"+id+"/stop", ""); code != 409 || !strings.Contains(failText(got), "Jellyfin keeps") {
		t.Errorf("stopped under an app: %d %v", code, got)
	}
	if x, _ := media.st.FleetRequest(ctx, "out", id); x.State != "done" || x.Mount == "" {
		t.Errorf("after: %+v", x)
	}
	n.mountNo = ""
	// A second share from the same NAS: the same account and password.
	_, got = media.c.do("POST", "/api/fleet/requests", `{"to":"`+nasP.fp()+`","kind":"share","name":"Films","write":true}`)
	if x, _ := media.st.FleetRequest(ctx, "out", got["id"].(string)); x.Secret != pw || !x.Write {
		t.Errorf("a second ask: %+v", x)
	}
	nasP.c.do("POST", "/api/fleet/requests/in/"+got["id"].(string)+"/refuse", "")
	// Stopped: unmounted, the NAS told, the access gone; ended on both.
	if code, got := media.c.do("POST", "/api/fleet/requests/out/"+id+"/stop", ""); code != 200 || got["state"] != "ended" || got["mount"] != nil {
		t.Fatalf("stopping: %d %v", code, got)
	}
	if len(n.unmount) != 2 || n.unmount[1] != m["name"] {
		t.Errorf("unmounted: %v", n.unmount)
	}
	if a := n.accessOf("Films"); a[in.Account] != nil || a["anna"] != "write" {
		t.Errorf("the access after: %v", a)
	}
	if in, _ := nasP.st.FleetRequest(ctx, "in", id); in.State != "ended" {
		t.Errorf("on the NAS: %s", in.State)
	}
	if code, _ := media.c.do("POST", "/api/fleet/requests/out/"+id+"/stop", ""); code != 404 {
		t.Errorf("stopped twice: %d", code)
	}
}

func TestAShareRequestIsRefusedWhereItShouldBe(t *testing.T) {
	nasP, media, n := aNASAndMedia(t)
	ctx := context.Background()
	ask := func(body string) (int, string) {
		code, got := media.c.do("POST", "/api/fleet/requests", body)
		return code, failText(got)
	}
	to := `{"to":"` + nasP.fp() + `","kind":"share",`
	if code, msg := ask(to + `"name":"Nope"}`); code != 502 || !strings.Contains(msg, "no share called Nope") {
		t.Errorf("no such share: %d %s", code, msg)
	}
	if code, msg := ask(to + `"name":"Music","write":true}`); code != 502 || !strings.Contains(msg, "cannot be written") {
		t.Errorf("writing a read-only one: %d %s", code, msg)
	}
	if code, _ := ask(to + `"name":"../x"}`); code != 400 {
		t.Errorf("a bad name: %d", code)
	}
	// Self-hosted off here: nothing to mount it for.
	withModules(t, media, map[string]bool{"apps": false})
	if code, msg := ask(to + `"name":"Films"}`); code != 409 || !strings.Contains(msg, "Self-hosted is off") {
		t.Errorf("apps off: %d %s", code, msg)
	}
	withModules(t, media, map[string]bool{"apps": true})
	// Not a NAS: said.
	withModules(t, nasP, map[string]bool{"nas": false})
	if code, msg := ask(to + `"name":"Films"}`); code != 502 || !strings.Contains(msg, "shares no folders") {
		t.Errorf("not a NAS: %d %s", code, msg)
	}
	if code, _ := media.c.do("GET", "/api/fleet/peers/"+nasP.fp()+"/shares", ""); code != 502 {
		t.Errorf("listing a panel that is not a NAS: %d", code)
	}
	withModules(t, nasP, map[string]bool{"nas": true})
	// The NAS's own side: a hash that is not one, refused.
	np, _ := media.st.Peer(ctx, nasP.fp())
	if err := media.srv.askPeer(ctx, media.srv.fleetReady(), np, "POST", "/fleet/v1/requests",
		requestAsk{ID: newRequestID(), Kind: KindShare, Name: "Films", Hash: "nothex"}, &requestSaid{}); err == nil {
		t.Error("a request with no hash was taken")
	}
	// Approved by somebody who may answer requests but not change shares: no.
	code, got := media.c.do("POST", "/api/fleet/requests", to+`"name":"Films"}`)
	if code != 200 {
		t.Fatalf("%d %v", code, got)
	}
	id := got["id"].(string)
	nasP.st.AddRoleGrants(ctx, "operator", []string{"core.fleet.pair"})
	w := &panelClient{t: t, h: nasP.srv.Handler()}
	w.signIn("watcher", "watcher pass 1")
	if code, got := w.do("POST", "/api/fleet/requests/in/"+id+"/approve", ""); code != 403 || !strings.Contains(failText(got), "changes a share") {
		t.Errorf("without nas.manage: %d %v", code, got)
	}
	// The NAS refuses the change: said, and it waits.
	n.refuse = "the disk is not mounted"
	if code, got := nasP.c.do("POST", "/api/fleet/requests/in/"+id+"/approve", ""); code != 409 || !strings.Contains(failText(got), "the disk is not mounted") {
		t.Errorf("refused by the NAS: %d %v", code, got)
	}
	if in := requestsOf(t, nasP, "in"); in[0]["state"] != "waiting" {
		t.Errorf("after: %v", in)
	}
	n.refuse = ""
	// Asked under a panel account's name: not made.
	x, _ := nasP.st.FleetRequest(ctx, "in", id)
	x.Account = "admin1"
	nasP.st.PutFleetRequest(ctx, x)
	if code, got := nasP.c.do("POST", "/api/fleet/requests/in/"+id+"/approve", ""); code != 409 || !strings.Contains(failText(got), "could not be made") {
		t.Errorf("over a panel account: %d %v", code, got)
	}
}

// The share no longer there by the time it is approved; one given slowly, and one never given.
func TestAShareApprovedIsSettled(t *testing.T) {
	nasP, media, n := aNASAndMedia(t)
	ctx := context.Background()
	_, got := media.c.do("POST", "/api/fleet/requests", `{"to":"`+nasP.fp()+`","kind":"share","name":"Films"}`)
	id := got["id"].(string)
	n.mu.Lock()
	saved := n.shares
	n.shares = n.shares[1:]
	n.mu.Unlock()
	if code, got := nasP.c.do("POST", "/api/fleet/requests/in/"+id+"/approve", ""); code != 409 || !strings.Contains(failText(got), "no share called Films now") {
		t.Errorf("gone since: %d %v", code, got)
	}
	n.mu.Lock()
	n.shares = saved
	n.mu.Unlock()
	// Approved, the change not seen yet: applying; not seen for long: waiting again.
	x, _ := nasP.st.FleetRequest(ctx, "in", id)
	x.State, x.DecidedAt = store.RequestApplying, time.Now()
	nasP.st.PutFleetRequest(ctx, x)
	if in := requestsOf(t, nasP, "in"); in[0]["state"] != "applying" {
		t.Errorf("being given: %v", in)
	}
	x.DecidedAt = time.Now().Add(-shareGiven - time.Second)
	nasP.st.PutFleetRequest(ctx, x)
	if in := requestsOf(t, nasP, "in"); in[0]["state"] != "waiting" || !strings.Contains(in[0]["problem"].(string), "not changed") {
		t.Errorf("never given: %v", in)
	}
	// Given to write where it was asked to read: not taken as given.
	x.State, x.DecidedAt = store.RequestApplying, time.Now().Add(-shareGiven-time.Second)
	nasP.st.PutFleetRequest(ctx, x)
	n.mu.Lock()
	n.shares[0]["access"] = map[string]any{"anna": "write", x.Account: "write"}
	n.mu.Unlock()
	if in := requestsOf(t, nasP, "in"); in[0]["state"] != "waiting" {
		t.Errorf("given otherwise: %v", in)
	}
}

// Unpaired: the NAS takes the access away; the panel unmounts, unless an app holds it.
func TestUnpairingEndsWhatWasShared(t *testing.T) {
	nasP, media, n := aNASAndMedia(t)
	ctx := context.Background()
	_, got := media.c.do("POST", "/api/fleet/requests", `{"to":"`+nasP.fp()+`","kind":"share","name":"Films"}`)
	id := got["id"].(string)
	nasP.c.do("POST", "/api/fleet/requests/in/"+id+"/approve", "")
	requestsOf(t, media, "out")
	in, _ := nasP.st.FleetRequest(ctx, "in", id)
	n.mountNo = "Jellyfin keeps a folder on Films; give it another first"
	media.c.do("DELETE", "/api/fleet/peers/"+nasP.fp(), "")
	if a := n.accessOf("Films"); a[in.Account] != nil {
		t.Errorf("the access stayed: %v", a)
	}
	if in, _ := nasP.st.FleetRequest(ctx, "in", id); in.State != "ended" {
		t.Errorf("on the NAS: %s", in.State)
	}
	out, _ := media.st.FleetRequest(ctx, "out", id)
	if out.State != "done" || out.Mount == "" || !strings.Contains(out.Problem, "Jellyfin keeps a folder") {
		t.Errorf("held by an app: %+v", out)
	}
}

func TestAMountNameIsADisksName(t *testing.T) {
	none := func(string) bool { return false }
	for _, c := range [][3]string{{"nas", "Films", "nasfilms"}, {"My NAS", "Kids' Films", "mynaskidsfilms"},
		{"1nas", "x", "share1nasx"}, {"", "", "share"}, {"a-very-long-panel-name", "a very long share name", "averylongpaverylongsha"}} {
		if got := mountName(c[0], c[1], none); got != c[2] {
			t.Errorf("%q %q: %q, not %q", c[0], c[1], got, c[2])
		}
	}
	taken := map[string]bool{"nasfilms": true, "nasfilms2": true}
	if got := mountName("nas", "Films", func(n string) bool { return taken[n] }); got != "nasfilms3" {
		t.Errorf("taken: %q", got)
	}
	for _, c := range [][2]string{{"Media Box", "panel-media-box"}, {"!!!", "panel-"}, {"a" + strings.Repeat("b", 30), "panel-a" + strings.Repeat("b", 21)}} {
		got := shareAccountFor(store.Peer{Name: c[0], Fingerprint: "ABCDEF0123456789"})
		if c[1] == "panel-" {
			c[1] = "panel-abcdef01"
		}
		if got != c[1] {
			t.Errorf("%q: %q, not %q", c[0], got, c[1])
		}
	}
}

// Not mounted: said, and tried again; a NAS through the relay is not asked.
func TestAShareNotMountedIsSaid(t *testing.T) {
	nasP, media, n := aNASAndMedia(t)
	ctx := context.Background()
	_, got := media.c.do("POST", "/api/fleet/requests", `{"to":"`+nasP.fp()+`","kind":"share","name":"Films"}`)
	id := got["id"].(string)
	n.noMount = "mount error(13): Permission denied"
	nasP.c.do("POST", "/api/fleet/requests/in/"+id+"/approve", "")
	out := requestsOf(t, media, "out")
	if out[0]["state"] != "done" || out[0]["mount"] != nil || !strings.Contains(out[0]["problem"].(string), "Permission denied") {
		t.Errorf("not mounted: %v", out)
	}
	n.noMount = ""
	if out = requestsOf(t, media, "out"); out[0]["mount"] == nil || out[0]["problem"] != nil {
		t.Errorf("tried again: %v", out)
	}
	// The share's only account: the NAS leaves it be, and says so; ended here all the same.
	in, _ := nasP.st.FleetRequest(ctx, "in", id)
	n.mu.Lock()
	n.shares[0]["access"] = map[string]any{in.Account: "read"}
	n.mu.Unlock()
	code, got := media.c.do("POST", "/api/fleet/requests/out/"+id+"/stop", "")
	if code != 200 || got["state"] != "ended" || !strings.Contains(got["problem"].(string), "no other account") {
		t.Errorf("its only account: %d %v", code, got)
	}
	if in, _ := nasP.st.FleetRequest(ctx, "in", id); in.State != "done" {
		t.Errorf("on the NAS: %s", in.State)
	}
	if a := n.accessOf("Films"); a[in.Account] != "read" {
		t.Errorf("taken from its only account: %v", a)
	}
	// A request that is not a share is not ended as one.
	addr := store.FleetRequest{ID: newRequestID(), Direction: "in", Peer: media.fp(), PeerName: "media", Kind: KindAddress, Name: "media", State: "done", MadeAt: time.Now()}
	nasP.st.PutFleetRequest(ctx, addr)
	np, _ := media.st.Peer(ctx, nasP.fp())
	if err := media.srv.askPeer(ctx, media.srv.fleetReady(), np, "POST", "/fleet/v1/requests/"+addr.ID+"/end", nil, &requestSaid{}); err == nil {
		t.Error("an address ended as a share")
	}
	// Through the relay: not asked.
	media.st.PeerSeen(ctx, nasP.fp(), "", "relay:nas.example.com", "", time.Now())
	if code, got := media.c.do("POST", "/api/fleet/requests", `{"to":"`+nasP.fp()+`","kind":"share","name":"Films"}`); code != 409 || !strings.Contains(failText(got), "through the relay") {
		t.Errorf("through the relay: %d %v", code, got)
	}
}

// Unpaired while a share is asked and not answered: refused, as any request.
func TestUnpairingRefusesAShareAsked(t *testing.T) {
	nasP, media, _ := aNASAndMedia(t)
	_, got := media.c.do("POST", "/api/fleet/requests", `{"to":"`+nasP.fp()+`","kind":"share","name":"Films"}`)
	media.c.do("DELETE", "/api/fleet/peers/"+nasP.fp(), "")
	if x, _ := media.st.FleetRequest(context.Background(), "out", got["id"].(string)); x.State != "refused" {
		t.Errorf("%+v", x)
	}
}

// The same share asked for again, while the first is mounted: mounted beside it, under another name.
func TestASecondMountOfAShareHasAnotherName(t *testing.T) {
	nasP, media, n := aNASAndMedia(t)
	for _, write := range []string{"false", "true"} {
		_, got := media.c.do("POST", "/api/fleet/requests", `{"to":"`+nasP.fp()+`","kind":"share","name":"Films","write":`+write+`}`)
		nasP.c.do("POST", "/api/fleet/requests/in/"+got["id"].(string)+"/approve", "")
		requestsOf(t, media, "out")
	}
	if len(n.mounts) != 2 || n.mounts[0]["name"] == n.mounts[1]["name"] || !strings.HasSuffix(n.mounts[1]["name"].(string), "2") {
		t.Errorf("%v", n.mounts)
	}
}
