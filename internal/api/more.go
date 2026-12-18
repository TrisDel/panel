package api

import (
	"context"
	"html/template"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

/* /more: asking for more time without signing in (1.229.0).
 *
 * The operator: "When time limit hits can we not redirect webpage to the
 * request more time in panel? We know time limit is on and the device its
 * coming from. They wouldn't need to login for requesting more time."
 *
 * The device is known by the address the request comes from, its owner
 * by the device, and why it is paused by the owner's rules -- so the page
 * says "Your internet time is up, Kees" and has one button. The button
 * asks as the household page's own does (askAs): one open at a time, none
 * within ten minutes, and whoever answers asks gets a message.
 *
 * Who can ask: only for the device's own owner, only when their schedule
 * or day's time paused them. A pause somebody set by hand says who and
 * has no button (the operator: "1. Agree"). Somebody with the device can
 * at most ask; an answer is still somebody else's.
 *
 * Served on port 80 as well as 443 (cmd/panel-api/redirect.go): plain
 * HTTP needs no certificate warning, and is what a device's check for a
 * working connection uses. Like /here/, it reads and sets no session:
 * the page is built from the device's own state alone.
 */

// moreView is what the page says.
type moreView struct {
	Kind    string // unknown, nobody, on, given, everyone, hand, up, asked, refused
	Person  string
	Device  string
	By      string
	Minutes int
	Why     string
	Back    string
	Used    int
	Limit   int
	Pct     int
	Who     string
	AskedAt string
	AgainAt string
	Left    string
	Note    string
	Address string
	Refresh bool
}

// Paused: the page is about a pause, so the footer says what still works.
func (v moreView) Paused() bool {
	switch v.Kind {
	case "up", "asked", "refused", "hand", "everyone":
		return true
	}
	return false
}

// moreDevice finds the device an address belongs to, by the net module's neighbours.
func (s *Server) moreDevice(ctx context.Context, ip string) string {
	want, err := netip.ParseAddr(strings.TrimPrefix(strings.TrimSuffix(ip, "]"), "["))
	if err != nil {
		return ""
	}
	want = want.Unmap().WithZone("")
	var got netClients
	if err := s.moduleGetAs(ctx, "net", "/clients", "net.access", &got); err != nil {
		return ""
	}
	for _, c := range got.Clients {
		for _, a := range c.Addresses {
			if have, err := netip.ParseAddr(a.Addr); err == nil && have.Unmap().WithZone("") == want {
				return strings.ToLower(c.MAC)
			}
		}
	}
	return ""
}

// joinNames is "A", "A and B", "A, B and C".
func joinNames(n []string) string {
	switch len(n) {
	case 0:
		return ""
	case 1:
		return n[0]
	}
	return strings.Join(n[:len(n)-1], ", ") + " and " + n[len(n)-1]
}

// minutesWords is 45 min, 1 hour, 2 hours, 1 hour 30 min.
func minutesWords(m int) string {
	h, r := m/60, m%60
	hw := ""
	switch {
	case h == 1:
		hw = "1 hour"
	case h > 1:
		hw = itoa(int64(h)) + " hours"
	}
	switch {
	case hw == "":
		return itoa(int64(r)) + " min"
	case r == 0:
		return hw
	}
	return hw + " " + itoa(int64(r)) + " min"
}

// backWords is "at 20:15", "tomorrow at 07:00", "on Monday at 07:00", "on 2 Jan at 07:00".
func backWords(at, now time.Time) string {
	at, now = at.Local(), now.Local()
	day := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local) }
	days := int(day(at).Sub(day(now)).Hours()/24 + 0.5)
	clock := at.Format("15:04")
	switch {
	case days <= 0:
		return "at " + clock
	case days == 1:
		return "tomorrow at " + clock
	case days < 7:
		return "on " + at.Format("Monday") + " at " + clock
	}
	return "on " + at.Format("2 Jan") + " at " + clock
}

/* moreAnswerers is who gets the ask: those reached by a message, and,
 * when nobody is, those who answer on the household page. */
func (s *Server) moreAnswerers(ctx context.Context) (reached, answer []string) {
	users, _ := s.cfg.Store.ListUsers(ctx)
	for _, u := range users {
		if u.Disabled || !s.answersAsks(ctx, u) {
			continue
		}
		answer = append(answer, whoName(&u))
		p := s.notifyPrefsOf(ctx, u.Username)
		if p.wants("requests") && p.reaches() && s.mayHave(ctx, u, "requests") {
			reached = append(reached, whoName(&u))
		}
	}
	return reached, answer
}

