package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/cards"
	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/netprobe"
	"panel/internal/store"
	"panel/internal/sysinfo"
)

func f64(v float64) *float64 { return &v }

func line(gwLoss, oneLoss, nineLoss, ms float64) *netprobe.Report {
	t := func(addr, role string, loss float64) netprobe.Stats {
		lost := int(loss * 30 / 100)
		avg := ms
		if lost == 30 {
			avg = 0
		}
		if role == "gateway" {
			avg = 2
		}
		return netprobe.Stats{Addr: addr, Role: role, Sent: 30, Lost: lost, LossPct: float64(lost) * 100 / 30, AvgMs: avg}
	}
	return &netprobe.Report{Targets: []netprobe.Stats{t("192.168.1.1", "gateway", gwLoss), t("1.1.1.1", "internet", oneLoss), t("9.9.9.9", "internet", nineLoss)}}
}

func wellSys() *sysinfo.Report {
	return &sysinfo.Report{Host: sysinfo.Host{NCPU: 4}, Load: []float64{0.5, 0.4, 0.3},
		Memory:  &sysinfo.Memory{TotalBytes: 4 << 30, UsedPct: 40},
		Disks:   []sysinfo.Disk{{MountPoint: "/", UsedPct: 30}, {MountPoint: "/srv", UsedPct: 50}},
		Sensors: &sysinfo.Sensors{Celsius: f64(52), Throttled: &sysinfo.Throttled{Raw: "0x0"}}}
}

func problemsOf(checks []healthCheck) string {
	var p []string
	for _, c := range healthProblems(checks) {
		p = append(p, c.ID+" "+c.Level+": "+c.Title+" -- "+c.Sub)
	}
	return strings.Join(p, " | ")
}

/* The checks (1.144.0, decisions 211-215) against the thresholds: each
 * kind of trouble said in plain words, and nothing when all is well. */
