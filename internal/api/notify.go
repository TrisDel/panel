package api

/* Notifications (1.205.0; design/appliances.md, decisions 417-420).
 *
 * The operator: "notifications would be cool", by ntfy and email --
 * "Nobody uses telegram here." Each account says where (an ntfy topic on
 * ntfy.sh, an email address) and what: problems at home, new devices,
 * asks for more time (who may pause anyone), and their own internet time
 * (who is a person). An administrator says how mail is sent: the
 * household's own provider, by SMTP.
 *
 * What is said is mostly what Activity already says: addMoment hands each
 * new line to notifyMoment, which picks the ones worth a phone buzzing.
 * The internet's being down is said when it is back -- while it is down,
 * neither ntfy.sh nor the mail server can be reached.
 *
 * Kept in household_state, by username, so a backup carries them and a
 * restore keeps them with the right account: notify.user.<name>, and the
 * mail settings as notify.smtp. */

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"panel/internal/cards"
	"panel/internal/httpx"
	"panel/internal/notify"
	"panel/internal/pausesched"
	"panel/internal/qr"
	"panel/internal/store"
)

const (
	notifyUserKV   = "notify.user."
	notifySMTPKV   = "notify.smtp"
	notifySecretKV = "notify.secret"
	notifyAsksKV   = "notify.asks"
)

// notifyEvent is a kind of message an account may ask for.
type notifyEvent struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Hint  string `json:"hint"`
	perm  string // "" for anyone; "person" for who is a person at home
}

var notifyEvents = []notifyEvent{
	{ID: "problems", Label: "Problems at home", perm: "panel.admin",
		Hint: "The internet down and back, a disk failing or filling, a backup to the NAS failing, DNS, and someone pressing Tell."},
	{ID: "devices", Label: "New devices", perm: "panel.admin", Hint: "A device joins that panel hasn't seen before."},
	{ID: "apps", Label: "App updates", perm: "apps.manage",
		Hint: "A newer version of an installed app is out, and an update's undo is about to run out."},
	{ID: "requests", Label: "Asks for more time", perm: "answers",
		Hint: "Someone asks for more internet time. Answer straight from the notification."},
	{ID: "time", Label: "Your internet time", perm: "person",
		Hint: "10 minutes left today, bedtime in 10 minutes, and the answer when you ask for more."},
	/* The children's, for who answers their asks (1.214.0): what "time"
	 * tells the child, told to the parent too, with More time and Later
	 * on the app's notification. */
	{ID: "kids", Label: "Children's time running out", perm: "answers",
		Hint: "10 minutes of internet left today, and bedtime in 10 minutes, for each child with a bedtime or a daily time."},
}

// notifyPrefs is an account's own.
type notifyPrefs struct {
	Ntfy  string `json:"ntfy,omitempty"`
	Email string `json:"email,omitempty"`
	/* App: to the account's phones with the panel app, through Expo
	 * (1.214.0, notify/expo.go) -- each phone that gave the panel an
	 * address (POST /api/phone/push). */
	App    bool        `json:"app,omitempty"`
	Events []string    `json:"events,omitempty"`
	Last   *notifyLast `json:"last,omitempty"`
}

// notifyLast is how the last message went, for the settings to say.
type notifyLast struct {
	At      int64  `json:"at"`
	Title   string `json:"title"`
	Problem string `json:"problem,omitempty"`
}

// reaches says a message has somewhere to go: ntfy, email, or the app.
func (p notifyPrefs) reaches() bool { return p.Ntfy != "" || p.Email != "" || p.App }

func (p notifyPrefs) wants(id string) bool {
	for _, e := range p.Events {
		if e == id {
			return true
		}
	}
	return false
}

func (s *Server) notifyPrefsOf(ctx context.Context, username string) notifyPrefs {
	var p notifyPrefs
	if v, _ := s.cfg.Store.HouseholdGet(ctx, notifyUserKV+username); v != "" {
		json.Unmarshal([]byte(v), &p)
	}
	return p
}

func (s *Server) saveNotifyPrefs(ctx context.Context, username string, p notifyPrefs) error {
	if !p.reaches() && len(p.Events) == 0 {
		return s.cfg.Store.HouseholdSet(ctx, notifyUserKV+username, "")
	}
	b, _ := json.Marshal(p)
	return s.cfg.Store.HouseholdSet(ctx, notifyUserKV+username, string(b))
}

func (s *Server) notifySMTP(ctx context.Context) notify.SMTP {
	var m notify.SMTP
	if v, _ := s.cfg.Store.HouseholdGet(ctx, notifySMTPKV); v != "" {
		json.Unmarshal([]byte(v), &m)
	}
	return m
}

// personOf is the person an account is, at home; 0 when none.
func (s *Server) personOf(ctx context.Context, username string) (int64, string) {
	people, _ := s.cfg.Store.People(ctx)
	for _, p := range people {
		if p.Username != "" && p.Username == username {
			return p.ID, p.Name
		}
	}
	return 0, ""
}

/* answersAsks is who gives more time when asked: who may pause anyone,
 * and who uses the household page without a bedtime or daily time of
 * their own -- a grown-up, not a brother. */
func (s *Server) answersAsks(ctx context.Context, u store.User) bool {
	g, err := s.cfg.Store.GrantsOf(ctx, u.ID)
	if err != nil || g == nil {
		return false
	}
	if g.Can("core.device.pause") {
		return true
	}
	if !g.Can("core.household.act") {
		return false
	}
	id, _ := s.personOf(ctx, u.Username)
	if id == 0 {
		return true
	}
	// Said to be a grown-up or a child (1.217.0); else, no rules of their own.
	if people, err := s.cfg.Store.People(ctx); err == nil {
		for _, p := range people {
			if p.ID == id && p.Role != "" {
				return p.Role == store.RoleGrownUp
			}
		}
	}
	return !s.hasRules(ctx, id)
}

/* roleOf is whether somebody is a grown-up or a child (1.217.0): as said
 * on the People page or in the app, else as before -- a bedtime or a daily
 * time of their own, or a device's of theirs, makes a child. */
