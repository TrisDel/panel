package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	bserver "panel/internal/broker/server"
	"panel/internal/cards"
	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/nftusage"
	"panel/internal/notify"
	"panel/internal/pausesched"
	"panel/internal/store"
)

/* Notifications (1.205.0, decisions 417-420), caught on their way out:
 * who may have which; a topic made, a bad one and a bad address refused;
 * a problem said to the administrator and not to Sam; new devices said
 * together; "10 minutes left" once per amount; bedtime in ten minutes,
 * once; Sam asking for more time, Mom (no rules of her own) and the
 * administrator asked, Sam not answering his own; the answer from the
 * notification without a session -- an email's link only asking, a
 * forged one refused, the second press too late; the time given, and Sam
 * told. */
func TestNotifications(t *testing.T) {
	real := time.Now()
	clock := time.Date(real.Year(), real.Month(), real.Day(), 12, 0, 0, 0, real.Location())
	var cmu sync.Mutex
	now := func() time.Time { cmu.Lock(); defer cmu.Unlock(); return clock }
	step := func(d time.Duration) { cmu.Lock(); clock = clock.Add(d); cmu.Unlock() }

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
	srv, err := bserver.New(bserver.Config{SocketPath: filepath.Join(dir, "b.sock"), SocketGroup: -1,
		Registry: reg, Auditor: aud, Logger: log.New(io.Discard, "", 0),
		Callers: []bserver.Caller{{UID: uint32(os.Getuid()), Module: "core"}}})
	if err != nil {
		t.Fatal(err)
	}
	srv.Listen()
	go srv.Serve()
	t.Cleanup(func() { srv.Close() })
	client := broker.NewClient(filepath.Join(dir, "b.sock"), 5*time.Second)
	t.Cleanup(func() { client.Close() })
	st, _ := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	st.CreateUser(ctx, "mom", "Mom", "household pass 1", []string{"household"})
	st.CreateUser(ctx, "kid", "Sam", "household pass 2", []string{"household"})
	st.CreateUser(ctx, "admin1", "Robin", "admin pass 1", []string{"admin"})
	momP, _ := st.AddPerson(ctx, "Mom", "blue", "mom")
	kidP, _ := st.AddPerson(ctx, "Sam", "green", "kid")
	_ = momP
	const phone = "aa:bb:cc:00:00:01"
	st.SetDeviceOwner(ctx, phone, kidP.ID)
	st.RecordDevicesSeen(ctx, []string{phone}, nil, nil, map[string]string{phone: "sams-iphone"})

	type caught struct {
		user, channel string
		m             notify.Message
	}
	var smu sync.Mutex
	var sent []caught
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	api := New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, log.New(io.Discard, "", 0)), Broker: client,
		UpgradeDir: t.TempDir(), BlocklistDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), CookieName: "s",
		Now: now, PanelURL: "https://panel.test", NotifyGather: 50 * time.Millisecond,
		NotifySink: func(user, channel string, m notify.Message) {
			smu.Lock()
			sent = append(sent, caught{user, channel, m})
			smu.Unlock()
		}})
	mom := &panelClient{t: t, h: api.Handler()}
	mom.signIn("mom", "household pass 1")
	kid := &panelClient{t: t, h: api.Handler()}
	kid.signIn("kid", "household pass 2")
	admin := &panelClient{t: t, h: api.Handler()}
	admin.signIn("admin1", "admin pass 1")

	// What was sent to whom, waited for: delivery is in the background.
	take := func(want int) []caught {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			smu.Lock()
			n := len(sent)
			smu.Unlock()
			if n >= want || time.Now().After(deadline) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(60 * time.Millisecond) // nothing more than wanted
		smu.Lock()
		defer smu.Unlock()
		got := sent
		sent = nil
		return got
	}
	titles := func(cs []caught) string {
		var out []string
		for _, c := range cs {
			out = append(out, c.user+"/"+c.channel+": "+c.m.Title)
		}
		return strings.Join(out, " | ")
	}
	available := func(c *panelClient) string {
		_, got := c.do("GET", "/api/notify", "")
		var ids []string
		for _, e := range got["available"].([]any) {
			ids = append(ids, e.(map[string]any)["id"].(string))
		}
		return strings.Join(ids, ",")
	}

	// Who may have which. Sam's daily time first: then he's no grown-up.
	_, got := mom.do("POST", "/api/household/allowance", fmt.Sprintf(`{"person":%d,"school":11,"weekend":11}`, kidP.ID))
	if got["ok"] != true {
		t.Fatalf("allowance: %v", got)
	}
	if a := available(admin); a != "problems,devices,apps,requests,kids" {
		t.Errorf("the administrator's: %s", a)
	}
	if a := available(mom); a != "requests,kids" {
		t.Errorf("Mom's: %s", a)
	}
	if a := available(kid); a != "time" {
		t.Errorf("Sam's: %s", a)
	}

	// Settings: a topic made; a short one, a bad address refused; what isn't his dropped.
	_, got = kid.do("POST", "/api/notify", `{"ntfy":"sam"}`)
	if got["ok"] != false {
		t.Errorf("a guessable topic taken: %v", got)
	}
	_, got = kid.do("POST", "/api/notify", `{"email":"sam@x.nl, boss@x.nl"}`)
	if got["ok"] != false {
		t.Errorf("two addresses taken: %v", got)
	}
	_, got = kid.do("POST", "/api/notify", `{"ntfy":"new","events":["time","problems"]}`)
	if got["ok"] != true {
		t.Fatalf("Sam's: %v", got)
	}
	_, got = kid.do("GET", "/api/notify", "")
	if topic, _ := got["ntfy"].(string); !strings.HasPrefix(topic, "panel-") || len(topic) != 32 || fmt.Sprint(got["events"]) != "[time]" {
		t.Errorf("Sam's, kept: %v", got)
	}
	if _, ok := got["smtp"]; ok {
		t.Errorf("Sam sees the mail server")
	}
	if code, _ := kid.do("GET", "/api/notify?user=admin1", ""); code != http.StatusForbidden {
		t.Errorf("Sam read the administrator's: %d", code)
	}
	admin.do("POST", "/api/notify", `{"ntfy":"new","email":"robin@example.nl","events":["problems","devices","requests"]}`)
	mom.do("POST", "/api/notify", `{"ntfy":"new","events":["requests"]}`)
	// The mail server: a password not sent in the clear.
	_, got = admin.do("POST", "/api/notify/smtp", `{"host":"smtp.example.nl","port":25,"security":"none","username":"t","password":"p","from":"panel@example.nl"}`)
	if got["ok"] != false {
		t.Errorf("a password in the clear: %v", got)
	}
	_, got = admin.do("POST", "/api/notify/smtp", `{"host":"smtp.example.nl","port":587,"security":"starttls","username":"t","password":"p","from":"panel@example.nl"}`)
	if got["ok"] != true {
		t.Errorf("the mail server: %v", got)
	}
	_, got = admin.do("GET", "/api/notify", "")
	if s, _ := got["smtp"].(map[string]any); s["password"] != "kept" || got["email_ready"] != true {
		t.Errorf("the mail server, as shown: %v", got)
	}
	if code, _ := mom.do("POST", "/api/notify/smtp", `{"host":""}`); code != http.StatusForbidden {
		t.Errorf("Mom set the mail server: %d", code)
	}
	take(0)

	// A problem: to the administrator, both ways; nobody else.
	api.addMoment(ctx, store.Moment{Source: "core", Kind: "health", Level: cards.LevelBad, Text: "The internet is down", Link: "household"})
	if got := take(2); titles(got) != "admin1/ntfy: The internet is down | admin1/email: The internet is down" || got[0].m.Priority != 4 ||
		got[0].m.Click != "https://panel.test/#household" {
		t.Errorf("a problem: %s %+v", titles(got), got)
	}
	// What isn't one: nothing.
	api.addMoment(ctx, store.Moment{Source: "core", Kind: "household", Level: cards.LevelGood, Text: "Mom paused Sam's internet"})
	if got := take(0); len(got) != 0 {
		t.Errorf("not a problem, sent: %s", titles(got))
	}
	// New devices, together; the first sweep's "Found" not at all.
	api.addMoment(ctx, store.Moment{Source: "core", Kind: "device", Text: "Found 12 devices"})
	api.addMoment(ctx, store.Moment{Source: "core", Kind: "device", Text: "New device: iPhone", Dedupe: "a"})
	api.addMoment(ctx, store.Moment{Source: "core", Kind: "device", Text: "New device: iPad", Dedupe: "b"})
	if got := take(2); titles(got) != "admin1/ntfy: 2 new devices on the network | admin1/email: 2 new devices on the network" ||
		!strings.Contains(got[0].m.Body, "iPad") {
		t.Errorf("new devices: %s", titles(got))
	}

	// Ten minutes left: Sam's 11, one used (the first reading only starts counting).
	minute := func(n uint64) {
		step(time.Minute)
		mu.Lock()
		c := counts[phone]
		c.Packets += n
		counts[phone] = c
		mu.Unlock()
		api.usageTick(ctx)
	}
	minute(500)
	minute(500)
	if got := take(1); titles(got) != "kid/ntfy: 10 minutes of internet left today" {
		t.Errorf("ten minutes left: %s", titles(got))
	}
	minute(500)
	if got := take(0); len(got) != 0 {
		t.Errorf("said again: %s", titles(got))
	}

	// Sam asks; Mom and the administrator are asked, with buttons.
	_, got = kid.do("POST", "/api/household/ask", `{}`)
	if got["ok"] != true {
		t.Fatalf("asking: %v", got)
	}
	_, again := kid.do("POST", "/api/household/ask", `{}`)
	if again["ok"] != false {
		t.Errorf("asked twice: %v", again)
	}
	asked := take(3)
	var momAsk notify.Message
	for _, c := range asked {
		if c.user == "mom" {
			momAsk = c.m
		}
	}
	if len(asked) != 3 || momAsk.Title != "Sam asks for more time" || len(momAsk.Actions) != 4 ||
		momAsk.Actions[0].Label != "15 min" || momAsk.Actions[2].Label != "1 hour" || momAsk.Actions[3].Label != "Say no" || !momAsk.Actions[3].Quiet || momAsk.Actions[3].POST {
		t.Fatalf("asked: %s %+v", titles(asked), momAsk)
	}
	give := momAsk.Actions[1] // 30 min
	if !give.POST || give.URL != "https://panel.test/api/notify/answer" || !strings.Contains(give.EmailURL, "?t=") {
		t.Errorf("the Give button: %+v", give)
	}
	// Sam can't answer his own on the page.
	_, page := kid.do("GET", "/api/household", "")
	asks := page["asks"].([]any)
	if len(asks) != 1 || page["may_answer"] != false {
		t.Errorf("Sam's page: %v %v", asks, page["may_answer"])
	}
	id := asks[0].(map[string]any)["id"].(string)
	if _, got := kid.do("POST", "/api/household/answer", `{"id":"`+id+`","answer":"give","minutes":30}`); got["ok"] != false {
		t.Errorf("Sam gave himself: %v", got)
	}

	h := api.Handler()
	// The email's link only asks.
	u, _ := url.Parse(give.EmailURL)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", u.RequestURI(), nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `<form method="post">`) {
		t.Errorf("the email's link: %d %s", rec.Code, rec.Body.String())
	}
	_, page = mom.do("GET", "/api/household", "")
	if page["asks"].([]any)[0].(map[string]any)["state"] != "open" {
		t.Errorf("a link opened gave: %v", page["asks"])
	}
	// Forged: another answer under Mom's signature.
	_, sig, _ := strings.Cut(u.Query().Get("t"), ".")
	forged := base64.RawURLEncoding.EncodeToString([]byte(id+".kid.give60")) + "." + sig
	rec = httptest.NewRecorder()
	fr := httptest.NewRequest("POST", "/api/notify/answer", strings.NewReader(`{"t":"`+forged+`"}`))
	fr.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, fr)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("forged: %d", rec.Code)
	}
	// The phone's button, without a session.
	press := func() map[string]any {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/notify/answer", strings.NewReader(give.Body))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		var out map[string]any
		json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	if got := press(); got["ok"] != true || got["state"] != "given" {
		t.Fatalf("given: %v", got)
	}
	if got := press(); got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), "by mom") {
		t.Errorf("pressed twice: %v", got)
	}
	day := api.loadUsage(ctx, now())
	if day.Extra[scheduleKey(kidP.ID, "")] != 30 {
		t.Errorf("the time given: %+v", day)
	}
	if got := take(1); titles(got) != "kid/ntfy: mom gave you 30 min more." {
		t.Errorf("Sam told: %s", titles(got))
	}

	// Bedtime in ten minutes: once.
	sc := pausesched.Schedule{School: []pausesched.Window{{From: now().Add(8 * time.Minute).Format("15:04"), To: "23:59"}},
		Weekend: []pausesched.Window{{From: now().Add(8 * time.Minute).Format("15:04"), To: "23:59"}}}
	api.remindBedtimes(ctx, map[string]pausesched.Schedule{scheduleKey(kidP.ID, ""): sc}, now())
	api.remindBedtimes(ctx, map[string]pausesched.Schedule{scheduleKey(kidP.ID, ""): sc}, now().Add(time.Minute))
	if got := take(1); len(got) != 1 || !strings.HasPrefix(got[0].m.Title, "Bedtime at ") {
		t.Errorf("bedtime: %s", titles(got))
	}

	/* The panel app (1.214.0): Mom's phone gives its address; she is then
	 * sent to the app too, the asks with the four signed answers the app
	 * acts on, and -- having asked for them -- Sam's time running out,
	 * with what the app's More time and Later act on. A browser's session
	 * gives no address; a token that is not one is refused. */
	_, phTok := pairPhone(t, &panelClient{t: t, h: api.Handler()}, "mom", "household pass 1", "Mom's iPhone")
	momPhone, code, _ := fromToken(t, api, phTok)
	if code != 200 {
		t.Fatalf("Mom's phone's session: %d", code)
	}
	if _, got := mom.do("POST", "/api/phone/push", `{"token":"ExponentPushToken[abcdefghijklmnop]"}`); got["ok"] != false {
		t.Errorf("a browser gave an address: %v", got)
	}
	if _, got := momPhone.do("POST", "/api/phone/push", `{"token":"https://evil.example/"}`); got["ok"] != false {
		t.Errorf("not an address, taken: %v", got)
	}
	if _, got := momPhone.do("POST", "/api/phone/push", `{"token":"ExponentPushToken[abcdefghijklmnop]"}`); got["ok"] != true || got["app"] != true {
		t.Fatalf("the address: %v", got)
	}
	_, got = mom.do("GET", "/api/notify", "")
	if got["app"] != true || fmt.Sprint(got["app_phones"]) != "[Mom's iPhone]" {
		t.Errorf("Mom's settings: %v %v", got["app"], got["app_phones"])
	}
	mom.do("POST", "/api/notify", `{"events":["requests","kids"]}`)
	// Sam's day: used up, and he asks again.
	api.remindLeft(ctx, scheduleKey(kidP.ID, ""), 10)
	left := take(3)
	var momLeft *notify.Message
	for i, c := range left {
		if c.user == "mom" && c.channel == "app" {
			momLeft = &left[i].m
		}
	}
	if momLeft == nil || momLeft.Title != "Sam has 10 minutes of internet left today" || momLeft.Category != "left" ||
		momLeft.Data["person"] != kidP.ID || momLeft.Data["panel"] == nil {
		t.Errorf("Sam's time to Mom: %s %+v", titles(left), momLeft)
	}
	for _, c := range left {
		if c.user == "kid" && strings.HasPrefix(c.m.Title, "Sam has") {
			t.Errorf("Sam told of himself as a child: %s", titles(left))
		}
	}
	step(11 * time.Minute)
	if _, got := kid.do("POST", "/api/household/ask", `{}`); got["ok"] != true {
		t.Fatalf("asking again: %v", got)
	}
	var appAsk *notify.Message
	for _, c := range take(4) {
		if c.user == "mom" && c.channel == "app" {
			m := c.m
			appAsk = &m
		}
	}
	if appAsk == nil || appAsk.Category != "ask" {
		t.Fatalf("the ask in the app: %+v", appAsk)
	}
	ans, _ := appAsk.Data["answers"].(map[string]any)
	t30, _ := ans["give30"].(string)
	if len(ans) != 4 || t30 == "" || ans["refuse"] == nil {
		t.Fatalf("the answers: %v", appAsk.Data)
	}
	// The app's 30 min: the same signed answer as ntfy's.
	rec = httptest.NewRecorder()
	ar := httptest.NewRequest("POST", "/api/notify/answer", strings.NewReader(`{"t":"`+t30+`"}`))
	ar.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(rec, ar)
	if !strings.Contains(rec.Body.String(), `"state":"given"`) {
		t.Errorf("answered from the app: %s", rec.Body.String())
	}
	take(1)
	// Off from the phone: nothing more to it.
	if _, got := momPhone.do("POST", "/api/phone/push", `{"token":""}`); got["ok"] != true {
		t.Errorf("off: %v", got)
	}
	if _, got := mom.do("GET", "/api/notify", ""); len(got["app_phones"].([]any)) != 0 {
		t.Errorf("still listed: %v", got["app_phones"])
	}
}
