package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"panel/internal/cards"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"panel/internal/backup"
	"panel/internal/broker/proto"
	"panel/internal/nas"
	"panel/internal/store"
)

/* Backups to the NAS (1.183.0; decisions 366-369): a router that sends
 * them and a NAS that keeps them, each with a broker of only what these
 * verbs touch. */

type fakeKeeper struct {
	mu       sync.Mutex
	mounts   []map[string]any
	files    map[string]map[string][]byte // dir -> name -> data
	put      []string
	created  []map[string]any // core.backup.create's args, on the sender
	digest   string           // what the sender's contents are now
	archive  string
	noCreate string
	putFail  string
	n        int
}

func newFakeKeeper(t *testing.T) *fakeKeeper {
	sealed, err := backup.Seal(backup.Header{Panel: "1.183.0", Host: "router", CreatedAt: time.Now()}, []byte(`{"panel_conf":"x"}`), "the passphrase")
	if err != nil {
		t.Fatal(err)
	}
	return &fakeKeeper{files: map[string]map[string][]byte{}, digest: "d1", archive: base64.StdEncoding.EncodeToString(sealed),
		mounts: []map[string]any{{"name": "disk1", "at": "/srv/disk1", "writable": true, "mounted": true, "free": 1 << 30},
			{"name": "stick", "at": "/srv/stick", "writable": false, "mounted": true},
			{"name": "gone", "at": "/srv/gone", "writable": true, "mounted": false}}}
}

func (k *fakeKeeper) verbs() map[string]func(proto.Request) (any, error) {
	return map[string]func(proto.Request) (any, error){
		"nas.state": func(proto.Request) (any, error) {
			k.mu.Lock()
			defer k.mu.Unlock()
			return map[string]any{"mounts": k.mounts, "shares": []any{}}, nil
		},
		"nas.logins": func(proto.Request) (any, error) { return map[string]any{"ok": true}, nil },
		"nas.backups.put": func(req proto.Request) (any, error) {
			var a backupsArgsT
			json.Unmarshal(req.Args, &a)
			data, _ := base64.StdEncoding.DecodeString(a.Data)
			k.mu.Lock()
			defer k.mu.Unlock()
			if k.putFail != "" {
				return map[string]any{"ok": false, "problem": k.putFail}, nil
			}
			if k.files[a.Dir] == nil {
				k.files[a.Dir] = map[string][]byte{}
			}
			k.files[a.Dir][a.Name] = data
			k.put = append(k.put, a.Dir+"/"+a.Name)
			return map[string]any{"ok": true, "removed": []string{}}, nil
		},
		"nas.backups.list": func(req proto.Request) (any, error) {
			var a backupsArgsT
			json.Unmarshal(req.Args, &a)
			k.mu.Lock()
			defer k.mu.Unlock()
			out := []nas.KeptBackup{}
			for n, d := range k.files[a.Dir] {
				out = append(out, nas.KeptBackup{Name: n, Size: int64(len(d)), At: time.Now()})
			}
			sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
			return map[string]any{"backups": out}, nil
		},
		"nas.backups.get": func(req proto.Request) (any, error) {
			var a backupsArgsT
			json.Unmarshal(req.Args, &a)
			k.mu.Lock()
			defer k.mu.Unlock()
			d, ok := k.files[a.Dir][a.Name]
			if !ok {
				return map[string]any{"ok": false, "problem": "no"}, nil
			}
			return map[string]any{"ok": true, "data": base64.StdEncoding.EncodeToString(d)}, nil
		},
		"core.backup.create": func(req proto.Request) (any, error) {
			var a map[string]any
			json.Unmarshal(req.Args, &a)
			k.mu.Lock()
			defer k.mu.Unlock()
			k.created = append(k.created, a)
			if k.noCreate != "" {
				return map[string]any{"ok": false, "problem": k.noCreate}, nil
			}
			if a["if_changed"] == k.digest {
				return map[string]any{"ok": true, "same": true, "digest": k.digest}, nil
			}
			k.n++
			return map[string]any{"ok": true, "filename": "router-2026-10-1" + string(rune('0'+k.n)) + "-0300.panelbackup",
				"archive": k.archive, "digest": k.digest}, nil
		},
	}
}

type backupsArgsT struct {
	Dir  string `json:"dir"`
	Name string `json:"name"`
	Data string `json:"data"`
}