// moreState is the page for the device at ip.
func (s *Server) moreState(ctx context.Context, ip string) (moreView, int64) {
	now := s.now()
	v := moreView{Kind: "unknown"}
	mac := s.moreDevice(ctx, ip)
	if mac == "" {
		return v, 0
	}
	v.Device = s.deviceLabels(ctx)[mac]
	if v.Device == "" {
		v.Device = "This device"
	}
	pauses := s.householdPauses(ctx, nil)
	people, _ := pauses["people"].([]*hhPausePerson)
	var hp *hhPausePerson
	var d *hhPauseDevice
	for _, p := range people {
		for i := range p.Devices {
			if p.Devices[i].MAC == mac {
				hp, d = p, &p.Devices[i]
			}
		}
	}
	if d == nil {
		if house, ok := pauses["house"].([]hhPauseDevice); ok {
			for i := range house {
				if house[i].MAC == mac {
					d = &house[i]
				}
			}
		}
	}
	back := func(in *hhPauseInfo) string {
		if in == nil || in.Until == 0 {
			return ""
		}
		return backWords(time.Unix(in.Until, 0), now)
	}
	// For everyone, first: asking can't lift it.
	if ev, ok := pauses["everyone"].(*hhPauseInfo); ok && ev != nil {
		v.Kind, v.By, v.Back = "everyone", ev.By, back(ev)
		if hp != nil {
			v.Person = hp.Name
		}
		return v, 0
	}
	if hp == nil {
		v.Kind = "nobody"
		if d != nil && d.Paused != nil {
			v.By, v.Back = d.Paused.By, back(d.Paused)
		}
		return v, 0
	}
	v.Person = hp.Name
	/* Why it's paused: the device's own pause, else its own schedule or
	 * day's time, else its person's -- which a device free of its
	 * person's rules (1.216.0) is not. */
	var why *hhPauseInfo
	var allowance *allowanceView
	if d != nil {
		why = d.Paused
		if why == nil && d.Schedule != nil && d.Schedule.Paused {
			why = &hhPauseInfo{By: "the schedule", Schedule: true, Until: d.Schedule.Until}
		}
		if why == nil && d.Allowance != nil && d.Allowance.Out {
			why, allowance = &hhPauseInfo{By: "the daily internet time", Allowance: true, Until: d.Allowance.Until}, d.Allowance
		}
	}
	if why == nil && hp.Paused != nil && !(d != nil && d.Free && (hp.Paused.Schedule || hp.Paused.Allowance)) {
		why = hp.Paused
	}
	/* The day's time it is: the device's own, else its person's. A pause
	 * the day's time made is kept on the device too, so the reason and
	 * the figures are found apart. */
	if why != nil && why.Allowance && allowance == nil {
		if d != nil && d.Allowance != nil && d.Allowance.Limit > 0 {
			allowance = d.Allowance
		} else {
			allowance = hp.Allowance
		}
	}
	// The latest ask of theirs, and whether it's still current.
	var last *timeAsk
	asks := s.loadAsks(ctx)
	for i := range asks {
		if asks[i].Person == hp.ID && (last == nil || asks[i].At > last.At) {
			last = &asks[i]
		}
	}
	answeredLately := last != nil && last.AnsAt != 0 && now.Sub(time.Unix(last.AnsAt, 0)) < time.Hour
	// Who answered, by the name the page gives them.
	answered := ""
	if last != nil {
		answered = s.userNames(ctx)[last.Answered]
		if answered == "" {
			answered = last.Answered
		}
	}
	if why == nil {
		v.Kind = "on"
		if answeredLately && last.State == "given" {
			v.Kind, v.By, v.Minutes = "given", answered, last.Minutes
		}
		if a := hp.Allowance; a != nil && a.Limit > 0 && !a.NoLimit {
			v.Left = minutesWords(a.Left) + " of internet time left today"
		}
		return v, 0
	}
	v.Back = back(why)
	if !why.Schedule && !why.Allowance {
		v.Kind, v.By = "hand", why.By
		return v, 0
	}
	if why.Allowance && allowance != nil && allowance.Limit > 0 {
		v.Why = "Today’s " + minutesWords(allowance.Limit) + " are used."
		v.Used, v.Limit, v.Pct = allowance.Used, allowance.Limit, 100
	} else {
		v.Why = "Your schedule pauses the internet now."
	}
	reached, answer := s.moreAnswerers(ctx)
	switch {
	case len(reached) > 0:
		v.Who = joinNames(reached) + " get a message. They can give 15\u00a0min, 30\u00a0min or 1\u00a0hour."
		if len(reached) == 1 {
			v.Who = reached[0] + " gets a message, and can give 15\u00a0min, 30\u00a0min or 1\u00a0hour."
		}
	case len(answer) > 0:
		v.Who = "Nobody gets messages yet. " + joinNames(answer) + " will see it on panel’s household page."
	}
	v.Kind = "up"
	if last != nil && last.State == "open" {
		v.Kind, v.AskedAt, v.Refresh = "asked", time.Unix(last.At, 0).Local().Format("15:04"), true
	} else if answeredLately && last.State == "refused" {
		v.Kind, v.By = "refused", answered
		if again := time.Unix(last.At, 0).Add(10 * time.Minute); again.After(now) {
			v.AgainAt = again.Local().Format("15:04")
		}
	}
	return v, hp.ID
}