func (s *Server) roleOf(ctx context.Context, p store.Person) (role string, said bool) {
	if p.Role != "" {
		return p.Role, true
	}
	if s.hasRules(ctx, p.ID) {
		return store.RoleChild, false
	}
	return store.RoleGrownUp, false
}

// hasRules says a person has a bedtime or a daily time, theirs or a device's of theirs.
func (s *Server) hasRules(ctx context.Context, person int64) bool {
	keys := map[string]bool{scheduleKey(person, ""): true}
	owners, _ := s.cfg.Store.DeviceOwners(ctx)
	for mac, id := range owners {
		if id == person {
			keys[scheduleKey(0, mac)] = true
		}
	}
	scheds, _ := s.loadSchedules(ctx)
	all, _ := s.loadAllowances(ctx)
	for k := range keys {
		if _, ok := scheds[k]; ok {
			return true
		}
		if _, ok := all[k]; ok {
			return true
		}
	}
	return false
}

// eventsFor are the kinds of message an account may have.
func (s *Server) eventsFor(ctx context.Context, u store.User) []notifyEvent {
	g, err := s.cfg.Store.GrantsOf(ctx, u.ID)
	var out []notifyEvent
	for _, e := range notifyEvents {
		switch e.perm {
		case "person":
			// Who has a bedtime or a daily time to be told of.
			if id, _ := s.personOf(ctx, u.Username); id == 0 || !s.hasRules(ctx, id) {
				continue
			}
		case "answers":
			if !s.answersAsks(ctx, u) {
				continue
			}
		default:
			if err != nil || g == nil || !g.Can(e.perm) {
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

/* panelURL is where a notification's links go: panel's own name, when it
 * has one (Its name), which works at home and, through the relay, from
 * outside; else none, and a message carries no links. */
func (s *Server) panelURL(ctx context.Context) string {
	if s.cfg.PanelURL != "" {
		return strings.TrimRight(s.cfg.PanelURL, "/")
	}
	if s.cfg.Broker == nil {
		return ""
	}
	var st struct {
		Name string `json:"name"`
	}
	if err := s.cfg.Broker.Call(ctx, "core.cert.state", map[string]any{}, actorFor("panel"), &st); err != nil || st.Name == "" {
		return ""
	}
	return "https://" + st.Name
}

// notifySend is how a message leaves: ntfy and email, unless a test catches it.
func (s *Server) notifySend(ctx context.Context, username string, p notifyPrefs, m notify.Message) []string {
	var problems []string
	if s.cfg.NotifySink != nil {
		if p.Ntfy != "" {
			s.cfg.NotifySink(username, "ntfy", m)
		}
		if p.Email != "" {
			s.cfg.NotifySink(username, "email", m)
		}
		if p.App {
			if phones := s.pushPhonesOf(ctx, username); len(phones) > 0 {
				s.cfg.NotifySink(username, "app", s.forApp(m))
			}
		}
		return nil
	}
	if p.Ntfy != "" {
		if err := (notify.Ntfy{Server: notify.NtfyServer}).Send(ctx, p.Ntfy, m); err != nil {
			problems = append(problems, "ntfy: "+err.Error())
		}
	}
	if p.App {
		if phones := s.pushPhonesOf(ctx, username); len(phones) == 0 {
			problems = append(problems, "the app: no phone with the panel app has notifications on")
		} else {
			var toks []string
			for _, ph := range phones {
				toks = append(toks, ph.Token)
			}
			res := notify.Expo{URL: s.cfg.ExpoURL}.Send(ctx, toks, s.forApp(m))
			for _, g := range res.Gone {
				s.cfg.Store.ForgetPushToken(ctx, g)
			}
			for _, pr := range res.Problems {
				problems = append(problems, "the app: "+pr)
			}
		}
	}
	if p.Email != "" {
		smtp := s.notifySMTP(ctx)
		if !smtp.Ready() {
			problems = append(problems, "email: no mail server is set up")
		} else if err := smtp.Send(ctx, p.Email, m); err != nil {
			problems = append(problems, "email: "+err.Error())
		}
	}
	return problems
}

// deliver sends m to one account, in the background, and keeps how it went.
func (s *Server) deliver(username string, m notify.Message) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		p := s.notifyPrefsOf(ctx, username)
		if !p.reaches() {
			return
		}
		problems := s.notifySend(ctx, username, p, m)
		p = s.notifyPrefsOf(ctx, username) // changed meanwhile, perhaps
		p.Last = &notifyLast{At: time.Now().Unix(), Title: m.Title, Problem: strings.Join(problems, "; ")}
		s.saveNotifyPrefs(ctx, username, p)
		for _, pr := range problems {
			s.cfg.Logger.Printf("notify: %s: %s", username, pr)
		}
	}()
}

/* notifyWho sends m to every account that asked for event and may have
 * it -- for "time", only the person's own account. */
func (s *Server) notifyWho(ctx context.Context, event string, person int64, m notify.Message) {
	users, err := s.cfg.Store.ListUsers(ctx)
	if err != nil {
		return
	}
	for _, u := range users {
		if u.Disabled {
			continue
		}
		p := s.notifyPrefsOf(ctx, u.Username)
		if !p.wants(event) || !p.reaches() {
			continue
		}
		if event == "time" {
			if id, _ := s.personOf(ctx, u.Username); id == 0 || id != person {
				continue
			}
		} else if !s.mayHave(ctx, u, event) {
			continue
		} else if id, _ := s.personOf(ctx, u.Username); event == "kids" && id != 0 && id == person {
			// A parent with rules of their own is told theirs as "time", not again as a child's.
			continue
		}
		s.deliver(u.Username, m)
	}
}

func (s *Server) mayHave(ctx context.Context, u store.User, event string) bool {
	for _, e := range s.eventsFor(ctx, u) {
		if e.ID == event {
			return true
		}
	}
	return false
}

/* notifyMoment picks, from what Activity says, what is worth a buzz: a
 * problem starting or ending, the internet back after being down, a NAS
 * backup failing, Unbound, someone pressing Tell; a new device. */
func (s *Server) notifyMoment(ctx context.Context, m store.Moment) {
	base := s.panelURL(ctx)
	click := ""
	if base != "" {
		click = base + "/#" + momentLink(m)
	}
	msg := notify.Message{Title: m.Text, Body: m.Detail, Click: click, Priority: 3}
	if m.Words != "" {
		msg.Body = m.Words
	}
	for _, f := range m.Facts {
		msg.Facts = append(msg.Facts, notify.Fact{Name: f.Name, Value: f.Value})
	}
	switch {
	case m.Kind == "health" || m.Kind == "backup" || m.Kind == "resolver":
		if m.Level == cards.LevelGood {
			msg.Priority, msg.Tags = 2, []string{"white_check_mark"}
			msg.Label, msg.Tone = "Fixed", notify.ToneGood
		} else {
			msg.Priority, msg.Tags = 4, []string{"warning"}
			msg.Label, msg.Tone = "Problem", notify.ToneProblem
		}
	case m.Kind == "outage":
		msg.Tags = []string{"electric_plug"}
		msg.Label, msg.Tone = "Internet", notify.ToneProblem
	case m.Kind == "household" && m.Level == cards.LevelWarn: // Tell
		msg.Priority, msg.Tags = 4, []string{"raising_hand"}
		msg.Label, msg.Tone = "Household", notify.ToneHousehold
	case m.Kind == "appupdate" || m.Kind == "appundo": // 1.212.0; app_updates.go
		msg.Label, msg.Tone, msg.Tags = "Apps", notify.ToneInfo, []string{"package"}
		if m.Kind == "appundo" {
			msg.Tone, msg.Tags = notify.ToneProblem, []string{"hourglass"}
		}
		s.notifyWho(ctx, "apps", 0, msg)
		return
	case m.Kind == "device" && !strings.HasPrefix(m.Text, "Found "):
		s.notifyDevice(ctx, m, click)
		return
	default:
		return
	}
	if msg.Body == "" {
		msg.Body = "panel, " + time.Now().Format("15:04")
	}
	s.notifyWho(ctx, "problems", 0, msg)
}

/* New devices come in bursts -- a visitor's phone, tablet and watch -- so
 * they are gathered for half a minute and said in one message. */
type deviceBatch struct {
	mu    sync.Mutex
	lines []string
	timer *time.Timer
	click string
}

func (s *Server) notifyDevice(ctx context.Context, m store.Moment, click string) {
	b := &s.notifyDevices
	b.mu.Lock()
	defer b.mu.Unlock()
	line := m.Text
	if m.Detail != "" {
		line += " (" + m.Detail + ")"
	}
	b.lines = append(b.lines, line)
	b.click = click
	if b.timer != nil {
		return
	}
	wait := s.cfg.NotifyGather
	if wait <= 0 {
		wait = 30 * time.Second
	}
	b.timer = time.AfterFunc(wait, func() {
		b.mu.Lock()
		lines, click := b.lines, b.click
		b.lines, b.timer = nil, nil
		b.mu.Unlock()
		title := lines[0]
		if len(lines) > 1 {
			title = strconv.Itoa(len(lines)) + " new devices on the network"
		}
		s.notifyWho(context.Background(), "devices", 0, notify.Message{Title: title, Body: strings.Join(lines, "\n"),
			Click: click, Priority: 3, Tags: []string{"new"}, Label: "Devices", Tone: notify.ToneInfo})
	})
}

// --- The settings ------------------------------------------------------

// notifyTarget is the account a request is about: one's own, or, for an administrator, ?user=.
func (s *Server) notifyTarget(r *http.Request) (*store.User, string) {
	u := httpx.User(r.Context())
	if u == nil {
		return nil, "Sign in first."
	}
	name := r.URL.Query().Get("user")
	if name == "" || name == u.Username {
		return u, ""
	}
	if !httpx.Grants(r.Context()).Can("core.user.write") {
		return nil, "Only an administrator sets somebody else's notifications."
	}
	users, _ := s.cfg.Store.ListUsers(r.Context())
	for i := range users {
		if users[i].Username == name {
			return &users[i], ""
		}
	}
	return nil, "No such account."
}

func (s *Server) handleNotify(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u, problem := s.notifyTarget(r)
	if u == nil {
		httpx.Fail(w, http.StatusForbidden, "forbidden", problem)
		return
	}
	p := s.notifyPrefsOf(ctx, u.Username)
	smtp := s.notifySMTP(ctx)
	phones := []string{}
	for _, ph := range s.pushPhonesOf(ctx, u.Username) {
		phones = append(phones, ph.Name)
	}
	out := map[string]any{"user": u.Username, "ntfy": p.Ntfy, "ntfy_server": notify.NtfyServer, "email": p.Email,
		"app": p.App, "app_phones": phones,
		"events": p.Events, "available": s.eventsFor(ctx, *u), "last": p.Last, "email_ready": smtp.Ready(),
		"links": s.panelURL(ctx) != ""}
	if p.Ntfy != "" {
		out["ntfy_url"] = notify.NtfyServer + "/" + p.Ntfy
		if c, err := qr.Encode(notify.NtfyServer + "/" + p.Ntfy); err == nil {
			out["ntfy_qr"] = c.Rows()
		}
	}
	if httpx.Grants(ctx).Can("panel.admin") {
		smtp.Password = map[bool]string{true: "kept", false: ""}[smtp.Password != ""]
		out["smtp"] = smtp
	}
	httpx.JSON(w, http.StatusOK, out)
}

func (s *Server) handleSetNotify(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Ntfy   *string  `json:"ntfy"` // "new" for a new topic, "" off, or the topic itself
		Email  *string  `json:"email"`
		App    *bool    `json:"app"`
		Events []string `json:"events"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	u, problem := s.notifyTarget(r)
	if u == nil {
		httpx.Fail(w, http.StatusForbidden, "forbidden", problem)
		return
	}
	refuse := func(msg string) { httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": msg}) }
	p := s.notifyPrefsOf(ctx, u.Username)
	if req.Ntfy != nil {
		switch t := strings.TrimSpace(*req.Ntfy); {
		case t == "new":
			p.Ntfy = notify.NewTopic()
		case t == "":
			p.Ntfy = ""
		case notify.ValidTopic(t) && len(t) >= 16:
			p.Ntfy = t
		default:
			refuse("An ntfy topic is letters, digits, - and _, and at least 16 long: anyone who knows it reads it.")
			return
		}
	}
	if req.Email != nil {
		e := strings.TrimSpace(*req.Email)
		if e != "" && !notify.ValidAddress(e) {
			refuse("That isn't an email address.")
			return
		}
		p.Email = e
	}
	if req.App != nil {
		p.App = *req.App
	}
	if req.Events != nil {
		may := map[string]bool{}
		for _, e := range s.eventsFor(ctx, *u) {
			may[e.ID] = true
		}
		p.Events = nil
		for _, e := range req.Events {
			if may[e] {
				p.Events = append(p.Events, e)
			}
		}
		sort.Strings(p.Events)
	}
	if err := s.saveNotifyPrefs(ctx, u.Username, p); err != nil {
		refuse(err.Error())
		return
	}
	s.audit(ctx, store.AuditEntry{Action: "core.notify.set", Target: u.Username, Result: store.ResultOK, RemoteAddr: s.clientIP(r),
		Actor: httpx.User(ctx).Username, ActorID: &httpx.User(ctx).ID,
		Detail: fmt.Sprintf("ntfy %v, email %v, app %v, %s", p.Ntfy != "", p.Email != "", p.App, strings.Join(p.Events, ","))})
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleNotifyTest sends a test now, and says how each way went.
func (s *Server) handleNotifyTest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u, problem := s.notifyTarget(r)
	if u == nil {
		httpx.Fail(w, http.StatusForbidden, "forbidden", problem)
		return
	}
	p := s.notifyPrefsOf(ctx, u.Username)
	if !p.reaches() {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "Switch on ntfy or the panel app, or fill in an email address first."})
		return
	}
	m := notify.Message{Title: "panel can reach you", Body: "This is how panel's messages arrive. Nothing is wrong.", Priority: 3, Tags: []string{"wave"},
		Label: "Test message", Tone: notify.ToneInfo}
	if base := s.panelURL(ctx); base != "" {
		m.Click = base + "/"
	}
	cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	problems := s.notifySend(cctx, u.Username, p, m)
	p.Last = &notifyLast{At: time.Now().Unix(), Title: m.Title, Problem: strings.Join(problems, "; ")}
	s.saveNotifyPrefs(ctx, u.Username, p)
	if len(problems) > 0 {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": strings.Join(problems, "; ")})
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleSetNotifySMTP keeps how mail is sent; an empty password keeps the one there.
func (s *Server) handleSetNotifySMTP(w http.ResponseWriter, r *http.Request) {
	var req notify.SMTP
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	refuse := func(msg string) { httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": msg}) }
	req.Host, req.Username, req.From = strings.TrimSpace(req.Host), strings.TrimSpace(req.Username), strings.TrimSpace(req.From)
	if req.Host == "" {
		s.cfg.Store.HouseholdSet(ctx, notifySMTPKV, "")
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
		return
	}
	if err := req.Check(); err != nil {
		refuse("Fill in " + err.Error() + ".")
		return
	}
	if req.Password == "" || req.Password == "kept" {
		req.Password = s.notifySMTP(ctx).Password
	}
	if req.Security == "none" && req.Password != "" && req.Host != "127.0.0.1" && req.Host != "localhost" {
		refuse("A password is only sent over TLS or STARTTLS.")
		return
	}
	b, _ := json.Marshal(req)
	if err := s.cfg.Store.HouseholdSet(ctx, notifySMTPKV, string(b)); err != nil {
		refuse(err.Error())
		return
	}
	u := httpx.User(ctx)
	s.audit(ctx, store.AuditEntry{Action: "core.notify.smtp", Target: req.Host, Result: store.ResultOK, RemoteAddr: s.clientIP(r),
		Actor: u.Username, ActorID: &u.ID, Detail: req.Security + ", port " + strconv.Itoa(req.Port) + ", from " + req.From})
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- Asking for more time ---------------------------------------------

// timeAsk is somebody asking for more internet time.
type timeAsk struct {
	ID     string `json:"id"`
	Person int64  `json:"person"`
	Name   string `json:"name"`
	// Minutes is what was given; the ask names none (1.205.2: the operator
	// chooses 15, 30 or 60 when it arrives).
	Minutes  int    `json:"minutes,omitempty"`
	By       string `json:"by"`
	At       int64  `json:"at"`
	State    string `json:"state"` // "open", "given", "refused", "lapsed", "closed"
	Answered string `json:"answered,omitempty"`
	AnsAt    int64  `json:"answered_at,omitempty"`
}

// An ask is answered within the hour, or lapses.
const askLasts = time.Hour

func (s *Server) loadAsks(ctx context.Context) []timeAsk {
	var a []timeAsk
	if v, _ := s.cfg.Store.HouseholdGet(ctx, notifyAsksKV); v != "" {
		json.Unmarshal([]byte(v), &a)
	}
	// A day's asks, no more; an open one past its hour lapses.
	now := s.now()
	keep := a[:0]
	for _, x := range a {
		if now.Sub(time.Unix(x.At, 0)) > 24*time.Hour {
			continue
		}
		if x.State == "open" && now.Sub(time.Unix(x.At, 0)) > askLasts {
			x.State = "lapsed"
		}
		keep = append(keep, x)
	}
	return keep
}

func (s *Server) saveAsks(ctx context.Context, a []timeAsk) {
	b, _ := json.Marshal(a)
	s.cfg.Store.HouseholdSet(ctx, notifyAsksKV, string(b))
}

// openAsk is a person's open ask, if any.
func openAsk(a []timeAsk, person int64) *timeAsk {
	for i := range a {
		if a[i].Person == person && a[i].State == "open" {
			return &a[i]
		}
	}
	return nil
}

func (s *Server) notifySecret(ctx context.Context) []byte {
	v, _ := s.cfg.Store.HouseholdGet(ctx, notifySecretKV)
	if b, err := hex.DecodeString(v); err == nil && len(b) == 32 {
		return b
	}
	b := make([]byte, 32)
	rand.Read(b)
	s.cfg.Store.HouseholdSet(ctx, notifySecretKV, hex.EncodeToString(b))
	return b
}

/* askToken is one answer to one ask, for one person to give: signed, so a
 * link cannot be made for another ask or another answer, and good only
 * while the ask is open. */
func (s *Server) askToken(ctx context.Context, id, user, answer string) string {
	payload := id + "." + user + "." + answer
	mac := hmac.New(sha256.New, s.notifySecret(ctx))
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:20])
}

func (s *Server) readAskToken(ctx context.Context, t string) (id, user, answer string, ok bool) {
	p, sig, found := strings.Cut(t, ".")
	if !found {
		return "", "", "", false
	}
	raw, err1 := base64.RawURLEncoding.DecodeString(p)
	got, err2 := base64.RawURLEncoding.DecodeString(sig)
	if err1 != nil || err2 != nil {
		return "", "", "", false
	}
	mac := hmac.New(sha256.New, s.notifySecret(ctx))
	mac.Write(raw)
	if !hmac.Equal(got, mac.Sum(nil)[:20]) {
		return "", "", "", false
	}
	parts := strings.SplitN(string(raw), ".", 3)
	if len(parts) != 3 {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

/* askFor is POST /api/household/ask: the person whose internet is paused by
 * their schedule or their day's time, or nearly so, asks those who may give
 * it. Once at a time, and not again within ten minutes of the last. */
func (s *Server) askFor(ctx context.Context, r *http.Request) (map[string]any, string) {
	u := httpx.User(ctx)
	person, name := s.personOf(ctx, u.Username)
	if person == 0 {
		return nil, "Only somebody who lives here asks for more time."
	}
	return s.askAs(r, person, name, u.Username)
}

/* askAs asks for person, by who asked: an account, or "device <label>"
 * for an ask from the page that needs no sign-in (more.go, 1.229.0). The
 * same rules either way: one open at a time, none within ten minutes. */
func (s *Server) askAs(r *http.Request, person int64, name, by string) (map[string]any, string) {
	ctx := r.Context()
	unlock := s.lockRules()
	asks := s.loadAsks(ctx)
	if x := openAsk(asks, person); x != nil {
		unlock()
		return nil, "You've asked already. The answer comes here, and as a message if you get them."
	}
	for _, x := range asks {
		if x.Person == person && s.now().Sub(time.Unix(x.At, 0)) < 10*time.Minute {
			unlock()
			return nil, "You asked a moment ago. Wait a few minutes before asking again."
		}
	}
	id := make([]byte, 6)
	rand.Read(id)
	x := timeAsk{ID: hex.EncodeToString(id), Person: person, Name: name, By: by, At: s.now().Unix(), State: "open"}
	asks = append(asks, x)
	s.saveAsks(ctx, asks)
	unlock()
	s.hhAudit(r, "core.household.ask", scheduleKey(person, ""), "", true, name+" asks for more internet time")
	sent := s.notifyAsk(ctx, x)
	return map[string]any{"ok": true, "ask": x, "told": sent}, ""
}

// askAnswers are the answers to an ask: the amounts, then no.
var askAnswers = []struct{ label, answer string }{
	{"15 min", "give15"}, {"30 min", "give30"}, {"1 hour", "give60"}, {"Say no", "refuse"},
}

// answerMinutes is an answer's minutes: 0 for no; false for no answer at all.
func answerMinutes(answer string) (int, bool) {
	switch answer {
	case "give15":
		return 15, true
	case "give30":
		return 30, true
	case "give60":
		return 60, true
	case "refuse":
		return 0, true
	}
	return 0, false
}

// notifyAsk sends an ask to everyone who answers them; how many it reached.
func (s *Server) notifyAsk(ctx context.Context, x timeAsk) int {
	base := s.panelURL(ctx)
	users, _ := s.cfg.Store.ListUsers(ctx)
	n := 0
	for _, u := range users {
		p := s.notifyPrefsOf(ctx, u.Username)
		if u.Disabled || !p.wants("requests") || !p.reaches() || !s.mayHave(ctx, u, "requests") {
			continue
		}
		m := notify.Message{Title: x.Name + " asks for more time",
			Body: x.Name + "'s internet is paused, or nearly. Give 15 min, 30 min or 1 hour. To say no, open panel.", Priority: 4, Tags: []string{"hourglass"},
			Label: "Household", Tone: notify.ToneHousehold}
		/* The app's notification answers with the same signed answers as
		 * ntfy's buttons, all four (1.214.0): it needs no link of the
		 * panel's own, as it knows the panel's address. */
		answers := map[string]any{}
		for _, a := range askAnswers {
			answers[a.answer] = s.askToken(ctx, x.ID, u.Username, a.answer)
		}
		m.Category = "ask"
		m.Data = map[string]any{"kind": "ask", "ask": x.ID, "person": x.Person, "name": x.Name, "answers": answers}
		if base != "" {
			m.Click = base + "/#household"
			/* ntfy shows three buttons at most: the three amounts. No is on
			 * the household page, which tapping the message opens, and in
			 * the email, which has room. */
			for _, a := range askAnswers {
				t := s.askToken(ctx, x.ID, u.Username, a.answer)
				act := notify.Action{Label: a.label, URL: base + "/api/notify/answer", EmailURL: base + "/api/notify/answer?t=" + t}
				if a.answer != "refuse" {
					act.POST, act.Body = true, `{"t":"`+t+`"}`
				} else {
					act.URL = act.EmailURL // a link to the page that asks, should a fourth ever be shown
					act.Quiet = true       // under the three, on its own, in the email
				}
				m.Actions = append(m.Actions, act)
			}
			m.Body = x.Name + "'s internet is paused, or nearly. How much more?"
		} else {
			m.Body += " Answer on panel's household page."
		}
		s.deliver(u.Username, m)
		n++
	}
	return n
}

/* answerAsk gives or refuses, as user: the time given is what More time and
 * Allow give -- extra minutes where the day's time is used up, an allowance
 * over a bedtime in force. */
func (s *Server) answerAsk(ctx context.Context, id, user, answer, from string) (timeAsk, string) {
	unlock := s.lockRules()
	asks := s.loadAsks(ctx)
	var x *timeAsk
	for i := range asks {
		if asks[i].ID == id {
			x = &asks[i]
		}
	}
	if x == nil {
		unlock()
		return timeAsk{}, "That ask is gone: asks are kept a day."
	}
	if mine, _ := s.personOf(ctx, user); mine != 0 && mine == x.Person {
		unlock()
		return *x, "Somebody else answers your own ask."
	}
	if x.State != "open" {
		unlock()
		state := map[string]string{"given": "was given already", "refused": "was answered no already", "lapsed": "lapsed: nobody answered within the hour",
			"closed": "is closed already: nothing paused them"}[x.State]
		if x.Answered != "" && x.State != "lapsed" {
			state += ", by " + x.Answered
		}
		return *x, "That ask " + state + "."
	}
	now := s.now()
	detail := ""
	minutes, ok := answerMinutes(answer)
	if !ok {
		unlock()
		return *x, "Give 15, 30 or 60 minutes, or say no."
	}
	if minutes > 0 {
		given, err := s.giveTimeLocked(ctx, x.Person, minutes, user, now)
		/* Nothing pauses them now (1.229.2): the ask is closed, not left
		 * open on top of the app until its hour is up -- the operator
		 * answered "15 min" and was told "Nothing pauses them now", and
		 * the ask stayed. Said as the answer's problem, so the app as it
		 * is says it; the asker is told too. */
		if err == errNothingToGive {
			x.State, x.Answered, x.AnsAt = "closed", user, now.Unix()
			s.saveAsks(ctx, asks)
			got := *x
			unlock()
			s.audit(ctx, store.AuditEntry{Action: "core.household.ask.closed", Actor: user, Target: scheduleKey(got.Person, ""),
				Detail: "nothing paused them (" + from + ")", Result: store.ResultOK})
			m := notify.Message{Title: "You're not paused now, so your ask for more time is closed.", Body: "Your ask for more internet time.",
				Priority: 3, Label: "Household", Tone: notify.ToneHousehold}
			s.notifyWho(ctx, "time", got.Person, m)
			return got, got.Name + " isn't paused now, so there was nothing to give. The ask is closed."
		}
		if err != "" {
			unlock()
			return *x, err
		}
		detail = given
		x.State, x.Minutes = "given", minutes
	} else {
		x.State = "refused"
		detail = "no more time"
	}
	x.Answered, x.AnsAt = user, now.Unix()
	s.saveAsks(ctx, asks)
	got := *x
	unlock()
	moment := got.Name + " given " + hoursWords(got.Minutes) + " more, by " + user
	if got.State == "refused" {
		moment = user + " said no to " + possessive(got.Name) + " ask for more time"
	}
	s.audit(ctx, store.AuditEntry{Action: "core.household.ask." + got.State, Actor: user, Target: scheduleKey(got.Person, ""), Detail: detail + " (" + from + ")", Result: store.ResultOK})
	s.addMoment(ctx, store.Moment{Source: "core", Kind: "household", Level: "good", Text: moment, Detail: detail, Link: "household"})
	s.rulesTick(ctx)
	s.tellAsker(ctx, got, user)
	return got, ""
}

// tellAsker tells who asked what the answer was.
func (s *Server) tellAsker(ctx context.Context, got timeAsk, user string) {
	words := user + " gave you " + hoursWords(got.Minutes) + " more."
	switch {
	case got.State == "refused":
		words = user + " said no this time."
	case got.Minutes == 0:
		words = user + " let you back on."
	}
	m := notify.Message{Title: words, Body: "Your ask for more internet time.", Priority: 3, Label: "Household", Tone: notify.ToneHousehold}
	if base := s.panelURL(ctx); base != "" {
		m.Click = base + "/#household"
	}
	s.notifyWho(ctx, "time", got.Person, m)
}

/* settleAsk answers a person's open ask with time given another way
 * (1.229.1): More time or No limit today, Allow or a day off over a
 * bedtime, Resume on a pause the schedule or the day's time made. The
 * operator approved the time and "in the app the request still shows in
 * the top": the ask stayed open until its hour was up. minutes is 0 when
 * the time given has no number -- until bedtime ends, no limit today.
 * person 0: the device's owner. Not under the rules' lock. */
func (s *Server) settleAsk(ctx context.Context, person int64, mac, user string, minutes int) {
	if person == 0 && mac != "" {
		owners, _ := s.cfg.Store.DeviceOwners(ctx)
		person = owners[strings.ToLower(mac)]
	}
	if person == 0 {
		return
	}
	unlock := s.lockRules()
	asks := s.loadAsks(ctx)
	x := openAsk(asks, person)
	if x == nil {
		unlock()
		return
	}
	x.State, x.Minutes, x.Answered, x.AnsAt = "given", minutes, user, s.now().Unix()
	s.saveAsks(ctx, asks)
	got := *x
	unlock()
	s.audit(ctx, store.AuditEntry{Action: "core.household.ask.given", Actor: user, Target: scheduleKey(person, ""),
		Detail: "answered by time given on the page", Result: store.ResultOK})
	s.tellAsker(ctx, got, user)
}

// errNothingToGive is giveTimeLocked's word for nobody paused and no daily time to add to.
const errNothingToGive = "Nothing pauses them now, so there's nothing to give."

/* giveTimeLocked gives a person minutes, under the rules' lock: extra
 * today on each of their allowances (theirs and their devices') that is
 * used up, and an allowance over each of their schedules in force. */
func (s *Server) giveTimeLocked(ctx context.Context, person int64, minutes int, by string, now time.Time) (string, string) {
	keys := []string{scheduleKey(person, "")}
	owners, _ := s.cfg.Store.DeviceOwners(ctx)
	for mac, id := range owners {
		if id == person {
			keys = append(keys, scheduleKey(0, mac))
		}
	}
	var did []string
	all, err := s.loadAllowances(ctx)
	if err != nil {
		return "", "The allowances could not be read: " + err.Error()
	}
	day := s.loadUsage(ctx, now)
	for _, k := range keys {
		if a, ok := all[k]; ok && allowanceOut(a, day, k, now) {
			day.Extra[k] += minutes
			delete(day.Said, k)
			did = append(did, "time")
		}
	}
	if len(did) > 0 {
		if err := s.saveUsage(ctx, day); err != nil {
			return "", "Today's internet time could not be kept: " + err.Error()
		}
	}
	scheds, err := s.loadSchedules(ctx)
	if err != nil {
		return "", "The schedules could not be read: " + err.Error()
	}
	changed := false
	for _, k := range keys {
		sc, ok := scheds[k]
		if !ok {
			continue
		}
		if in := sc.InForce(now); in.Paused {
			sc.AllowUntil, sc.AllowBy = now.Add(time.Duration(minutes)*time.Minute).Unix(), by
			scheds[k], changed = sc, true
			did = append(did, "schedule")
		}
	}
	if changed {
		if err := s.saveSchedules(ctx, scheds); err != nil {
			return "", "The schedule could not be kept: " + err.Error()
		}
	}
	if len(did) == 0 {
		// Nothing pauses them now: more time today, where they have a limit, for later.
		for _, k := range keys {
			if _, ok := all[k]; ok {
				day.Extra[k] += minutes
				did = append(did, "time")
			}
		}
		if len(did) == 0 {
			return "", errNothingToGive
		}
		s.saveUsage(ctx, day)
	}
	return hoursWords(minutes) + " more", ""
}

// handleNotifyAnswer is the answer from a notification: POST does it; GET asks first.
func (s *Server) handleNotifyAnswer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	t := r.URL.Query().Get("t")
	if r.Method == http.MethodPost {
		if t == "" {
			var req struct {
				T string `json:"t"`
			}
			if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req)
			} else {
				r.ParseForm()
				req.T = r.PostFormValue("t")
			}
			t = req.T
		}
	}
	id, user, answer, ok := s.readAskToken(ctx, t)
	page := func(status int, title, words string) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		fmt.Fprintf(w, `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>%s</title>`+
			`<body style="font:17px/1.5 system-ui,sans-serif;max-width:28rem;margin:3rem auto;padding:0 1rem;color:#1d1d1f">%s</body></html>`,
			html.EscapeString(title), words)
	}
	if _, known := answerMinutes(answer); !ok || !known {
		page(http.StatusBadRequest, "Not an answer", "<h1>That link isn't one panel made.</h1>")
		return
	}
	users, _ := s.cfg.Store.ListUsers(ctx)
	var who *store.User
	for i := range users {
		if users[i].Username == user && !users[i].Disabled {
			who = &users[i]
		}
	}
	if who == nil || !s.answersAsks(ctx, *who) {
		page(http.StatusForbidden, "Not yours to answer", "<h1>This account doesn't answer asks for more time any more.</h1>")
		return
	}
	asks := s.loadAsks(ctx)
	var x *timeAsk
	for i := range asks {
		if asks[i].ID == id {
			x = &asks[i]
		}
	}
	if r.Method != http.MethodPost {
		// A link in an email only asks: mail scanners open links.
		if x == nil || x.State != "open" {
			page(http.StatusOK, "Already answered", "<h1>This ask is no longer open.</h1>")
			return
		}
		verb := "Say no"
		if m, _ := answerMinutes(answer); m > 0 {
			verb = "Give " + hoursWords(m) + " more"
		}
		page(http.StatusOK, verb, fmt.Sprintf(`<h1>%s asks for more internet time</h1><form method="post"><input type="hidden" name="t" value="%s">`+
			`<button style="font:inherit;padding:.7rem 1.2rem;border-radius:.7rem;border:0;background:#0e6f7e;color:#fff">%s</button></form>`,
			html.EscapeString(x.Name), html.EscapeString(t), html.EscapeString(verb)))
		return
	}
	got, problem := s.answerAsk(ctx, id, user, answer, "from a notification")
	// JSON for the app's buttons (1.214.0) as for the page's, with a charset or without.
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		if problem != "" {
			httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": problem})
		} else {
			httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "state": got.State})
		}
		return
	}
	if problem != "" {
		page(http.StatusOK, "Not done", "<h1>"+html.EscapeString(problem)+"</h1>")
		return
	}
	done := map[string]string{"given": got.Name + " has " + hoursWords(got.Minutes) + " more.", "refused": got.Name + " hears no."}[got.State]
	page(http.StatusOK, "Done", "<h1>"+html.EscapeString(done)+"</h1><p>You can close this page.</p>")
}

// --- The kids' reminders ----------------------------------------------

/* remindLeft says "10 minutes left" once a day to a person whose day's
 * time is nearly used up: keys are an allowance's, p: or d:. */
func (s *Server) remindLeft(ctx context.Context, key string, left int) {
	person := s.keyPerson(ctx, key)
	if person == 0 {
		return
	}
	label := s.keyLabel(ctx, key)
	title := strconv.Itoa(left) + " minutes of internet left today"
	if strings.HasPrefix(key, "d:") {
		title = strconv.Itoa(left) + " minutes left today on " + label
	}
	m := notify.Message{Title: title, Body: "Then it's paused until midnight. You can ask for more on the household page.", Priority: 3, Tags: []string{"hourglass_flowing_sand"},
		Label: "Household", Tone: notify.ToneHousehold}
	if base := s.panelURL(ctx); base != "" {
		m.Click = base + "/#household"
	}
	s.notifyWho(ctx, "time", person, m)
	// And to who answers their asks (1.214.0), with More time on the app's.
	name := s.personName(ctx, person)
	m.Title = name + " has " + strconv.Itoa(left) + " minutes of internet left today"
	m.Body = "Then it's paused until midnight."
	if strings.HasPrefix(key, "d:") {
		m.Title = strconv.Itoa(left) + " minutes left today on " + label
		m.Body = "Then " + label + " is paused until midnight."
	}
	m.Category, m.Data = "left", s.ruleData("left", key, person, name)
	s.notifyWho(ctx, "kids", person, m)
}

// personName is a person's name, "" when there is no such person.
func (s *Server) personName(ctx context.Context, person int64) string {
	name, _ := s.scheduleTarget(ctx, person, "")
	return name
}

/* ruleData is what the app acts on for a rule's notification: whose, and
 * the person or device the rule is on, as the household actions take it. */
func (s *Server) ruleData(kind, key string, person int64, name string) map[string]any {
	d := map[string]any{"kind": kind, "name": name}
	if mac, ok := strings.CutPrefix(key, "d:"); ok {
		d["mac"] = mac
		d["owner"] = person
	} else {
		d["person"] = person
	}
	return d
}

// remindBedtime says a schedule pauses in ten minutes.
func (s *Server) remindBedtime(ctx context.Context, key string, at time.Time) {
	person := s.keyPerson(ctx, key)
	if person == 0 {
		return
	}
	title := "Bedtime at " + at.Format("15:04") + ", in 10 minutes"
	if strings.HasPrefix(key, "d:") {
		title = upFirst(s.keyLabel(ctx, key)) + " pauses at " + at.Format("15:04") + ", in 10 minutes"
	}
	m := notify.Message{Title: title, Body: "Save what you're doing.", Priority: 3, Tags: []string{"crescent_moon"},
		Label: "Household", Tone: notify.ToneHousehold}
	if base := s.panelURL(ctx); base != "" {
		m.Click = base + "/#household"
	}
	s.notifyWho(ctx, "time", person, m)
	// And to who answers their asks (1.214.0), with Later on the app's.
	name := s.personName(ctx, person)
	m.Title = "Bedtime for " + name + " at " + at.Format("15:04")
	m.Body = "In 10 minutes."
	if strings.HasPrefix(key, "d:") {
		m.Title = upFirst(s.keyLabel(ctx, key)) + " pauses at " + at.Format("15:04")
	}
	m.Category, m.Data = "bedtime", s.ruleData("bedtime", key, person, name)
	s.notifyWho(ctx, "kids", person, m)
}

// keyPerson is the person a rule's key is about: p:<id>, or the owner of d:<mac>.
func (s *Server) keyPerson(ctx context.Context, key string) int64 {
	if strings.HasPrefix(key, "p:") {
		id, _ := strconv.ParseInt(strings.TrimPrefix(key, "p:"), 10, 64)
		return id
	}
	owners, _ := s.cfg.Store.DeviceOwners(ctx)
	return owners[strings.ToLower(strings.TrimPrefix(key, "d:"))]
}

// asksView is the asks the household page shows: open ones, and today's answers for an hour.
func (s *Server) asksView(ctx context.Context) []timeAsk {
	now := s.now()
	var out []timeAsk
	for _, x := range s.loadAsks(ctx) {
		if x.State == "open" || (x.AnsAt != 0 && now.Sub(time.Unix(x.AnsAt, 0)) < time.Hour) {
			out = append(out, x)
		}
	}
	return out
}

// remindLeftAt is how many minutes before the day's time is up a person is told; bedtimes too.
const remindLeftAt = 10

// warnBook is the bedtimes told of, by key and the time they start.
type warnBook struct {
	mu   sync.Mutex
	told map[string]int64
}

/* remindBedtimes tells a person a schedule of theirs pauses them in ten
 * minutes: once for each start, and not when it is lifted (allowed, a day
 * off) or already in force. */
func (s *Server) remindBedtimes(ctx context.Context, scheds map[string]pausesched.Schedule, now time.Time) {
	b := &s.notifyWarned
	var due []string
	var at []time.Time
	b.mu.Lock()
	if b.told == nil {
		b.told = map[string]int64{}
	}
	for k, sc := range scheds {
		cur := sc.InForce(now)
		if cur.Blocked || cur.Next.IsZero() {
			continue
		}
		until := cur.Next.Sub(now)
		if until <= 0 || until > remindLeftAt*time.Minute {
			continue
		}
		if !sc.InForce(cur.Next).Paused || b.told[k] == cur.Next.Unix() {
			continue
		}
		b.told[k] = cur.Next.Unix()
		due, at = append(due, k), append(at, cur.Next)
	}
	b.mu.Unlock()
	for i, k := range due {
		s.remindBedtime(ctx, k, at[i])
	}
}

// --- The panel app's push (1.214.0) ------------------------------------

// pushPhonesOf is an account's phones that notifications can reach.
func (s *Server) pushPhonesOf(ctx context.Context, username string) []store.PhonePush {
	u, err := s.cfg.Store.GetUserByUsername(ctx, username)
	if err != nil || u.Disabled {
		return nil
	}
	ps, _ := s.cfg.Store.PushPhones(ctx, u.ID)
	return ps
}

/* appPanelID is how the app knows this panel among the ones it is paired
 * with: "p" and the first 16 hex digits of the certificate's SHA-256, its
 * own record's id (the app's src/lib/store.ts recordId). */
func (s *Server) appPanelID() string {
	var hex []byte
	for _, c := range strings.ToLower(s.cfg.CertFingerprint) {
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') {
			hex = append(hex, byte(c))
		}
	}
	if len(hex) > 16 {
		hex = hex[:16]
	}
	return "p" + string(hex)
}

// forApp is a message as the app gets it: which panel it is from, with the rest of its data.
func (s *Server) forApp(m notify.Message) notify.Message {
	d := map[string]any{"panel": s.appPanelID()}
	for k, v := range m.Data {
		d[k] = v
	}
	m.Data = d
	return m
}

/* handlePhonePush is POST /api/phone/push: the app on a paired phone gives
 * the address its notifications go to, or "" to stop them. Only from a
 * phone's own session: the token is that phone's. The account's
 * notifications are switched on for the app with the first one given. */
func (s *Server) handlePhonePush(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	sess := httpx.Session(ctx)
	u := httpx.User(ctx)
	if sess == nil || sess.PhoneID == 0 {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "Only the panel app on a paired phone gives an address for notifications."})
		return
	}
	t := strings.TrimSpace(req.Token)
	if t != "" && !notify.ExpoToken(t) {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "That isn't an address for notifications."})
		return
	}
	if err := s.cfg.Store.SetPhonePush(ctx, sess.PhoneID, t); err != nil {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": "The phone could not be updated: " + err.Error()})
		return
	}
	p := s.notifyPrefsOf(ctx, u.Username)
	if t != "" && !p.App {
		p.App = true
		s.saveNotifyPrefs(ctx, u.Username, p)
	}
	detail := "notifications on"
	if t == "" {
		detail = "notifications off"
	}
	s.audit(ctx, store.AuditEntry{Action: "core.phone.push", Target: strconv.FormatInt(sess.PhoneID, 10), Result: store.ResultOK,
		RemoteAddr: s.clientIP(r), Actor: u.Username, ActorID: &u.ID, Detail: detail})
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "app": p.App})
}
