package api

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/broker"
	bserver "panel/internal/broker/server"
	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* A device's internet paused (1.133.0, decisions 178-181; 1.135.0,
 * decisions 183-185): an administrator any device from the Network page's
 * endpoint; anybody on the household page any device or any person, and
 * only who paused -- or an administrator -- lifts it. A person's pause
 * follows the devices given to them, and goes with the person. Each in
 * the audit trail and on Activity. */
func TestPausingADevicesInternet(t *testing.T) {
	routes := true
	reg := bserver.NewRegistry()
	pauses := bserver.NewPauses(bserver.PausesConfig{Path: filepath.Join(t.TempDir(), "paused.json"),
		Available: func() bool { return routes }, Logger: log.New(io.Discard, "", 0)})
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
	const phone, tv, laptop, tablet = "aa:bb:cc:00:00:01", "aa:bb:cc:00:00:02", "aa:bb:cc:00:00:03", "aa:bb:cc:00:00:04"
	st.SetDeviceOwner(ctx, phone, kidP.ID)
	st.SetDeviceOwner(ctx, laptop, momP.ID)
	st.RecordDevicesSeen(ctx, []string{phone, tv, laptop, tablet}, nil, nil,
		map[string]string{phone: "sams-iphone", tv: "tv", laptop: "laptop", tablet: "tablet"})
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	api := New(Config{Store: st, Hub: hub, Modules: modreg.New(hub, log.New(io.Discard, "", 0)), Broker: client,
		UpgradeDir: t.TempDir(), BlocklistDir: t.TempDir(), Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	mom := &panelClient{t: t, h: api.Handler()}
	mom.signIn("mom", "household pass 1")
	kid := &panelClient{t: t, h: api.Handler()}
	kid.signIn("kid", "household pass 2")
	admin := &panelClient{t: t, h: api.Handler()}
	admin.signIn("admin1", "admin pass 1")
	byMAC := func() map[string]bserver.Pause {
		out := map[string]bserver.Pause{}
		for _, p := range pauses.List() {
			out[p.MAC] = p
		}
		return out
	}
	refused := func(c *panelClient, body, want string) {
		t.Helper()
		if _, got := c.do("POST", "/api/household/pause", body); got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), want) {
			t.Errorf("%s: want refused with %q, got %v", body, want, got)
		}
	}
	done := func(c *panelClient, body string) {
		t.Helper()
		if _, got := c.do("POST", "/api/household/pause", body); got["ok"] != true {
			t.Errorf("%s: %v", body, got)
		}
	}
	kidID := fmt.Sprint(kidP.ID)

	// The Network page's endpoint is an administrator's.
	if code, _ := mom.do("GET", "/api/device-pause", ""); code != 403 {
		t.Errorf("a household member reads every pause: %d", code)
	}
	if code, _ := mom.do("POST", "/api/device-pause", `{"mac":"`+tv+`"}`); code != 403 {
		t.Errorf("a household member pauses through the Network page's endpoint: %d", code)
	}
	until := time.Now().Add(30 * time.Minute).UTC().Format(time.RFC3339)
	if _, got := admin.do("POST", "/api/device-pause", `{"mac":"`+strings.ToUpper(tv)+`","until":"`+until+`"}`); got["ok"] != true {
		t.Fatalf("an administrator pauses the TV: %v", got)
	}
	if _, got := admin.do("GET", "/api/device-pause", ""); got["available"] != true || len(got["paused"].([]any)) != 1 {
		t.Errorf("paused: %v", got)
	}

	// The household page: every person with their devices, and the house's.
	_, page := mom.do("GET", "/api/household", "")
	p, _ := page["pause"].(map[string]any)
	people, _ := p["people"].([]any)
	house, _ := p["house"].([]any)
	if p["available"] != true || len(people) != 2 || len(house) != 2 {
		t.Fatalf("her page's pause: %v", page["pause"])
	}
	sam := people[1].(map[string]any)
	if sam["name"] != "Sam" || sam["paused"] != nil || len(sam["devices"].([]any)) != 1 ||
		sam["devices"].([]any)[0].(map[string]any)["label"] != "sams-iphone" || people[0].(map[string]any)["you"] != true {
		t.Errorf("people: %v", people)
	}
	if tvp := house[1].(map[string]any); tvp["mac"] != tv || tvp["paused"].(map[string]any)["by"] != "Robin" ||
		tvp["paused"].(map[string]any)["may_resume"] != false {
		t.Errorf("the TV, paused by the administrator: %v", house)
	}

	// Any device -- but a pause is who made it's, or an administrator's.
	refused(mom, `{"mac":"`+tv+`","resume":true}`, "Robin paused it")
	done(mom, `{"mac":"`+phone+`"}`)
	refused(kid, `{"mac":"`+phone+`","resume":true}`, "Mom paused it")
	refused(kid, `{"mac":"`+phone+`","until":"`+until+`"}`, "Mom paused it")
	_, page = kid.do("GET", "/api/household", "")
	if d := page["pause"].(map[string]any)["people"].([]any)[1].(map[string]any)["devices"].([]any)[0].(map[string]any)["paused"].(map[string]any); d["by"] != "Mom" || d["until"] != nil || d["may_resume"] != false {
		t.Errorf("the phone on Sam's page: %v", d)
	}
	done(mom, `{"mac":"`+phone+`","resume":true}`)
	if _, ok := byMAC()[phone]; ok {
		t.Errorf("the phone still paused: %v", pauses.List())
	}
	refused(mom, `{"mac":"`+phone+`","person":`+kidID+`}`, "which device, or which person")

	// A person: all their devices, under them.
	done(mom, `{"person":`+kidID+`,"until":"`+until+`"}`)
	if e := byMAC()[phone]; e.Person != kidP.ID || e.Until == nil {
		t.Errorf("Sam's phone with Sam: %+v", e)
	}
	refused(kid, `{"person":`+kidID+`,"resume":true}`, "Mom paused Sam")
	refused(kid, `{"mac":"`+phone+`","resume":true}`, "with its person")
	_, page = kid.do("GET", "/api/household", "")
	samP := page["pause"].(map[string]any)["people"].([]any)[1].(map[string]any)
	if pp, _ := samP["paused"].(map[string]any); pp == nil || pp["by"] != "Mom" || pp["until"] == nil || pp["may_resume"] != false ||
		samP["devices"].([]any)[0].(map[string]any)["with_person"] != true {
		t.Errorf("Sam paused, on his page: %v", samP)
	}
	// A device given to him while it lasts is paused too; one taken away is not.
	if _, got := admin.do("POST", "/api/device-owner", `{"mac":"`+tablet+`","person_id":`+kidID+`}`); got["ok"] != true {
		t.Fatalf("given the tablet: %v", got)
	}
	if e := byMAC()[tablet]; e.Person != kidP.ID || e.Until == nil || !e.Until.Equal(*byMAC()[phone].Until) {
		t.Errorf("the tablet given to Sam: %+v", e)
	}
	if _, got := admin.do("POST", "/api/device-owner", `{"mac":"`+phone+`","person_id":0}`); got["ok"] != true {
		t.Fatalf("phone to the house: %v", got)
	}
	if _, ok := byMAC()[phone]; ok {
		t.Errorf("the phone, the house's now, still paused with Sam")
	}
	st.SetDeviceOwner(ctx, phone, kidP.ID)
	done(mom, `{"person":`+kidID+`,"resume":true}`)
	if len(byMAC()) != 1 {
		t.Errorf("Sam resumed, yet: %v", pauses.List())
	}
	if v, _ := st.HouseholdGet(ctx, "pause.person."+kidID); v != "" {
		t.Errorf("Sam's pause kept: %q", v)
	}
	// An administrator may lift what another paused.
	done(mom, `{"person":`+kidID+`}`)
	done(admin, `{"person":`+kidID+`,"resume":true}`)
	if len(byMAC()) != 1 {
		t.Errorf("the administrator resumed Sam, yet: %v", pauses.List())
	}
	// A device somebody else paused by itself stays theirs when its person is paused.
	admin.do("POST", "/api/device-pause", `{"mac":"`+phone+`"}`)
	done(mom, `{"person":`+kidID+`}`)
	if e := byMAC()[phone]; e.By != "admin1" || e.Person != 0 || byMAC()[tablet].Person != kidP.ID {
		t.Errorf("the administrator's pause of the phone taken over: %+v", byMAC())
	}
	done(admin, `{"person":`+kidID+`,"resume":true}`)
	admin.do("POST", "/api/device-pause", `{"mac":"`+phone+`","resume":true}`)
	if len(byMAC()) != 1 {
		t.Errorf("all resumed, yet: %v", pauses.List())
	}
	// A person removed takes their pause along.
	done(mom, `{"person":`+kidID+`}`)
	if _, got := admin.do("POST", "/api/people/"+kidID, `{"action":"remove"}`); got["ok"] != true {
		t.Fatalf("removed: %v", got)
	}
	if len(byMAC()) != 1 {
		t.Errorf("Sam removed, his devices still paused: %v", pauses.List())
	}

	// Written down, and said.
	for action, actors := range map[string][]string{"core.device.pause": {"admin1", "admin1"}, "core.household.pause": {"mom", "mom", "mom", "mom", "mom"},
		"core.household.resume": {"admin1", "admin1", "mom", "mom"}, "core.device.resume": {"admin1"}} {
		es, _ := st.ListAudit(ctx, store.AuditQuery{Action: action, Limit: 50})
		var got []string
		for _, e := range es {
			if e.Result != store.ResultOK {
				continue
			}
			got = append(got, e.Actor)
		}
		if fmt.Sprint(got) != fmt.Sprint(actors) {
			t.Errorf("%s: %v", action, got)
		}
	}
	ms, _ := st.ListMoments(ctx, 50)
	want := map[string]bool{"The internet paused for tv for 30 minutes": false, "The internet paused for Sam's sams-iphone until resumed": false,
		"The internet back on for Sam's sams-iphone": false, "The internet paused for Sam for 30 minutes": false, "The internet back on for Sam": false}
	for _, m := range ms {
		if _, ok := want[m.Text]; ok {
			want[m.Text] = true
		}
	}
	for text, seen := range want {
		if !seen {
			t.Errorf("not on Activity: %q", text)
		}
	}

	// A machine that routes nobody: nothing to offer.
	routes = false
	_, page = mom.do("GET", "/api/household", "")
	if p := page["pause"].(map[string]any); p["available"] != false || p["people"] != nil {
		t.Errorf("a machine that routes nothing offers a pause: %v", p)
	}
	gran, _ := st.AddPerson(ctx, "Gran", "teal", "")
	refused(mom, `{"person":`+fmt.Sprint(gran.ID)+`}`, "only a router") // no devices: refused all the same
	routes = true

	// A person's pause that has ended is over: shown so, and not given on.
	st.HouseholdSet(ctx, "pause.person."+fmt.Sprint(gran.ID), fmt.Sprintf(`{"until":%d,"by":"mom","at":1}`, time.Now().Add(-time.Minute).Unix()))
	_, page = mom.do("GET", "/api/household", "")
	for _, x := range page["pause"].(map[string]any)["people"].([]any) {
		if x.(map[string]any)["name"] == "Gran" && x.(map[string]any)["paused"] != nil {
			t.Errorf("Gran's ended pause shown: %v", x)
		}
	}
	admin.do("POST", "/api/device-owner", `{"mac":"`+laptop+`","person_id":`+fmt.Sprint(gran.ID)+`}`)
	if _, ok := byMAC()[laptop]; ok {
		t.Errorf("a device given to Gran paused by her ended pause")
	}

	/* Everyone (1.161.0, decision 271): one pause, every device; said on
	 * the page, not listed as a device of the house; lifted by who made
	 * it, or an administrator; on the trail and Activity. */
	inAnHour := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	done(mom, `{"everyone":true,"until":"`+inAnHour+`"}`)
	if e, ok := byMAC()["everyone"]; !ok || e.By != "mom" || e.Until == nil {
		t.Fatalf("everyone: %+v", pauses.List())
	}
	_, page = kid.do("GET", "/api/household", "")
	pe := page["pause"].(map[string]any)
	if ev, _ := pe["everyone"].(map[string]any); ev == nil || ev["by"] != "Mom" || ev["may_resume"] != false || ev["until"] == nil {
		t.Errorf("everyone on Sam's page: %v", pe["everyone"])
	}
	for _, d := range pe["house"].([]any) {
		if d.(map[string]any)["mac"] == "everyone" {
			t.Errorf("everyone listed as a device of the house: %v", pe["house"])
		}
	}
	refused(kid, `{"everyone":true,"resume":true}`, "Mom paused everyone")
	refused(mom, `{"everyone":true,"mac":"`+tv+`"}`, "or everyone")
	refused(mom, `{"everyone":true,"person":`+kidID+`}`, "or everyone")
	done(admin, `{"everyone":true,"resume":true}`)
	if _, ok := byMAC()["everyone"]; ok {
		t.Errorf("everyone still paused")
	}
	_, page = mom.do("GET", "/api/household", "")
	if page["pause"].(map[string]any)["everyone"] != nil {
		t.Errorf("everyone said paused after: %v", page["pause"])
	}
	routes = false
	refused(mom, `{"everyone":true}`, "only a router")
	routes = true
	es, _ := st.ListAudit(ctx, store.AuditQuery{Limit: 100})
	var trail []string
	for _, e := range es {
		if e.Target == "everyone" {
			trail = append(trail, e.Action+" "+e.Actor+" "+string(e.Result))
		}
	}
	if strings.Join(trail, ",") != "core.household.pause mom error,core.household.resume admin1 ok,core.household.pause mom ok" {
		t.Errorf("the trail: %v", trail)
	}
	ms, _ = st.ListMoments(ctx, 20)
	said := false
	for _, m := range ms {
		said = said || strings.HasPrefix(m.Text, "The internet paused for everyone for an hour")
	}
	if !said {
		t.Errorf("not on Activity")
	}
}