// aRouterAndAKeeper is a NAS that keeps backups and a router that sends them, paired.
func aRouterAndAKeeper(t *testing.T) (keeper, router *testPanel, k *fakeKeeper) {
	t.Helper()
	fleetGroup(t)
	k = newFakeKeeper(t)
	keeper = mkTestPanelWith(t, func(c *Config) { c.Broker = fakeBroker(t, k.verbs()) })
	withModules(t, keeper, map[string]bool{"nas": true})
	router = mkTestPanelWith(t, func(c *Config) { c.Broker = fakeBroker(t, k.verbs()) })
	pairPanels(t, router, keeper)
	return keeper, router, k
}

func TestAPanelsBackupsAreKeptOnTheNAS(t *testing.T) {
	keeper, router, k := aRouterAndAKeeper(t)
	ctx := context.Background()
	// A passphrase too short: not asked.
	if code, got := router.c.do("POST", "/api/fleet/requests", `{"to":"`+keeper.fp()+`","kind":"backups","passphrase":"short"}`); code != 400 || !strings.Contains(failText(got), "8 characters") {
		t.Errorf("a short passphrase: %d %v", code, got)
	}
	code, got := router.c.do("POST", "/api/fleet/requests", `{"to":"`+keeper.fp()+`","kind":"backups","passphrase":"a long passphrase"}`)
	if code != 200 || got["state"] != "waiting" || got["kind"] != "backups" {
		t.Fatalf("asking: %d %v", code, got)
	}
	id := got["id"].(string)
	if x, _ := router.st.FleetRequest(ctx, "out", id); x.Secret != "a long passphrase" {
		t.Errorf("the passphrase kept: %q", x.Secret)
	}
	// Asked twice: no, from here.
	if code, _ := router.c.do("POST", "/api/fleet/requests", `{"to":"`+keeper.fp()+`","kind":"backups","passphrase":"a long passphrase"}`); code != 409 {
		t.Errorf("asked twice: %d", code)
	}
	// On the NAS: waiting, Home says so, the disks it could keep them on listed.
	if c := keeper.srv.requestsCard(ctx); c.Level != "warn" || !strings.Contains(c.Msg, "asks to keep its backups here") {
		t.Errorf("Home: %+v", c)
	}
	_, all := keeper.c.do("GET", "/api/fleet/requests", "")
	if b, _ := json.Marshal(all["disks"]); string(b) != `[{"at":"/srv/disk1","free":1073741824,"name":"disk1"}]` {
		t.Errorf("the disks: %s", b)
	}
	// Not without a disk named, where there is a choice... here there is one: taken.
	code, got = keeper.c.do("POST", "/api/fleet/requests/in/"+id+"/approve", `{"disk":"stick"}`)
	if code != 409 || !strings.Contains(failText(got), "Choose the disk") {
		t.Errorf("a disk that cannot be written to: %d %v", code, got)
	}
	code, got = keeper.c.do("POST", "/api/fleet/requests/in/"+id+"/approve", `{}`)
	if code != 200 || got["state"] != "done" || got["mount"] != nas.BackupFolder("/srv/disk1", router.fp()[:16]) {
		t.Fatalf("approving: %d %v", code, got)
	}
	folder := got["mount"].(string)
	// On the router: done; tonight's not due at noon.
	if out := requestsOf(t, router, "out"); out[0]["state"] != "done" {
		t.Fatalf("on the router: %v", out)
	}
	x, _ := router.st.FleetRequest(ctx, "out", id)
	noon := time.Date(2026, 10, 11, 12, 0, 0, 0, time.Local)
	night := time.Date(2026, 10, 11, 3, 0, 0, 0, time.Local)
	if router.srv.backupDue(x, noon) || !router.srv.backupDue(x, night) || router.srv.backupDue(x, night.Add(2*time.Hour)) {
		t.Error("when it is due")
	}
	// Sent: with the passphrase, kept in the folder; when it was, said.
	f := router.srv.fleetReady()
	x = router.srv.sendBackup(ctx, f, x, false)
	if x.Problem != "" || x.LastAt.IsZero() || x.Digest != "d1" || len(k.put) != 1 || !strings.HasPrefix(k.put[0], folder+"/router-") {
		t.Fatalf("sent: %+v %v", x, k.put)
	}
	if k.created[0]["passphrase"] != "a long passphrase" || k.created[0]["if_changed"] != nil {
		t.Errorf("made with: %v", k.created[0])
	}
	if router.srv.backupDue(x, night) {
		t.Error("due again at once")
	}
	if router.srv.backupDue(x, night.Add(-time.Hour)) {
		t.Error("due outside the night")
	}
	// Nothing changed: nothing sent.
	x.LastAt = time.Now().Add(-25 * time.Hour)
	router.st.PutFleetRequest(ctx, x)
	x = router.srv.sendBackup(ctx, f, x, false)
	if len(k.put) != 1 || k.created[1]["if_changed"] != "d1" {
		t.Errorf("unchanged, sent: %v %v", k.put, k.created[1])
	}
	if router.srv.backupDue(x, night) {
		t.Error("tried, due again within half an hour")
	}
	// Back up now: sent, changed or not.
	code, got = router.c.do("POST", "/api/fleet/requests/out/"+id+"/backup", "")
	if code != 200 || len(k.put) != 2 || k.created[2]["if_changed"] != nil {
		t.Errorf("now: %d %v %v", code, got, k.put)
	}
	// Not made: said on the request.
	k.noCreate = "the accounts could not be read"
	if code, got := router.c.do("POST", "/api/fleet/requests/out/"+id+"/backup", ""); code != 502 || !strings.Contains(failText(got), "the accounts could not be read") {
		t.Errorf("not made: %d %v", code, got)
	}
	k.noCreate = ""
	// Restore lists them, newest first, and brings one back as the file it is.
	code, got = router.c.do("GET", "/api/backup/nas", "")
	list, _ := got["backups"].([]any)
	if code != 200 || len(list) != 2 {
		t.Fatalf("listed: %d %v", code, got)
	}
	first := list[0].(map[string]any)
	if first["request"] != id || !strings.HasSuffix(first["name"].(string), ".panelbackup") {
		t.Errorf("listed: %v", first)
	}
	code, got = router.c.do("POST", "/api/backup/nas/fetch", `{"request":"`+id+`","name":"`+first["name"].(string)+`"}`)
	if code != 200 || got["archive"] != k.archive {
		t.Errorf("fetched: %d %v", code, got)
	}
	if code, _ := router.c.do("POST", "/api/backup/nas/fetch", `{"request":"`+id+`","name":"../x.panelbackup"}`); code != 404 {
		t.Errorf("a name not one: %d", code)
	}
	// Another panel: not let in to them.
	other := mkTestPanel(t)
	pairPanels(t, other, keeper)
	op, _ := other.st.Peer(ctx, keeper.fp())
	if err := other.srv.askPeer(ctx, other.srv.fleetReady(), op, "GET", "/fleet/v1/backups", nil, &map[string]any{}); err == nil {
		t.Error("another panel listed them")
	}
	if err := other.srv.askPeer(ctx, other.srv.fleetReady(), op, "POST", "/fleet/v1/backups", map[string]any{"name": "x.panelbackup", "data": "eA=="}, nil); err == nil {
		t.Error("another panel sent one")
	}
	// Stopped: sent no longer; those kept still listed, to restore from.
	if code, got := router.c.do("POST", "/api/fleet/requests/out/"+id+"/stop", ""); code != 200 || got["state"] != "ended" {
		t.Fatalf("stopping: %d %v", code, got)
	}
	if in, _ := keeper.st.FleetRequest(ctx, "in", id); in.State != "ended" {
		t.Errorf("on the NAS: %s", in.State)
	}
	if code, got := router.c.do("GET", "/api/backup/nas", ""); code != 200 || len(got["backups"].([]any)) != 2 {
		t.Errorf("after stopping: %d %v", code, got)
	}
	np, _ := router.st.Peer(ctx, keeper.fp())
	if err := router.srv.askPeer(ctx, f, np, "POST", "/fleet/v1/backups", map[string]any{"name": "y.panelbackup", "data": "eA=="}, nil); err == nil {
		t.Error("taken once stopped")
	}
	// Asked again once stopped: yes.
	if code, _ := router.c.do("POST", "/api/fleet/requests", `{"to":"`+keeper.fp()+`","kind":"backups","passphrase":"a long passphrase"}`); code != 200 {
		t.Errorf("asked again: %d", code)
	}
}