func TestTheHealthChecks(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	base := func() healthIn {
		return healthIn{Now: now, Machine: "the router", Line: line(0, 0, 0, 23),
			Links:  []netprobe.Link{{Name: "eth0", Role: "wan", Up: true, SpeedMbps: 1000}, {Name: "eth1", Role: "lan", Up: true, SpeedMbps: 1000}},
			Speeds: map[string]speedSeen{"eth0": {1000, now.Unix()}}, LinkKnow: true,
			DNS: healthDNS{Known: true, Ms: 4, Server: "192.168.1.1"}, Sys: wellSys()}
	}
	checks := evaluateHealth(base())
	if p := problemsOf(checks); p != "" {
		t.Errorf("all well: %s", p)
	}
	ids := []string{}
	for _, c := range checks {
		ids = append(ids, c.ID+"="+c.Figure)
	}
	if got := strings.Join(ids, "; "); got != "loss=1.1.1.1 0%, 9.9.9.9 0%, gateway 0% lost, over 5 minutes; delay=23 ms (gateway 2 ms); "+
		"dns=deb.debian.org answered in 4 ms (192.168.1.1); link:eth0=connected at 1 Gb/s; link:eth1=connected at 1 Gb/s; "+
		"load=0.30 over 15 minutes, 4 cores; heat=52 °C; power=steady; memory=60% free; disk:/=30% full; disk:/srv=50% full" {
		t.Errorf("the figures: %s", got)
	}

	for _, c := range []struct {
		name string
		edit func(*healthIn)
		want string
	}{
		{"one public address down: not loss", func(in *healthIn) { in.Line = line(0, 100, 0, 23) }, ""},
		{"loss", func(in *healthIn) { in.Line = line(0, 10, 7, 23) },
			"loss warn: The internet is unstable -- Some of what is sent is lost (7%). Video calls and games may stutter."},
		{"loss already to the provider", func(in *healthIn) { in.Line = line(10, 10, 10, 23) },
			"loss warn: The internet is unstable -- Some of what is sent is lost (10%). Video calls and games may stutter. It is lost on the way to your provider already."},
		{"just under", func(in *healthIn) { in.Line = line(0, 4, 4, 149) }, ""},
		{"exactly 5% and 150 ms", func(in *healthIn) {
			in.Line = line(0, 0, 0, 150)
			for i := 1; i < 3; i++ {
				in.Line.Targets[i].Sent, in.Line.Targets[i].Lost, in.Line.Targets[i].LossPct = 20, 1, 5
			}
		}, "loss warn: The internet is unstable -- Some of what is sent is lost (5%). Video calls and games may stutter. | delay warn: The internet is slow to answer -- Answers take 150 ms; pages and calls may lag."},
		{"beyond the provider", func(in *healthIn) { in.Line = line(0, 100, 100, 0) },
			"loss bad: The internet isn't working -- Your provider's equipment answers, but nothing beyond it does."},
		{"nothing answers", func(in *healthIn) { in.Line = line(100, 100, 100, 0) },
			"loss bad: The internet isn't working -- Nothing outside answers."},
		{"slow", func(in *healthIn) { in.Line = line(0, 0, 0, 180) },
			"delay warn: The internet is slow to answer -- Answers take 180 ms; pages and calls may lag."},
		{"too few echoes yet", func(in *healthIn) {
			in.Line = line(0, 50, 50, 400)
			for i := range in.Line.Targets {
				in.Line.Targets[i].Sent = 5
			}
		}, ""},
		{"echoes unavailable", func(in *healthIn) { in.Line = &netprobe.Report{Unavailable: "echoes cannot be sent from here"} }, ""},
		{"DNS once", func(in *healthIn) { in.DNS.Fails = 1 }, ""},
		{"DNS twice", func(in *healthIn) { in.DNS.Fails = 2 }, "dns bad: Websites may not open -- The router cannot look names up right now."},
		{"the uplink's cable", func(in *healthIn) { in.Links[0].Up = false },
			"link:eth0 bad: The internet cable is out -- The cable between the router and the modem isn't connected."},
		{"the home's cable", func(in *healthIn) { in.Links[1].Up = false },
			"link:eth1 warn: A cable at the router is out -- The home network's cable (eth1) isn't connected."},
		{"slower than before", func(in *healthIn) { in.Links[0].SpeedMbps = 100 },
			"link:eth0 warn: A cable is running slowly -- The uplink connected at 100 Mb/s, slower than its 1 Gb/s before. Try another cable."},
		{"slower for a week", func(in *healthIn) {
			in.Links[0].SpeedMbps = 100
			in.Speeds["eth0"] = speedSeen{1000, now.Add(-8 * 24 * time.Hour).Unix()}
		}, ""},
		{"busy", func(in *healthIn) { in.Sys.Load = []float64{9, 6, 4.2} },
			"load warn: The router is very busy -- It has had more work than it can do for a while; things may be slow."},
		{"at the cores", func(in *healthIn) { in.Sys.Load = []float64{9, 6, 4} }, ""},
		{"hot", func(in *healthIn) { in.Sys.Sensors.Celsius = f64(80) },
			"heat warn: The router is running hot -- It is at 80 °C; give it some air."},
		{"throttled", func(in *healthIn) { in.Sys.Sensors.Throttled = &sysinfo.Throttled{Throttled: true, Raw: "0x4"} },
			"heat warn: The router is running hot -- Its firmware is slowing it down to keep it cool; give it some air."},
		{"under-voltage", func(in *healthIn) { in.Sys.Sensors.Throttled = &sysinfo.Throttled{UnderVoltage: true, Raw: "0x1"} },
			"power warn: The router's power supply is too weak -- It is getting too little power; use the supply made for it."},
		{"5% free is enough", func(in *healthIn) { in.Sys.Memory.UsedPct = 95 }, ""},
		{"memory", func(in *healthIn) { in.Sys.Memory.UsedPct = 96 },
			"memory warn: The router is almost out of memory -- Only 4% is free; things may stop working."},
		{"a disk", func(in *healthIn) { in.Sys.Disks[1].UsedPct = 90 },
			"disk:/srv warn: The router's storage is almost full -- /srv is 90% full."},
		{"the machine, not a router", func(in *healthIn) { in.Machine, in.Sys.Disks[0].UsedPct = "the machine", 95 },
			"disk:/ warn: The machine's storage is almost full -- / is 95% full."},
		// A failing disk (1.165.0, decision 279): read-only where the machine lives is bad; errors warn first.
		{"the system's disk read-only", func(in *healthIn) { in.Sys.Disks[0].ReadOnly, in.Sys.Disks[0].UsedPct = true, 95 },
			"disk:/ bad: The router's storage has gone read-only -- Nothing can be saved and no upgrade can be put in. This is usually a failing SD card or disk: restart the router, and if it happens again, replace the card and restore a backup."},
		{"the panel's own under /var, read-only", func(in *healthIn) {
			in.Sys.Disks = append(in.Sys.Disks, sysinfo.Disk{MountPoint: "/var", UsedPct: 10, ReadOnly: true})
		}, "disk:/var bad: The router's storage has gone read-only -- Nothing can be saved and no upgrade can be put in. This is usually a failing SD card or disk: restart the router, and if it happens again, replace the card and restore a backup."},
		{"another disk read-only", func(in *healthIn) { in.Sys.Disks[1].ReadOnly = true },
			"disk:/srv warn: /srv is read-only -- Nothing can be saved on it."},
		{"/va is not /var", func(in *healthIn) {
			in.Sys.Disks = append(in.Sys.Disks, sysinfo.Disk{MountPoint: "/va", UsedPct: 10, ReadOnly: true})
		}, "disk:/va warn: /va is read-only -- Nothing can be saved on it."},
		{"errors counted", func(in *healthIn) {
			in.Sys.Disks[0].Errors, in.Sys.Disks[0].LastError, in.Sys.Disks[0].UsedPct = 7, now.Add(-2*time.Hour-7*time.Minute-30*time.Second).Unix(), 95
		}, "disk:/ warn: The router's storage has had errors -- The file system on / has counted 7 errors, the last today at 09:52. A failing SD card or disk does this: take a backup, and replace it before it goes read-only."},
		{"one error, another day", func(in *healthIn) {
			in.Sys.Disks[1].Errors, in.Sys.Disks[1].LastError = 1, now.Add(-49*time.Hour).Unix()
		},
			"disk:/srv warn: The router's storage has had errors -- The file system on /srv has counted 1 error, the last on 5 Oct 2026. A failing SD card or disk does this: take a backup, and replace it before it goes read-only."},
		{"an error with no time", func(in *healthIn) { in.Sys.Disks[1].Errors = 2 },
			"disk:/srv warn: The router's storage has had errors -- The file system on /srv has counted 2 errors, the last at a time not recorded. A failing SD card or disk does this: take a backup, and replace it before it goes read-only."},
		{"the bad first", func(in *healthIn) { in.Sys.Disks[0].UsedPct, in.DNS.Fails = 95, 3 },
			"dns bad: Websites may not open -- The router cannot look names up right now. | disk:/ warn: The router's storage is almost full -- / is 95% full."},
	} {
		in := base()
		c.edit(&in)
		if got := problemsOf(evaluateHealth(in)); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}

	// A failing disk's figure, and what Activity says as it starts and ends.
	in := base()
	in.Sys.Disks[0].ReadOnly, in.Sys.Disks[0].Errors = true, 3
	in.Sys.Disks[1].Errors = 1
	in.Sys.Disks = append(in.Sys.Disks, sysinfo.Disk{MountPoint: "/mnt/old", UsedPct: 10, ReadOnly: true})
	var said []string
	for _, c := range evaluateHealth(in) {
		if strings.HasPrefix(c.ID, "disk:") {
			said = append(said, c.ID+"="+c.Figure+" / "+c.Start+" / "+c.End)
		}
	}
	if got := strings.Join(said, "; "); got != "disk:/=30% full, read-only, 3 errors / The router's storage went read-only (/) / / can be written to again; "+
		"disk:/mnt/old=10% full, read-only / /mnt/old went read-only / /mnt/old can be written to again; "+
		"disk:/srv=50% full, 1 error / Errors on /srv (1) / /srv has no errors now" {
		t.Errorf("a failing disk said: %s", got)
	}
}

