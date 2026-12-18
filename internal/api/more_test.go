package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	bserver "panel/internal/broker/server"
	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/nftusage"
	"panel/internal/store"
)

/* Asking for more time without signing in (1.229.0): the page knows the
 * device by its address and its owner by the device. "Your internet is
 * on" before; "Your internet time is up" with the button once the day's
 * time is used; asked, and asked once; "said no", and when to ask again;
 * asked again, given. A pause by hand says who and has no button; a
 * device nobody owns and an address nobody has say so. A form from
 * elsewhere is refused. */
func TestMoreTimeIsAskedForWithoutSigningIn(t *testing.T) {
	real := time.Now()
	clock := time.Date(real.Year(), real.Month(), real.Day(), 12, 0, 0, 0, real.Location())
	var cmu sync.Mutex
	now := func() time.Time { cmu.Lock(); defer cmu.Unlock(); return clock }
	step := func(d time.Duration) { cmu.Lock(); clock = clock.Add(d); cmu.Unlock() }

	const phone, stray = "aa:bb:cc:00:00:01", "aa:bb:cc:00:00:02"
	var mu sync.Mutex
	counts := map[string]nftusage.Count{}
	reg := bserver.NewRegistry()
	reg.Add(&bserver.Verb{Name: "core.usage.read", Module: "core", CoreOnly: true, HighVolume: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a struct {
				MACs []string `json:"macs"`
			}
			json.Unmarshal(req.Args, &a)
			mu.Lock()
			defer mu.Unlock()
			got := map[string]nftusage.Count{}
			for _, m := range a.MACs {
				got[m] = counts[m]
			}
			return bserver.UsageReading{Available: true, Since: time.Unix(0, 0), Devices: got}, nil
		}})
	pauses := bserver.NewPauses(bserver.PausesConfig{Path: filepath.Join(t.TempDir(), "paused.json"),
		Available: func() bool { return true }, Logger: log.New(io.Discard, "", 0), Now: now})
	bserver.RegisterPauseVerbs(reg, pauses)
	dir, _ := os.MkdirTemp("", "brk")
	t.Cleanup(func() { os.RemoveAll(dir) })
	aud, _ := bserver.NewAuditor(filepath.Join(dir, "audit.log"))
	bsrv, err := bserver.New(bserver.Config{SocketPath: filepath.Join(dir, "b.sock"), SocketGroup: -1,
		Registry: reg, Auditor: aud, Logger: log.New(io.Discard, "", 0),
		Callers: []bserver.Caller{{UID: uint32(os.Getuid()), Module: "core"}}})
	if err != nil {
		t.Fatal(err)
	}
	bsrv.Listen()
	go bsrv.Serve()
	t.Cleanup(func() { bsrv.Close() })
	client := broker.NewClient(filepath.Join(dir, "b.sock"), 5*time.Second)
	t.Cleanup(func() { client.Close() })
	st, _ := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	st.CreateUser(ctx, "mom", "Mom", "household pass 1", []string{"household"})
	st.CreateUser(ctx, "admin1", "Robin", "admin pass 1", []string{"admin"})
	st.AddPerson(ctx, "Mom", "blue", "mom")
	kidP, _ := st.AddPerson(ctx, "Kees", "green", "")
	st.SetDeviceOwner(ctx, phone, kidP.ID)
	st.RecordDevicesSeen(ctx, []string{phone, stray}, nil, nil, map[string]string{phone: "kees-ipad"})

	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	api := New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, log.New(io.Discard, "", 0)), Broker: client,
		UpgradeDir: t.TempDir(), BlocklistDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), CookieName: "s",
		Now: now, PanelURL: "https://panel.test"})

	// The net module's neighbours: Kees's iPad, and a device nobody owns.
	root := t.TempDir()
	sock := filepath.Join(root, "net.sock")
	manifest, err := os.ReadFile("../../etc/module-net.json")
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "net"), 0o755)
	os.WriteFile(filepath.Join(root, "net", "module.json"),
		[]byte(strings.Replace(string(manifest), "/run/panel/mod/net.sock", sock, 1)), 0o644)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/clients" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"clients":[{"mac":"AA:BB:CC:00:00:01","addresses":[{"addr":"192.168.50.2","family":"inet"},{"addr":"fd00::2","family":"inet6"}]},
			{"mac":"%s","addresses":[{"addr":"192.168.50.3","family":"inet"}]}]}`, stray)
	})}
	go hs.Serve(ln)
	t.Cleanup(func() { hs.Close() })
	if probs := api.cfg.Modules.Load(root); len(probs) > 0 {
		t.Fatal(probs)
	}
	api.cfg.Modules.Recheck()

	mom := &panelClient{t: t, h: api.Handler()}
	mom.signIn("mom", "household pass 1")
	admin := &panelClient{t: t, h: api.Handler()}
	admin.signIn("admin1", "admin pass 1")

	// The page, as port 80 serves it: the connection's own address.
	page := api.MoreHandler(false)
	open := func(from, method string, head map[string]string) (int, string, http.Header) {
		t.Helper()
		req := httptest.NewRequest(method, "http://192.168.50.1/more", nil)
		req.RemoteAddr = net.JoinHostPort(from, "50000")
		for k, v := range head {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		page.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String(), rec.Header()
	}
	says := func(from string, want ...string) string {
		t.Helper()
		_, body, _ := open(from, "GET", nil)
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("from %s, %q missing in\n%s", from, w, body)
			}
		}
		return body
	}
	ask := func() int {
		t.Helper()
		code, _, h := open("192.168.50.2", "POST", map[string]string{"Origin": "http://192.168.50.1", "Sec-Fetch-Site": "same-origin"})
		if code == http.StatusSeeOther && h.Get("Location") != "/more" {
			t.Errorf("asked, and sent to %q", h.Get("Location"))
		}
		return code
	}

	says("192.168.50.9", "panel can’t tell which device this is")
	says("192.168.50.3", "panel doesn’t know whose device this is")
	if b := says("192.168.50.2", "Your internet is on, Kees"); strings.Contains(b, "<form") {
		t.Errorf("a button with nothing paused:\n%s", b)
	}
	if _, _, h := open("192.168.50.2", "GET", nil); h.Get("Cache-Control") != "no-store" || h.Get("Set-Cookie") != "" ||
		!strings.Contains(h.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Errorf("headers: %v", h)
	}

	// Kees's day: two minutes, then used up.
	if _, got := mom.do("POST", "/api/household/allowance", fmt.Sprintf(`{"person":%d,"school":2,"weekend":2}`, kidP.ID)); got["ok"] != true {
		t.Fatalf("allowance: %v", got)
	}
	for i := 0; i < 4; i++ {
		step(time.Minute)
		mu.Lock()
		c := counts[phone]
		c.Packets += 500
		counts[phone] = c
		mu.Unlock()
		api.usageTick(ctx)
	}
	up := says("192.168.50.2", "Your internet time is up, Kees", "Today’s 2 min are used.", `<form method="post" action="/more">`,
		"Ask for more time", "will see it on panel’s household page", "kees-ipad", "The printer and other things at home still work.")
	if !strings.Contains(up, "Robin") || !strings.Contains(up, "Mom") {
		t.Errorf("who answers isn't named:\n%s", up)
	}
	// Its IPv6 address is the same device.
	says("fd00::2", "Your internet time is up, Kees")

	// A form from elsewhere.
	for _, h := range []map[string]string{{"Origin": "http://evil.example"}, {"Sec-Fetch-Site": "cross-site"}} {
		if code, _, _ := open("192.168.50.2", "POST", h); code != http.StatusForbidden {
			t.Errorf("a form from elsewhere, %v: %d", h, code)
		}
	}
	if n := len(api.loadAsks(ctx)); n != 0 {
		t.Fatalf("asked from elsewhere: %d", n)
	}

	// Asked, once; as the device.
	if code := ask(); code != http.StatusSeeOther {
		t.Fatalf("asking: %d", code)
	}
	asked := says("192.168.50.2", "Asked. Waiting for an answer", `http-equiv="refresh"`)
	if strings.Contains(asked, "<form") {
		t.Errorf("a button while asked:\n%s", asked)
	}
	ask()
	asks := api.loadAsks(ctx)
	if len(asks) != 1 || asks[0].Person != kidP.ID || asks[0].By != "device kees-ipad" || asks[0].State != "open" {
		t.Fatalf("the asks: %+v", asks)
	}
	if _, got := mom.do("GET", "/api/household", ""); len(got["asks"].([]any)) != 1 {
		t.Errorf("not on the household page: %v", got["asks"])
	}

	// No, this time: and when to ask again.
	if _, got := mom.do("POST", "/api/household/answer", `{"id":"`+asks[0].ID+`","answer":"refuse"}`); got["ok"] != true {
		t.Fatalf("saying no: %v", got)
	}
	again := now().Add(10 * time.Minute).Format("15:04")
	if b := says("192.168.50.2", "Mom said no this time", "You can ask again from "+again); strings.Contains(b, "<form") {
		t.Errorf("a button before the ten minutes:\n%s", b)
	}
	if code := ask(); code == http.StatusSeeOther {
		t.Error("asked again within ten minutes")
	}
	step(11 * time.Minute)
	says("192.168.50.2", "Mom said no this time", "Ask again")
	if code := ask(); code != http.StatusSeeOther {
		t.Fatalf("asking again: %d", code)
	}
	/* Given another way -- More time on Kees, not on the ask (1.229.1):
	 * the ask is answered by it, not left on top of the app for an hour. */
	if _, got := mom.do("POST", "/api/household/allowance-extra", fmt.Sprintf(`{"person":%d,"kind":"add","minutes":30}`, kidP.ID)); got["ok"] != true {
		t.Fatalf("giving: %v", got)
	}
	asks = api.loadAsks(ctx)
	if x := asks[len(asks)-1]; x.State != "given" || x.Minutes != 30 || x.Answered != "mom" {
		t.Fatalf("the ask, after More time: %+v", x)
	}
	if _, got := mom.do("GET", "/api/household", ""); fmt.Sprint(got["asks"]) != "[]" && strings.Contains(fmt.Sprint(got["asks"]), "state:open") {
		t.Errorf("still open on the household page: %v", got["asks"])
	}
	if b := says("192.168.50.2", "Mom gave you 30&nbsp;min more", "The internet is back on"); strings.Contains(b, "printer") {
		t.Errorf("the footer of a pause, with nothing paused:\n%s", b)
	}

	// Paused by hand: who, and no button.
	if _, got := admin.do("POST", "/api/device-pause", `{"mac":"`+phone+`"}`); got["ok"] != true {
		t.Fatalf("pausing: %v", got)
	}
	if b := says("192.168.50.2", "Robin paused the internet on this device", "isn’t possible for this pause"); strings.Contains(b, "<form") {
		t.Errorf("a button for a pause by hand:\n%s", b)
	}
	if code := ask(); code == http.StatusSeeOther {
		t.Error("asked about a pause by hand")
	}

	/* An ask from somebody nothing pauses (1.229.2): answered with time,
	 * it's closed with a word why, not left open on top of the app. */
	aiden, _ := st.AddPerson(ctx, "Aiden", "orange", "")
	api.saveAsks(ctx, append(api.loadAsks(ctx), timeAsk{ID: "a1", Person: aiden.ID, Name: "Aiden", At: now().Unix(), State: "open"}))
	_, got := mom.do("POST", "/api/household/answer", `{"id":"a1","answer":"give","minutes":15}`)
	if got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), "Aiden isn't paused now, so there was nothing to give. The ask is closed.") {
		t.Errorf("answered, nothing pausing him: %v", got)
	}
	for _, x := range api.loadAsks(ctx) {
		if x.ID == "a1" && (x.State != "closed" || x.Answered != "mom") {
			t.Errorf("the ask: %+v", x)
		}
	}
	_, hh := mom.do("GET", "/api/household", "")
	for _, a := range hh["asks"].([]any) {
		if a.(map[string]any)["state"] == "open" {
			t.Errorf("still open: %v", hh["asks"])
		}
	}
	if _, again := mom.do("POST", "/api/household/answer", `{"id":"a1","answer":"give","minutes":15}`); !strings.Contains(fmt.Sprint(again["problem"]), "closed already") {
		t.Errorf("answered again: %v", again)
	}
}

func TestTheWordsOfTheMorePage(t *testing.T) {
	for m, want := range map[int]string{45: "45 min", 60: "1 hour", 90: "1 hour 30 min", 120: "2 hours", 150: "2 hours 30 min"} {
		if got := minutesWords(m); got != want {
			t.Errorf("%d: %q", m, got)
		}
	}
	if joinNames([]string{"A", "B", "C"}) != "A, B and C" || joinNames([]string{"A"}) != "A" || joinNames(nil) != "" {
		t.Error("names")
	}
	now := time.Date(2026, 12, 18, 19, 40, 0, 0, time.Local)
	for at, want := range map[time.Time]string{
		now.Add(35 * time.Minute):                       "at 20:15",
		time.Date(2026, 12, 19, 7, 0, 0, 0, time.Local): "tomorrow at 07:00",
		time.Date(2026, 12, 21, 7, 0, 0, 0, time.Local): "on Monday at 07:00",
		time.Date(2027, 1, 2, 7, 0, 0, 0, time.Local):   "on 2 Jan at 07:00",
	} {
		if got := backWords(at, now); got != want {
			t.Errorf("%v: %q, want %q", at, got, want)
		}
	}
	for _, c := range []struct {
		h    map[string]string
		host string
		ok   bool
	}{
		{map[string]string{}, "192.168.50.1", true},
		{map[string]string{"Origin": "http://192.168.50.1", "Sec-Fetch-Site": "same-origin"}, "192.168.50.1", true},
		{map[string]string{"Origin": "http://evil.example"}, "192.168.50.1", false},
		{map[string]string{"Sec-Fetch-Site": "cross-site"}, "192.168.50.1", false},
		{map[string]string{"Sec-Fetch-Site": "same-site"}, "192.168.50.1", false},
	} {
		r := httptest.NewRequest("POST", "http://"+c.host+"/more", nil)
		for k, v := range c.h {
			r.Header.Set(k, v)
		}
		if sameOrigin(r) != c.ok {
			t.Errorf("%v: %v", c.h, !c.ok)
		}
	}
}