// Where there is no disk, or more than one, approving asks which; unpaired, sending ends.
func TestBackupsWantADiskAndEndWithThePairing(t *testing.T) {
	keeper, router, k := aRouterAndAKeeper(t)
	ctx := context.Background()
	_, got := router.c.do("POST", "/api/fleet/requests", `{"to":"`+keeper.fp()+`","kind":"backups","passphrase":"a long passphrase"}`)
	id := got["id"].(string)
	k.mu.Lock()
	saved := k.mounts
	k.mounts = []map[string]any{}
	k.mu.Unlock()
	if code, got := keeper.c.do("POST", "/api/fleet/requests/in/"+id+"/approve", `{}`); code != 409 || !strings.Contains(failText(got), "no disk") {
		t.Errorf("no disk: %d %v", code, got)
	}
	k.mu.Lock()
	k.mounts = append(saved, map[string]any{"name": "disk2", "at": "/srv/disk2", "writable": true, "mounted": true})
	k.mu.Unlock()
	if code, got := keeper.c.do("POST", "/api/fleet/requests/in/"+id+"/approve", `{}`); code != 409 || !strings.Contains(failText(got), "Choose the disk") {
		t.Errorf("two disks, none named: %d %v", code, got)
	}
	if code, got := keeper.c.do("POST", "/api/fleet/requests/in/"+id+"/approve", `{"disk":"disk2"}`); code != 200 || !strings.HasPrefix(got["mount"].(string), "/srv/disk2/panel-backups/") {
		t.Errorf("disk2: %d %v", code, got)
	}
	// Asked again while kept: the NAS says it keeps them already.
	x, _ := router.st.FleetRequest(ctx, "out", id)
	x.State = store.RequestRefused
	router.st.PutFleetRequest(ctx, x)
	if code, got := router.c.do("POST", "/api/fleet/requests", `{"to":"`+keeper.fp()+`","kind":"backups","passphrase":"a long passphrase"}`); code != 502 || !strings.Contains(failText(got), "keeps") {
		t.Errorf("kept already: %d %v", code, got)
	}
	x.State = store.RequestDone
	router.st.PutFleetRequest(ctx, x)
	// Somebody who may answer requests and not use the NAS's disks: no.
	_, got = router.c.do("GET", "/api/fleet/requests", "")
	keeper.c.do("DELETE", "/api/fleet/peers/"+router.fp(), "")
	if in, _ := keeper.st.FleetRequest(ctx, "in", id); in.State != "ended" || !strings.Contains(in.Problem, "stay") {
		t.Errorf("on the NAS, unpaired: %+v", in)
	}
	router.c.do("DELETE", "/api/fleet/peers/"+keeper.fp(), "")
	if x, _ := router.st.FleetRequest(ctx, "out", id); x.State != "ended" {
		t.Errorf("on the router, unpaired: %+v", x)
	}
}