/* sameOrigin: a form posted from the page itself. A site elsewhere can
 * make a browser post here too; the browser then says where from. */
func sameOrigin(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
	default:
		return false
	}
	if o := r.Header.Get("Origin"); o != "" && o != "null" {
		u, err := url.Parse(o)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	}
	return true
}

/* MoreHandler is GET and POST /more. behindProxy as HereHandler's: on the
 * panel's own listener the trusted proxies' word is taken; on port 80 the
 * connection's own address. */
func (s *Server) MoreHandler(behindProxy bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := ""
		if behindProxy {
			ip = s.clientIP(r)
		} else if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
			ip = h
		}
		ctx := r.Context()
		v, person := s.moreState(ctx, ip)
		if r.Method == http.MethodPost {
			if !sameOrigin(r) {
				http.Error(w, "ask from the page itself", http.StatusForbidden)
				return
			}
			if person != 0 && (v.Kind == "up" || (v.Kind == "refused" && v.AgainAt == "")) {
				_, problem := s.askAs(r, person, v.Person, "device "+v.Device)
				if problem == "" {
					w.Header().Set("Cache-Control", "no-store")
					w.Header().Set("Location", "/more")
					w.WriteHeader(http.StatusSeeOther)
					return
				}
				v.Note = problem
			}
		}
		v.Address = "panel.home.arpa/more"
		if host := r.Host; host != "" {
			if h, _, err := net.SplitHostPort(host); err == nil {
				host = h
			}
			v.Address = host + "/more"
		}
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		w.WriteHeader(http.StatusOK)
		morePage.Execute(w, v)
	})
}