// The household page's answer, with the closer look in it.
func TestTheHouseholdAnswerWithTheCloserLook(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	in := func(edit func(*healthIn)) []healthCheck {
		h := healthIn{Now: now, Machine: "the router", Line: line(0, 0, 0, 20), Links: []netprobe.Link{{Name: "eth0", Role: "wan", Up: true}},
			DNS: healthDNS{Known: true}, Sys: wellSys()}
		edit(&h)
		return evaluateHealth(h)
	}
	for _, c := range []struct {
		name string
		hh   hhIn
		want string
	}{
		{"well", hhIn{Now: now, InternetKnown: true, Reachable: true, Health: in(func(*healthIn) {})}, "well Everything at home is working"},
		{"the uplink's cable, not the provider", hhIn{Now: now, InternetKnown: true, Reachable: false,
			Health: in(func(h *healthIn) { h.Links[0].Up = false })}, "down The internet cable is out  | The cable between the router and the modem isn't connected."},
		{"beyond the provider", hhIn{Now: now, InternetKnown: true, Reachable: true, Health: in(func(h *healthIn) { h.Line = line(0, 100, 100, 0) })},
			"down The internet isn't working connection | Your provider's equipment answers, but nothing beyond it does."},
		{"and after a restart of the connection", hhIn{Now: now, InternetKnown: true, Reachable: true, ConnAt: now.Add(-time.Minute),
			Health: in(func(h *healthIn) { h.DNS.Fails = 2 })},
			"retry Websites may not open router | The router cannot look names up right now. Restarting the connection didn't help."},
		{"a warning, and more", hhIn{Now: now, InternetKnown: true, Reachable: true, Offline: []string{"media"},
			Health: in(func(h *healthIn) { h.Line, h.Sys.Disks[0].UsedPct, h.Sys.Memory.UsedPct = line(0, 10, 10, 20), 99, 99 })},
			"warn The internet is unstable  | Some of what is sent is lost (10%). Video calls and games may stutter. 2 more things need a look."},
		{"one more", hhIn{Now: now, InternetKnown: true, Reachable: true,
			Health: in(func(h *healthIn) { h.Sys.Disks[0].UsedPct, h.Sys.Memory.UsedPct = 99, 99 })},
			"warn The router is almost out of memory  | Only 1% is free; things may stop working. One more thing needs a look."},
		{"the provider still first", hhIn{Now: now, InternetKnown: true, Reachable: false, Health: in(func(h *healthIn) { h.Sys.Disks[0].UsedPct = 99 })},
			"down The internet isn't working connection | Everything at home is fine, but your provider isn't answering."},
	} {
		st := householdStatus(c.hh)
		got := st.State + " " + st.Title + " " + st.Offer + " | " + st.Sub
		if c.want == "well Everything at home is working" {
			got = st.State + " " + st.Title
		}
		if got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

// Activity: a start said once, an end after two fine looks, a flicker not ended; a cable left to the net module.
func TestHealthMoments(t *testing.T) {
	bad := healthCheck{ID: "loss", OK: false, Level: "warn", Start: "The internet is losing packets (7%)", End: "The internet is steady again"}
	fine := healthCheck{ID: "loss", OK: true}
	cable := healthCheck{ID: "link:eth1", OK: false, Level: "warn", Title: "A cable at the router is out"}
	var tr healthTrack
	words := func(ms []store.Moment) string {
		var p []string
		for _, m := range ms {
			p = append(p, m.Level+" "+m.Text)
		}
		return strings.Join(p, "; ")
	}
	steps := []struct {
		checks []healthCheck
		want   string
	}{
		{[]healthCheck{fine}, ""},
		{[]healthCheck{bad, cable}, "warn The internet is losing packets (7%)"},
		{[]healthCheck{bad, cable}, ""},
		{[]healthCheck{fine}, ""},
		{[]healthCheck{bad}, ""}, // a flicker: not ended, not started again
		{[]healthCheck{fine}, ""},
		{[]healthCheck{fine}, "good The internet is steady again"},
		{[]healthCheck{fine}, ""},
	}
	for i, s := range steps {
		said, next := healthMoments(tr, s.checks)
		if got := words(said); got != s.want {
			t.Errorf("look %d: %q, not %q", i, got, s.want)
		}
		tr = next
	}
}

// fakeModule answers paths with bodies that can change.
type fakeModule struct {
	mu     sync.Mutex
	bodies map[string]string
}

func (f *fakeModule) set(path string, v any) {
	b, _ := json.Marshal(v)
	f.mu.Lock()
	f.bodies[path] = string(b)
	f.mu.Unlock()
}

func (f *fakeModule) serve(t *testing.T, sock string) {
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		body, ok := f.bodies[r.URL.Path]
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, body)
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
}

/* The look as it runs: the net and sys modules asked, DNS asked, the
 * household page's answer and the administrator's checks, Home's card,
 * Activity's starts and ends, a port's best speed kept, and nothing said
 * again after the panel restarts. */
func TestTheHealthTick(t *testing.T) {
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	root := t.TempDir()
	mods := map[string]*fakeModule{"net": {bodies: map[string]string{}}, "sys": {bodies: map[string]string{}}}
	for id, f := range mods {
		sock := filepath.Join(root, id+".sock")
		manifest, _ := os.ReadFile("../../etc/module-" + id + ".json")
		os.MkdirAll(filepath.Join(root, id), 0o755)
		os.WriteFile(filepath.Join(root, id, "module.json"), []byte(strings.Replace(string(manifest), "/run/panel/mod/"+id+".sock", sock, 1)), 0o644)
		f.serve(t, sock)
	}
	// Router: a group, no daemon of its own (what it needs left out); switched on below.
	os.MkdirAll(filepath.Join(root, "router"), 0o755)
	os.WriteFile(filepath.Join(root, "router", "module.json"), []byte(`{"id":"router","name":"Router","api_version":1,"group":true,"default_off":true}`), 0o644)
	reg := modreg.New(hub, log.New(io.Discard, "", 0))
	if probs := reg.Load(root); len(probs) > 0 {
		t.Fatal(probs)
	}
	reg.Recheck()
	st, _ := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	st.CreateUser(ctx, "admin1", "", "admin pass 1", []string{"admin"})
	st.CreateUser(ctx, "mom", "Mom", "household pass 1", []string{"household"})
	clock := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	var dnsMu sync.Mutex
	dnsDown := false
	asked := ""
	cfg := Config{Store: st, Hub: hub, Modules: reg, Logger: log.New(io.Discard, "", 0), CookieName: "s",
		Now: func() time.Time { return clock },
		LookUp: func(ctx context.Context, server, name string) error {
			dnsMu.Lock()
			defer dnsMu.Unlock()
			asked = server + " " + name
			if dnsDown {
				return errors.New("i/o timeout")
			}
			return nil
		}}
	api := New(cfg)
	links := []netprobe.Link{{Name: "eth0", Role: "wan", Up: true, SpeedMbps: 1000}}
	setLine := func(l *netprobe.Report) {
		mods["net"].set("/line", map[string]any{"line": l, "links": links})
	}
	mods["net"].set("/reachability", map[string]any{"reachable": true})
	setLine(line(0, 0, 0, 20))
	mods["sys"].set("/overview", wellSys())
	look := func() { clock = clock.Add(30 * time.Second); api.healthTick(ctx) }

	// Before the first look, Status is told there are none yet -- an empty list, not nothing.
	early := &panelClient{t: t, h: api.Handler()}
	early.signIn("admin1", "admin pass 1")
	if code, got := early.do("GET", "/api/checks", ""); code != 200 || got["checks"] == nil || len(got["checks"].([]any)) != 0 {
		t.Errorf("the checks before a look: %d %v", code, got)
	}

	look()
	if p := problemsOf(api.healthNow()); p != "" || len(api.healthNow()) < 8 {
		t.Fatalf("all well: %q %d", p, len(api.healthNow()))
	}
	// Home's card, compact (1.145.2): the figures from the looks themselves.
	if f := strings.Join(healthCard(api.healthNow()).List.Figures, " · "); f != "0% lost · 20 ms · 52 °C" {
		t.Errorf("the card's figures: %q", f)
	}
	if asked != "this machine's resolver deb.debian.org" {
		t.Errorf("DNS asked of %q (no Router: this machine's resolver)", asked)
	}
	admin := &panelClient{t: t, h: api.Handler()}
	admin.signIn("admin1", "admin pass 1")
	mom := &panelClient{t: t, h: api.Handler()}
	mom.signIn("mom", "household pass 1")
	_, page := admin.do("GET", "/api/household", "")
	if checks, _ := page["checks"].([]any); len(checks) < 8 || page["status"].(map[string]any)["state"] != "well" {
		t.Errorf("the administrator's page: %v %v", page["status"], page["checks"])
	}
	// The figures too, since the household may read the machine (1.171.0, decision 304).
	_, page = mom.do("GET", "/api/household", "")
	if checks, _ := page["checks"].([]any); len(checks) < 8 {
		t.Errorf("the household's page lacks the figures: %v", page["checks"])
	}
	// The Status page's own (1.165.0): every check, for who may read the machine; not for the household.
	if code, got := admin.do("GET", "/api/checks", ""); code != 200 || len(got["checks"].([]any)) != len(api.healthNow()) || len(api.healthNow()) < 8 {
		t.Errorf("the checks for Status: %d %v", code, got)
	}
	// The Status page is hers to look at since 1.171.0 (decision 304).
	if code, _ := mom.do("GET", "/api/checks", ""); code != 200 {
		t.Errorf("no checks for the household: %d", code)
	}

	// Loss: said on the page at once, on Activity once.
	setLine(line(0, 10, 10, 20))
	look()
	look()
	_, page = mom.do("GET", "/api/household", "")
	if s := page["status"].(map[string]any); s["state"] != "warn" || s["title"] != "The internet is unstable" {
		t.Errorf("loss on the household page: %v", s)
	}
	card := healthCard(api.healthNow())
	if card.Level != cards.LevelWarn || card.Msg != "The internet is unstable" || card.List.Rows[0].Name != "Packet loss" || card.Note != "1 problem" {
		t.Errorf("Home's card: %+v %+v", card, card.List.Rows[0])
	}
	moments := func(text string) int {
		ms, _ := st.ListMoments(ctx, 100)
		n := 0
		for _, m := range ms {
			if m.Text == text {
				n++
			}
		}
		return n
	}
	if moments("The internet is losing packets (10%)") != 1 {
		t.Errorf("the start said %d times", moments("The internet is losing packets (10%)"))
	}
	// Over: said after two fine looks.
	setLine(line(0, 0, 0, 20))
	look()
	if moments("The internet is steady again") != 0 {
		t.Error("ended after one fine look")
	}
	look()
	if moments("The internet is steady again") != 1 {
		t.Error("the end not said")
	}

	// DNS, twice in a row; with Router on, asked where the home's devices ask.
	reg.SetStates([]modreg.State{{ID: "router", Enabled: true}})
	dnsDown = true
	look()
	if asked != "127.0.0.1 deb.debian.org" { // not its LAN address, which its firewall drops (1.144.1)
		t.Errorf("with Router on, DNS asked of %q", asked)
	}
	if p := problemsOf(api.healthNow()); p != "" {
		t.Errorf("DNS once: %s", p)
	}
	look()
	if p := problemsOf(api.healthNow()); !strings.HasPrefix(p, "dns bad: Websites may not open -- The router cannot look names up") {
		t.Errorf("DNS twice: %s", p)
	}
	_, page = mom.do("GET", "/api/household", "")
	if s := page["status"].(map[string]any); s["state"] != "down" || s["offer"] != "connection" {
		t.Errorf("DNS on the household page: %v", s)
	}
	dnsDown = false
	look()
	// Answered since: one failure is one again.
	dnsDown = true
	look()
	if p := problemsOf(api.healthNow()); p != "" {
		t.Errorf("one failure after answering: %s", p)
	}
	dnsDown = false
	look()

	// Looked at on its own, every HealthEvery: DNS asked again and again.
	asks := 0
	cfgCount := cfg
	cfgCount.HealthEvery = 20 * time.Millisecond
	cfgCount.ScheduleEvery, cfgCount.UsageEvery = time.Hour, time.Hour
	cfgCount.LookUp = func(ctx context.Context, server, name string) error {
		dnsMu.Lock()
		asks++
		dnsMu.Unlock()
		return nil
	}
	ticking := New(cfgCount)
	hk, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { ticking.Housekeeping(hk); close(done) }()
	for i := 0; i < 200; i++ {
		dnsMu.Lock()
		n := asks
		dnsMu.Unlock()
		if n >= 4 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	stop()
	<-done
	if asks < 4 {
		t.Errorf("looked at %d times on its own", asks)
	}

	// A port's best speed kept; slower after, said; the panel restarted, not said again.
	links[0].SpeedMbps = 100
	setLine(line(0, 0, 0, 20))
	look()
	const slow = "eth0 connected at 100 Mb/s, slower than its 1 Gb/s before"
	if moments(slow) != 1 || !strings.Contains(problemsOf(api.healthNow()), "A cable is running slowly") {
		t.Errorf("slower: %d %s", moments(slow), problemsOf(api.healthNow()))
	}
	again := New(cfg)
	clock = clock.Add(30 * time.Second)
	again.healthTick(ctx)
	if moments(slow) != 1 || !strings.Contains(problemsOf(again.healthNow()), "A cable is running slowly") {
		t.Errorf("after a restart: said %d times, %s", moments(slow), problemsOf(again.healthNow()))
	}
	// A week on at the slower speed, it is the port's speed.
	clock = clock.Add(8 * 24 * time.Hour)
	again.healthTick(ctx)
	again.healthTick(ctx)
	if p := problemsOf(again.healthNow()); p != "" {
		t.Errorf("a week at the slower speed: %s", p)
	}
	if moments("eth0 is back at 1 Gb/s") != 1 {
		t.Error("the slowness's end not said")
	}
	// Slower again: against the speed it has had this week.
	links[0].SpeedMbps = 10
	setLine(line(0, 0, 0, 20))
	again.healthTick(ctx)
	if p := problemsOf(again.healthNow()); !strings.Contains(p, "connected at 10 Mb/s, slower than its 100 Mb/s before") {
		t.Errorf("slower than this week's: %s", p)
	}
}

/* fakeDNS answers on 127.0.0.1: an A record, "no such name", or -- drop
 * -- nothing, as a firewall that drops the question does. */
func fakeDNS(t *testing.T, mode string) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 512)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if mode == "drop" || n < 12 {
				continue
			}
			q := buf[:n]
			// The question's end: the name, then type and class.
			i := 12
			for i < n && q[i] != 0 {
				i += int(q[i]) + 1
			}
			i += 5
			if i > n {
				continue
			}
			qtype := uint16(q[i-4])<<8 | uint16(q[i-3])
			resp := append([]byte{}, q[:i]...)
			resp[2], resp[3] = 0x81, 0x80 // a response, recursion available
			resp[6], resp[7] = 0, 0       // no answers yet
			switch {
			case mode == "nx":
				resp[3] = 0x83
			case qtype == 1:
				resp[7] = 1
				resp = append(resp, 0xc0, 0x0c, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, 151, 101, 2, 132)
			}
			pc.WriteTo(resp, from)
		}
	}()
	return pc.LocalAddr().String()
}