func TestApprovingBackupsWantsTheNASsDisks(t *testing.T) {
	keeper, router, _ := aRouterAndAKeeper(t)
	_, got := router.c.do("POST", "/api/fleet/requests", `{"to":"`+keeper.fp()+`","kind":"backups","passphrase":"a long passphrase"}`)
	keeper.st.AddRoleGrants(context.Background(), "operator", []string{"core.fleet.pair"})
	w := &panelClient{t: t, h: keeper.srv.Handler()}
	w.signIn("watcher", "watcher pass 1")
	if code, out := w.do("POST", "/api/fleet/requests/in/"+got["id"].(string)+"/approve", `{}`); code != 403 || !strings.Contains(failText(out), "disk") {
		t.Errorf("%d %v", code, out)
	}
	// A panel that is not a NAS: not asked.
	keeper.c.do("POST", "/api/fleet/requests/in/"+got["id"].(string)+"/refuse", "")
	requestsOf(t, router, "out")
	withModules(t, keeper, map[string]bool{"nas": false})
	if code, out := router.c.do("POST", "/api/fleet/requests", `{"to":"`+keeper.fp()+`","kind":"backups","passphrase":"a long passphrase"}`); code != 502 || !strings.Contains(failText(out), "not a NAS") {
		t.Errorf("not a NAS: %d %v", code, out)
	}
}