var morePage = template.Must(template.New("more").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
{{if .Refresh}}<meta http-equiv="refresh" content="10">{{end}}
<title>{{if eq .Kind "up"}}Your internet time is up{{else if eq .Kind "asked"}}Asked for more time{{else}}panel{{end}}</title>
<style>
*{box-sizing:border-box}
body{margin:0;background:#F2F3F5;color:#1D1D1F;font:17px/1.45 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}
main{max-width:440px;margin:0 auto;padding:28px 20px 24px;display:flex;flex-direction:column;gap:20px;min-height:100vh}
.top{display:flex;justify-content:space-between;align-items:center}
.brand{font-weight:600;font-size:22px}
.dev,.small{font-size:14px;color:#5F5F66}
.card{background:#fff;border-radius:16px;padding:28px 24px;display:flex;flex-direction:column;gap:16px}
.icon{width:56px;height:56px;border-radius:28px;display:flex;align-items:center;justify-content:center}
.blue{background:#E7F1FD;color:#0A66C9}.teal{background:#E1F2F4;color:#0E6F7E}.green{background:#E5F3E8;color:#1F6B35}.amber{background:#FBF2E0;color:#8A5A00}
h1{margin:0;font-size:28px;line-height:1.2;font-weight:600}
p{margin:0}
.box{background:#F7F8F9;border-radius:12px;padding:14px 16px;font-size:15px;color:#5F5F66}
.bar{height:8px;border-radius:4px;background:#E4E5E9;overflow:hidden;margin-top:6px}.bar span{display:block;height:100%;background:#8A5A00}
.row{display:flex;justify-content:space-between}
button{height:52px;width:100%;border:0;border-radius:12px;background:#0A66C9;color:#fff;font:600 17px system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;cursor:pointer}
.note{background:#FBF2E0;color:#8A5A00;border-radius:12px;padding:12px 16px;font-size:15px}
.grow{flex-grow:1}
.small{text-align:center}
</style></head><body><main>
<div class="top"><span class="brand">panel</span><span class="dev">{{.Device}}</span></div>
{{if eq .Kind "up"}}
<div class="card"><div class="icon teal" aria-hidden="true"><svg width="28" height="28" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/></svg></div>
<h1>Your internet time is up, {{.Person}}</h1>
<p>{{.Why}}{{if .Back}} The internet comes back {{.Back}}.{{end}}</p>
{{if .Limit}}<div class="box"><div class="row"><span>Internet time today</span><span>all used</span></div><div class="bar"><span style="width:100%"></span></div></div>{{end}}
</div>
{{if .Note}}<p class="note">{{.Note}}</p>{{end}}
<form method="post" action="/more"><button type="submit">Ask for more time</button></form>
{{if .Who}}<p class="small">{{.Who}}</p>{{end}}
{{else if eq .Kind "asked"}}
<div class="card"><div class="icon blue" aria-hidden="true"><svg width="28" height="28" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><path d="M7 3h10M7 21h10M8 3c0 5 8 5 8 9s-8 4-8 9M16 3c0 5-8 5-8 9s8 4 8 9"/></svg></div>
<h1>Asked. Waiting for an answer</h1>
<p>You asked at {{.AskedAt}}. {{.Who}} The answer shows here when it comes.</p>
<div class="box">Keep this page open, or come back to it.</div>
</div>
{{else if eq .Kind "refused"}}
<div class="card"><div class="icon amber" aria-hidden="true"><svg width="28" height="28" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/></svg></div>
<h1>{{.By}} said no this time</h1>
<p>{{if .Back}}The internet comes back {{.Back}}.{{else}}The internet stays paused for now.{{end}}</p>
</div>
{{if .Note}}<p class="note">{{.Note}}</p>{{end}}
{{if .AgainAt}}<p class="small">You can ask again from {{.AgainAt}}.</p>{{else}}<form method="post" action="/more"><button type="submit">Ask again</button></form>{{end}}
{{else if eq .Kind "given"}}
<div class="card"><div class="icon green" aria-hidden="true"><svg width="28" height="28" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg></div>
<h1>{{if .Minutes}}{{.By}} gave you {{.Minutes}}&nbsp;min more{{else}}{{.By}} let you back on{{end}}</h1>
<p>The internet is back on. You can close this page.</p>
{{if .Left}}<div class="box">{{.Left}}</div>{{end}}
</div>
{{else if eq .Kind "on"}}
<div class="card"><div class="icon green" aria-hidden="true"><svg width="28" height="28" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><path d="M5 12.5l4.5 4.5L19 7.5"/></svg></div>
<h1>Your internet is on{{if .Person}}, {{.Person}}{{end}}</h1>
<p>Nothing is paused on this device.</p>
{{if .Left}}<div class="box">{{.Left}}</div>{{end}}
</div>
{{else if eq .Kind "hand"}}
<div class="card"><div class="icon amber" aria-hidden="true"><svg width="28" height="28" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><rect x="7" y="6" width="3" height="12" rx="1"/><rect x="14" y="6" width="3" height="12" rx="1"/></svg></div>
<h1>{{.By}} paused the internet on this device</h1>
<p>{{if .Back}}It comes back {{.Back}}.{{else}}It stays paused until {{.By}} lets it back on.{{end}} Asking for more time isn’t possible for this pause.</p>
</div>
{{else if eq .Kind "everyone"}}
<div class="card"><div class="icon amber" aria-hidden="true"><svg width="28" height="28" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"><rect x="7" y="6" width="3" height="12" rx="1"/><rect x="14" y="6" width="3" height="12" rx="1"/></svg></div>
<h1>{{.By}} paused the internet for everyone</h1>
<p>{{if .Back}}It comes back {{.Back}}.{{else}}It stays paused until {{.By}} lets it back on.{{end}}</p>
</div>
{{else if eq .Kind "nobody"}}
<div class="card">
<h1>panel doesn’t know whose device this is</h1>
<p>{{if .By}}The internet is paused on it. {{end}}Somebody at home can say whose it is on panel’s household page. Then you can ask for more time here.</p>
</div>
{{else}}
<div class="card">
<h1>panel can’t tell which device this is</h1>
<p>Open this page on the device whose internet is paused, while it’s on the home network.</p>
</div>
{{end}}
<div class="grow"></div>
<p class="small">{{if .Paused}}The printer and other things at home still work.<br>{{end}}{{.Address}}</p>
</main></body></html>
`))