// The DNS check's question, for real: answered, not known, and dropped -- said in a few words.
func TestTheDNSQuestion(t *testing.T) {
	ctx := context.Background()
	if err := lookUpWith(ctx, fakeDNS(t, "answer"), healthDNSName); err != nil {
		t.Errorf("answered: %v", err)
	}
	if err := lookUpWith(ctx, fakeDNS(t, "nx"), healthDNSName); err == nil || err.Error() != "deb.debian.org is not known" {
		t.Errorf("not known: %v", err)
	}
	short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if err := lookUpWith(short, fakeDNS(t, "drop"), healthDNSName); err == nil || err.Error() != "no answer" {
		t.Errorf("dropped: %v", err)
	}
	in := healthIn{Now: time.Now(), Machine: "the router", DNS: healthDNS{Known: true, Fails: 3, Err: "no answer", Server: "127.0.0.1"}}
	for _, c := range evaluateHealth(in) {
		if c.ID == "dns" && c.Figure != "no answer, 3 times in a row, asking 127.0.0.1" {
			t.Errorf("the figure: %q", c.Figure)
		}
	}
}

/* Home's Health card, compact when all is well (1.145.2, decision 221):
 * no rows then, the line's loss and delay and the temperature as one line
 * of figures, every check behind Show all; a problem is a row, and its
 * figure leaves the line. */