// raw is a GET with the body as it came, for a download.
func (c *panelClient) raw(path string) (int, http.Header, []byte) {
	req := httptest.NewRequest("GET", path, nil)
	req.RemoteAddr = "192.168.1.20:5000"
	if c.cookie != nil {
		req.AddCookie(c.cookie)
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	return rec.Code, rec.Header(), rec.Body.Bytes()
}

// The NAS's own admin reaches what it keeps for a panel -- also after that
// panel was reinstalled and is somebody new to the NAS (decision 370).
func TestTheNASsAdminDownloadsTheBackupsItKeeps(t *testing.T) {
	keeper, router, k := aRouterAndAKeeper(t)
	ctx := context.Background()
	_, got := router.c.do("POST", "/api/fleet/requests", `{"to":"`+keeper.fp()+`","kind":"backups","passphrase":"a long passphrase"}`)
	id := got["id"].(string)
	/* Times not come yet are left out, not sent as the year 1: a backup
	 * never sent read "the last 1 Jan 1" on the operator's NAS. */
	for _, x := range append(requestsOf(t, router, "out"), requestsOf(t, keeper, "in")...) {
		if _, has := x["last_at"]; has {
			t.Errorf("last_at, none sent: %v", x)
		}
		if _, has := x["decided_at"]; has {
			t.Errorf("decided_at, not decided: %v", x)
		}
	}
	// Waiting: nothing kept, nothing listed.
	if code, got := keeper.c.do("GET", "/api/backups-kept", ""); code != 200 || len(got["kept"].([]any)) != 0 {
		t.Errorf("kept, waiting: %d %v", code, got)
	}
	if code, _ := keeper.c.do("GET", "/api/fleet/requests/in/"+id+"/backups", ""); code != 404 {
		t.Errorf("waiting: %d", code)
	}
	keeper.c.do("POST", "/api/fleet/requests/in/"+id+"/approve", `{}`)
	x, _ := router.st.FleetRequest(ctx, "out", id)
	x = router.srv.sendBackup(ctx, router.srv.fleetReady(), x, true)
	router.srv.sendBackup(ctx, router.srv.fleetReady(), x, true)
	if in := requestsOf(t, keeper, "in"); in[0]["last_at"] == nil || in[0]["decided_at"] == nil {
		t.Errorf("sent and decided, not said: %v", in[0])
	}
	// The NAS page's list: the panel, its disk, what is there.
	code, got := keeper.c.do("GET", "/api/backups-kept", "")
	kept, _ := got["kept"].([]any)
	if code != 200 || len(kept) != 1 {
		t.Fatalf("kept: %d %v", code, got)
	}
	one := kept[0].(map[string]any)
	sealed, _ := base64.StdEncoding.DecodeString(k.archive)
	if one["id"] != id || one["panel"] != requestsOf(t, keeper, "in")[0]["peer_name"] || one["panel"] == "" || one["disk"] != "/srv/disk1" || one["state"] != "done" ||
		one["bytes"] != float64(2*len(sealed)) || len(one["backups"].([]any)) != 2 || one["last_at"] == nil {
		t.Errorf("kept: %v", one)
	}
	// The panel unpaired, as a reinstalled one would be: still there.
	keeper.c.do("DELETE", "/api/fleet/peers/"+router.fp(), "")
	code, got = keeper.c.do("GET", "/api/fleet/requests/in/"+id+"/backups", "")
	list, _ := got["backups"].([]any)
	if code != 200 || len(list) != 2 {
		t.Fatalf("listed: %d %v", code, got)
	}
	name := list[0].(map[string]any)["name"].(string)
	want, _ := base64.StdEncoding.DecodeString(k.archive)
	code, h, body := keeper.c.raw("/api/fleet/requests/in/" + id + "/backups/" + name)
	if code != 200 || string(body) != string(want) || h.Get("Content-Disposition") != `attachment; filename="`+name+`"` ||
		h.Get("Content-Type") != "application/octet-stream" || !strings.Contains(h.Get("Cache-Control"), "no-store") {
		t.Errorf("downloaded: %d %v %d bytes", code, h, len(body))
	}
	for _, p := range []string{"/backups/nothing.panelbackup", "/backups/x.txt"} {
		if code, _, _ := keeper.c.raw("/api/fleet/requests/in/" + id + p); code != 404 {
			t.Errorf("%s: %d", p, code)
		}
	}
	if code, _ := keeper.c.do("GET", "/api/fleet/requests/in/nope/backups", ""); code != 404 {
		t.Errorf("no such request: %d", code)
	}
	// Not the requests of another kind.
	in, _ := keeper.st.FleetRequest(ctx, "in", id)
	in.ID, in.Kind = "a-share", KindShare
	keeper.st.PutFleetRequest(ctx, in)
	if code, _ := keeper.c.do("GET", "/api/fleet/requests/in/a-share/backups", ""); code != 404 {
		t.Errorf("a share: %d", code)
	}
	// Somebody who may answer requests but is not an admin: no.
	keeper.st.AddRoleGrants(ctx, "operator", []string{"core.fleet.pair", "core.fleet.read"})
	w := &panelClient{t: t, h: keeper.srv.Handler()}
	w.signIn("watcher", "watcher pass 1")
	if code, _ := w.do("GET", "/api/fleet/requests/in/"+id+"/backups", ""); code != 403 {
		t.Errorf("not an admin, listed: %d", code)
	}
	if code, _, _ := w.raw("/api/fleet/requests/in/" + id + "/backups/" + name); code != 403 {
		t.Errorf("not an admin, downloaded: %d", code)
	}
	if code, _ := w.do("GET", "/api/backups-kept", ""); code != 403 {
		t.Errorf("not an admin nor managing the NAS, listed: %d", code)
	}
	// Somebody who manages the NAS: listed.
	keeper.st.AddRoleGrants(ctx, "operator", []string{"nas.manage"})
	if code, got := w.do("GET", "/api/backups-kept", ""); code != 200 || len(got["kept"].([]any)) != 1 {
		t.Errorf("managing the NAS: %d %v", code, got)
	}
}

// The edges: what is refused, when it is due, what is said, by the clock.
func TestBackupsAtTheirEdges(t *testing.T) {
	fleetGroup(t)
	k := newFakeKeeper(t)
	var clock atomic.Value
	clock.Store(time.Date(2026, 10, 11, 12, 0, 0, 0, time.Local))
	keeper := mkTestPanelWith(t, func(c *Config) { c.Broker = fakeBroker(t, k.verbs()) })
	withModules(t, keeper, map[string]bool{"nas": true})
	router := mkTestPanelWith(t, func(c *Config) {
		c.Broker = fakeBroker(t, k.verbs())
		c.Now = func() time.Time { return clock.Load().(time.Time) }
	})
	pairPanels(t, router, keeper)
	ctx := context.Background()
	ask := func(pass string) (int, map[string]any) {
		return router.c.do("POST", "/api/fleet/requests", `{"to":"`+keeper.fp()+`","kind":"backups","passphrase":"`+pass+`"}`)
	}
	// Seven letters, though fourteen bytes: no. Eight: yes.
	if code, _ := ask("\u00e9\u00e9\u00e9\u00e9\u00e9\u00e9\u00e9"); code != 400 {
		t.Errorf("seven: %d", code)
	}
	// Asked, then ended there before an answer: no folder, nothing kept or listed.
	code, got := ask("12345678")
	if code != 200 {
		t.Fatalf("eight: %d %v", code, got)
	}
	early := got["id"].(string)
	f := router.srv.fleetReady()
	p, _ := router.st.Peer(ctx, keeper.fp())
	if err := router.srv.askPeer(ctx, f, p, "POST", "/fleet/v1/requests/"+early+"/end", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := router.srv.askPeer(ctx, f, p, "GET", "/fleet/v1/backups", nil, &map[string]any{}); err == nil {
		t.Error("listed with no folder")
	}
	if code, _ := keeper.c.do("GET", "/api/fleet/requests/in/"+early+"/backups", ""); code != 404 {
		t.Errorf("the NAS listed one with no folder: %d", code)
	}
	if code, _ := router.c.do("POST", "/api/fleet/requests/out/"+early+"/stop", ""); code != 404 {
		t.Errorf("stopped one not done: %d", code)
	}
	x, _ := router.st.FleetRequest(ctx, "out", early)
	x.State = store.RequestEnded
	router.st.PutFleetRequest(ctx, x)
	// Kept, and asked again: no, from here.
	_, got = ask("12345678")
	id := got["id"].(string)
	keeper.c.do("POST", "/api/fleet/requests/in/"+id+"/approve", `{}`)
	requestsOf(t, router, "out")
	if code, got := ask("12345678"); code != 409 {
		t.Errorf("asked while kept: %d %v", code, got)
	}
	// What the NAS refuses to keep: a name not a backup's; what its broker would not.
	if err := router.srv.askPeer(ctx, f, p, "POST", "/fleet/v1/backups", map[string]any{"name": "x.txt", "data": "eA=="}, nil); err == nil {
		t.Error("kept a name not a backup's")
	}
	k.putFail = "the disk is full"
	if err := router.srv.askPeer(ctx, f, p, "POST", "/fleet/v1/backups", map[string]any{"name": "a.panelbackup", "data": "eA=="}, nil); err == nil || !strings.Contains(err.Error(), "the disk is full") {
		t.Errorf("not kept: %v", err)
	}
	k.putFail = ""
	if len(k.put) != 0 {
		t.Errorf("kept: %v", k.put)
	}
	// By the clock: at noon, not due; at three, sent; and the NAS says when.
	settle := func(at time.Time) {
		clock.Store(at)
		router.srv.settleOut(ctx, f)
	}
	settle(time.Date(2026, 10, 11, 12, 0, 0, 0, time.Local))
	if len(k.put) != 0 {
		t.Errorf("sent at noon: %v", k.put)
	}
	settle(time.Date(2026, 10, 12, 3, 0, 0, 0, time.Local))
	if len(k.put) != 1 {
		t.Fatalf("not sent at three: %v", k.put)
	}
	if in, _ := keeper.st.FleetRequest(ctx, "in", id); in.LastAt.IsZero() {
		t.Error("the NAS does not say when the last came")
	}
	// When it is due.
	x, _ = router.st.FleetRequest(ctx, "out", id)
	fresh := func() {
		router.srv.tries().mu.Lock()
		router.srv.tries().last = map[string]time.Time{}
		router.srv.tries().mu.Unlock()
	}
	fresh()
	night := time.Date(2026, 10, 13, 3, 0, 0, 0, time.Local)
	x.LastAt = night.Add(-19 * time.Hour)
	if router.srv.backupDue(x, night) {
		t.Error("due 19 hours after the last")
	}
	x.LastAt = night.Add(-21 * time.Hour)
	if !router.srv.backupDue(x, night) {
		t.Error("not due 21 hours after the last")
	}
	x.LastAt = night.Add(-48 * time.Hour)
	if router.srv.backupDue(x, night.Add(-2*time.Hour)) || router.srv.backupDue(x, night.Add(2*time.Hour)) {
		t.Error("due outside 2 to 5")
	}
	x.LastAt = night.Add(-21 * time.Hour)
	router.srv.tries().last[x.ID] = night.Add(-10 * time.Minute)
	if router.srv.backupDue(x, night) {
		t.Error("tried again within half an hour")
	}
	router.srv.tries().last[x.ID] = night.Add(-31 * time.Minute)
	if !router.srv.backupDue(x, night) {
		t.Error("not tried again after half an hour")
	}
	// Unchanged: nothing sent, and what was wrong before is said no longer.
	x.Problem = "The last backup was not kept on it: it did not answer"
	router.st.PutFleetRequest(ctx, x)
	x = router.srv.sendBackup(ctx, f, x, false)
	if len(k.put) != 1 || x.Problem != "" {
		t.Errorf("unchanged: %v %q", k.put, x.Problem)
	}
	if y, _ := router.st.FleetRequest(ctx, "out", id); y.Problem != "" {
		t.Errorf("unchanged, kept as: %q", y.Problem)
	}
	// What the NAS keeps that is not a backup's name, or not a backup: not sent back.
	in, _ := keeper.st.FleetRequest(ctx, "in", id)
	folder := in.Mount
	k.mu.Lock()
	k.files[folder]["x.txt"] = []byte("x")
	k.files[folder]["router-2026-01-01-0300.panelbackup"] = []byte("not a backup")
	k.mu.Unlock()
	if err := router.srv.askPeer(ctx, f, p, "GET", "/fleet/v1/backups/x.txt", nil, &map[string]any{}); err == nil {
		t.Error("sent back a name not a backup's")
	}
	if code, _, _ := keeper.c.raw("/api/fleet/requests/in/" + id + "/backups/x.txt"); code != 404 {
		t.Errorf("downloaded a name not a backup's: %d", code)
	}
	if code, got := router.c.do("POST", "/api/backup/nas/fetch", `{"request":"`+id+`","name":"router-2026-01-01-0300.panelbackup"}`); code != 502 || !strings.Contains(failText(got), "not a backup") {
		t.Errorf("fetched what is not a backup: %d %v", code, got)
	}
	// A request of another kind is not one to fetch by.
	router.st.PutFleetRequest(ctx, store.FleetRequest{ID: "a-share", Direction: "out", Peer: keeper.fp(), PeerName: "nas", Kind: KindShare,
		State: store.RequestDone, MadeAt: time.Now()})
	if code, _ := router.c.do("POST", "/api/backup/nas/fetch", `{"request":"a-share","name":"`+strings.TrimPrefix(k.put[0], folder+"/")+`"}`); code != 404 {
		t.Errorf("fetched by a share: %d", code)
	}
	// Stopped: the NAS says why, and Back up now is no more.
	router.c.do("POST", "/api/fleet/requests/out/"+id+"/stop", "")
	trail, _ := keeper.st.ListAudit(ctx, store.AuditQuery{Action: "core.fleet.request.end"})
	if len(trail) == 0 || !strings.Contains(trail[0].Detail, "sends its backups here no longer") {
		t.Errorf("the NAS's trail: %+v", trail)
	}
	if code, _ := router.c.do("POST", "/api/fleet/requests/out/"+id+"/backup", ""); code != 404 {
		t.Errorf("backed up once stopped: %d", code)
	}
}

// The backups a NAS keeps, as a card (1.185.0): a row a panel, off when none.
func TestTheKeptCard(t *testing.T) {
	last := time.Date(2026, 10, 11, 3, 2, 0, 0, time.Local)
	c := keptCard(nil)
	if c.Level != cards.LevelOff || c.Status.Text != "None kept" || c.Validate() != nil {
		t.Errorf("none: %+v", c)
	}
	k := []keptFor{{Panel: "router", State: store.RequestDone, LastAt: &last, Bytes: 3 * 48213, Backups: make([]nas.KeptBackup, 3)},
		{Panel: "cottage", State: store.RequestDone, Backups: []nas.KeptBackup{}},
		{Panel: "old", State: store.RequestEnded, Bytes: 9, Backups: make([]nas.KeptBackup, 1)},
		{Panel: "lost", State: store.RequestDone, Problem: "They could not be read: gone"}}
	c = keptCard(k)
	want := []string{"router|every night · the last 11 Oct 2026, 03:02 · 3 kept, 141K|", "cottage|every night · none yet · none kept|",
		"old|sent here no longer · 1 kept, 9B|", "lost|They could not be read: gone|warn"}
	if c.Level != cards.LevelGood || c.Status.Text != "Keeps the backups of 3 panels" || len(c.Status.Rows) != 4 || c.Validate() != nil {
		t.Fatalf("kept: %+v", c)
	}
	for i, r := range c.Status.Rows {
		if got := r.Name + "|" + r.Detail + "|" + r.Level; got != want[i] {
			t.Errorf("%s, not %s", got, want[i])
		}
	}
	if c := keptCard(k[:1]); c.Status.Text != "Keeps the backups of router" {
		t.Errorf("one: %s", c.Status.Text)
	}
	if c := keptCard(k[2:3]); c.Status.Text != "Kept from before; none come now" {
		t.Errorf("ended: %s", c.Status.Text)
	}
	var many []keptFor
	for i := 0; i < 14; i++ {
		many = append(many, keptFor{Panel: "p", State: store.RequestDone})
	}
	if c := keptCard(many); len(c.Status.Rows) != 12 || c.Validate() != nil || c.Status.Text != "Keeps the backups of 14 panels" {
		t.Errorf("fourteen: %d %s", len(c.Status.Rows), c.Status.Text)
	}
	// On a NAS only, asked for with the rest of the core's cards.
	keeper, router, _ := aRouterAndAKeeper(t)
	has := func(p *testPanel) bool {
		for _, e := range p.srv.homeCatalog() {
			if e.Key == "core/kept" {
				return e.Perm == "nas.manage" && !e.Default
			}
		}
		return false
	}
	if !has(keeper) || has(router) {
		t.Errorf("offered: NAS %v, router %v", has(keeper), has(router))
	}
	got := keeper.srv.coreCards(context.Background(), []homeEntry{{Key: "core/kept", Module: "core", Decl: cards.Decl{ID: "kept"}}})
	if c, ok := got["kept"]; !ok || c.Level != cards.LevelOff {
		t.Errorf("made: %+v", got)
	}
}