func TestTheHealthCardIsCompact(t *testing.T) {
	checks := []healthCheck{
		{ID: "loss", Name: "Packet loss", OK: true, Known: true, Figure: "1.1.1.1 0%, 9.9.9.9 0%, gateway 0% lost, over 5 minutes", Short: "0% lost"},
		{ID: "delay", Name: "Delay", OK: true, Known: true, Figure: "2 ms (gateway 1 ms)", Short: "2 ms"},
		{ID: "dns", Name: "DNS", OK: true, Known: true, Figure: "deb.debian.org answered in 4 ms"},
		{ID: "heat", Name: "Temperature", OK: true, Known: true, Figure: "41 °C", Short: "41 °C"},
		{ID: "memory", Name: "Memory", OK: true, Known: true, Figure: "95% free"},
	}
	c := healthCard(checks)
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if c.Level != cards.LevelGood || c.Note != "all 5 fine" || len(c.List.Rows) != 0 || strings.Join(c.List.Figures, " · ") != "0% lost · 2 ms · 41 °C" {
		t.Errorf("all well: %q %q rows %d figures %q", c.Level, c.Note, len(c.List.Rows), c.List.Figures)
	}
	if len(c.List.More) != 5 || c.List.More[2].Name != "DNS" || c.List.More[2].Detail != "deb.debian.org answered in 4 ms" || c.List.More[0].Link != "household" {
		t.Errorf("Show all: %+v", c.List.More)
	}
	if c.List.Empty != "" {
		t.Errorf("an empty list's words beside the figures: %q", c.List.Empty)
	}

	checks[0].OK, checks[0].Level, checks[0].Title = false, cards.LevelWarn, "The internet is unstable"
	checks[0].Figure, checks[0].Short = "1.1.1.1 7%, 9.9.9.9 10%, gateway 0% lost, over 5 minutes", "7% lost"
	c = healthCard(checks)
	if c.Level != cards.LevelWarn || c.Note != "1 problem" || len(c.List.Rows) != 1 || c.List.Rows[0].Name != "Packet loss" ||
		c.List.Rows[0].Level != cards.LevelWarn || strings.Join(c.List.Figures, " · ") != "2 ms · 41 °C" {
		t.Errorf("a problem: %q %q %+v %q", c.Level, c.Note, c.List.Rows, c.List.Figures)
	}
	if len(c.List.More) != 5 || c.List.More[0].Name != "Packet loss" || c.List.More[0].Level != cards.LevelWarn {
		t.Errorf("Show all, the problem first: %+v", c.List.More)
	}

	// Not measured: no figure for it; nothing at all measured, said in words.
	c = healthCard([]healthCheck{{ID: "loss", Name: "Packet loss", OK: true, Figure: "cannot be measured here"}, {ID: "dns", Name: "DNS", OK: true, Known: true}})
	if len(c.List.Figures) != 0 || c.List.Empty != "All 2 checks are fine." {
		t.Errorf("nothing to put on the line: %q %q", c.List.Figures, c.List.Empty)
	}
}

/* The panel's own services (1.207.0): running is well; restarted three
 * times or more in ten minutes, or failed, is a problem with its last
 * words; and the restarts are counted over the window, a unit started
 * anew counted from its own count. */
func TestAServiceThatKeepsFailingIsAProblem(t *testing.T) {
	in := healthIn{Now: time.Now(), Machine: "the router", Services: []serviceIn{
		{Unit: "dnsmasq.service", Words: "The home network's addresses (DHCP)", Active: "active", Sub: "running"},
		{Unit: "panel-networks-dns.service", Words: "The Isolated and Guest networks' addresses (DHCP)", Active: "activating", Sub: "auto-restart",
			Recent: 200, Last: "FAILED to start up"},
		{Unit: "unbound.service", Words: "DNS (Unbound)", Active: "failed", Sub: "failed"},
	}}
	by := map[string]healthCheck{}
	for _, c := range evaluateHealth(in) {
		by[c.ID] = c
	}
	if c := by["service:dnsmasq.service"]; !c.OK {
		t.Errorf("running: %+v", c)
	}
	c := by["service:panel-networks-dns.service"]
	if c.OK || c.Title != "The Isolated and Guest networks' addresses (DHCP) keeps failing" || !strings.Contains(c.Sub, "200 times") ||
		!strings.Contains(c.Sub, "FAILED to start up") || c.Start == "" {
		t.Errorf("looping: %+v", c)
	}
	if c := by["service:unbound.service"]; c.OK || c.Title != "DNS (Unbound) has stopped" {
		t.Errorf("failed: %+v", c)
	}
}

/* The devices' way out (1.208.0): NAT out of the uplink is well; none,
 * while sharing, is "Your devices can't reach the internet" -- which the
 * router's own pings never saw. */
func TestNoNATIsAProblem(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		nat  *bool
		ok   bool
		want string
	}{{&yes, true, ""}, {&no, false, "Your devices can't reach the internet"}, {nil, true, ""}} {
		in := healthIn{Now: time.Now(), Machine: "the router", Sharing: &sharingIn{Uplink: "wan0", NAT: c.nat}}
		var got healthCheck
		for _, h := range evaluateHealth(in) {
			if h.ID == "sharing" {
				got = h
			}
		}
		if got.OK != c.ok || got.Title != c.want || (!c.ok && !strings.Contains(got.Sub, "no NAT out of wan0")) {
			t.Errorf("nat %v: %+v", c.nat, got)
		}
	}
}
