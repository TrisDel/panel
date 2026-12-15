package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/cards"
	"panel/internal/httpx"
	"panel/internal/modevents"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* What happens, as it happens (1.100.0; design/appliances.md, decisions
 * 40 B and 41-43).
 *
 * Three sources tell this tier that something happened:
 *   - the modules that have events (net, vpn), on a stream this tier
 *     keeps open (package modevents): which of their cards changed, what
 *     the core should look at again (the neighbour table, the leases), and
 *     moments for the Activity card;
 *   - the broker, which alone sees a change's window run out:
 *     core.settled.wait, a long poll;
 *   - this tier's own audit trail: sign-ins and the like.
 *
 * A card said to have changed is asked for now (nudgeHome) rather than at
 * its pace -- only while somebody watches it, as before. A moment is
 * recorded whether or not anybody is watching: the Activity card is kept
 * for seven days.
 */

// eventsState is what the followers share.
type eventsState struct {
	mu        sync.Mutex
	followers map[string]context.CancelFunc
	wantCT    bool
	wantCh    chan struct{} // closed and replaced when wantCT changes

	presenceMu    sync.Mutex // one sweep at a time
	presenceTimer *time.Timer

	// The first look at the network (device_presence.go).
	graceUntil time.Time
	graceCount int
}

func (s *Server) ev() *eventsState {
	s.evOnce.Do(func() {
		s.evS = &eventsState{followers: map[string]context.CancelFunc{}, wantCh: make(chan struct{})}
	})
	return s.evS
}

/* setWantConntrack says whether somebody watches the Connections card: the
 * net module listens to the connection tracker only then. */
func (s *Server) setWantConntrack(on bool) {
	e := s.ev()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.wantCT == on {
		return
	}
	e.wantCT = on
	close(e.wantCh)
	e.wantCh = make(chan struct{})
}

func (s *Server) wantConntrack() (bool, <-chan struct{}) {
	e := s.ev()
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.wantCT, e.wantCh
}

/* FollowEvents keeps a stream open to every enabled module that has one,
 * and follows the broker's settlements, until ctx ends. */
func (s *Server) FollowEvents(ctx context.Context) {
	go s.followSettled(ctx)
	e := s.ev()
	routerWas, routerKnown := false, false
	check := func() {
		/* Router switched: the uplink is another interface, or none, and
		 * mDNS follows (fleet.go). */
		if r, ok := s.cfg.Modules.Get("router"); ok && (!routerKnown || r.Enabled != routerWas) {
			if routerKnown {
				s.fleetNetChanged(ctx)
			}
			routerWas, routerKnown = r.Enabled, true
		}
		want := map[string]bool{}
		for _, m := range s.cfg.Modules.List() {
			if m.Events && m.Enabled && m.Available {
				want[m.ID] = true
			}
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		for id, cancel := range e.followers {
			if !want[id] {
				cancel()
				delete(e.followers, id)
			}
		}
		for id := range want {
			if _, ok := e.followers[id]; !ok {
				fctx, cancel := context.WithCancel(ctx)
				e.followers[id] = cancel
				go s.followModule(fctx, id)
			}
		}
	}
	check()
	// Which modules are on changes rarely; this is a look at a list in
	// memory, not a request to anything.
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			check()
		}
	}
}

// eventsClients: no timeout, since a stream is meant to stay open.
var eventsClients sync.Map // socket -> *http.Client

func eventsClient(sock string) *http.Client {
	if c, ok := eventsClients.Load(sock); ok {
		return c.(*http.Client)
	}
	c, _ := eventsClients.LoadOrStore(sock, &http.Client{Transport: &http.Transport{
		/* The heartbeat is watched once the stream has begun; a module
		 * that takes the connection and never answers is given up on
		 * here. */
		ResponseHeaderTimeout: 10 * time.Second,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}})
	return c.(*http.Client)
}

// followModule keeps one module's stream open, reconnecting as needed.
func (s *Server) followModule(ctx context.Context, id string) {
	epoch, seq := "", int64(0)
	backoff := time.Second
	said := ""
	for ctx.Err() == nil {
		start := time.Now()
		err := s.streamModule(ctx, id, &epoch, &seq)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errWantChanged) || errors.Is(err, errReplay) {
			// Asked for again at once: with what is wanted now, or from
			// the last moment seen, which the module still has.
			continue
		}
		if err != nil && err.Error() != said {
			said = err.Error()
			s.cfg.Logger.Printf("events from %s: %v; reconnecting", id, err)
		}
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

var (
	errWantChanged = errors.New("what is wanted changed")
	// errReplay: moments were missed; ask again from the last one seen.
	errReplay = errors.New("moments were missed")
)

func (s *Server) streamModule(ctx context.Context, id string, epoch *string, seq *int64) error {
	mod, ok := s.cfg.Modules.Get(id)
	if !ok || !mod.Available || !mod.Enabled {
		return errModuleUnavailable
	}
	grant := id + ".access"
	for _, c := range mod.Cards {
		grant = c.Perm
		break
	}
	wantCT, wantCh := false, (<-chan struct{})(nil)
	q := url.Values{}
	if *epoch != "" {
		q.Set("since", *epoch+":"+strconv.FormatInt(*seq, 10))
	}
	if id == "net" {
		wantCT, wantCh = s.wantConntrack()
		if wantCT {
			q.Set("want", "conntrack")
		}
	}
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(sctx, http.MethodGet, "http://module/events?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Panel-User", "activity")
	req.Header.Set("X-Panel-User-Id", "0")
	req.Header.Set("X-Panel-Grants", grant)
	resp, err := eventsClient(mod.Socket).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("answered " + resp.Status)
	}

	lines := make(chan []byte)
	readErr := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			b := append([]byte(nil), sc.Bytes()...)
			select {
			case lines <- b:
			case <-sctx.Done():
				return
			}
		}
		readErr <- sc.Err()
	}()
	/* The first moment of a connection is taken as it comes: a replay
	 * begins with the oldest the module still has, which may be after the
	 * last one seen if more than it keeps went by. After it, a gap is a
	 * moment missed. */
	firstMoment := true
	// A heartbeat comes every fifteen seconds; silence for three is a
	// stream that has died without closing.
	quiet := time.NewTimer(45 * time.Second)
	defer quiet.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-wantCh:
			return errWantChanged
		case err := <-readErr:
			if err == nil {
				err = errors.New("the stream ended")
			}
			return err
		case <-quiet.C:
			return errors.New("no heartbeat")
		case b := <-lines:
			quiet.Reset(45 * time.Second)
			var ev modevents.Event
			if json.Unmarshal(b, &ev) != nil {
				continue
			}
			if !s.handleModuleEvent(ctx, id, mod.Cards, ev, epoch, seq, &firstMoment) {
				return errReplay
			}
		}
	}
}

/* handleModuleEvent acts on one line of a module's stream. It says false
 * when moments were missed -- the module dropped some for a slow reader,
 * or one is out of sequence -- and the stream should be asked for again
 * from the last one seen. */
func (s *Server) handleModuleEvent(ctx context.Context, id string, decls []cards.Decl, ev modevents.Event, epoch *string, seq *int64, first *bool) bool {
	if ev.Epoch != "" && ev.Epoch != *epoch {
		// Another run of the module: its numbering starts again.
		*epoch, *seq = ev.Epoch, 0
	}
	if ev.Moment != nil {
		if !*first && ev.Seq > *seq+1 {
			return false
		}
		*first = false
	}
	if ev.Resync {
		keys := []string{"core/clients", "core/busiest"}
		for _, d := range decls {
			keys = append(keys, id+"/"+d.ID)
		}
		s.nudgeHome(keys...)
		s.presenceSoon(ctx)
	}
	if len(ev.Cards) > 0 {
		keys := make([]string, 0, len(ev.Cards))
		for _, c := range ev.Cards {
			keys = append(keys, id+"/"+c)
			// A link, an address or a route: the fleet looks again too.
			if id == "net" && c == "internet" {
				s.fleetNetChanged(ctx)
			}
		}
		s.nudgeHome(keys...)
	}
	for _, t := range ev.Topics {
		if id == "net" && (t == "neighbours" || t == "leases") {
			s.nudgeHome("core/clients", "core/busiest")
			s.presenceSoon(ctx)
		}
	}
	if ev.Moment != nil && ev.Seq > 0 {
		m := ev.Moment
		s.addMoment(ctx, store.Moment{
			TS: time.UnixMilli(m.At), Source: id, Kind: m.Kind, Level: m.Level,
			Text: m.Text, Detail: m.Detail,
			Dedupe: id + ":" + *epoch + ":" + strconv.FormatInt(ev.Seq, 10),
		})
		if ev.Seq > *seq {
			*seq = ev.Seq
		}
	}
	// Dropped for a slow reader: what was dropped may include moments.
	return !ev.Resync
}

// addMoment records a moment and, if it was new, puts it on Home.
func (s *Server) addMoment(ctx context.Context, m store.Moment) {
	/* A moment older than the card keeps is not recorded: a module's or
	 * the broker's newest few are offered again from the start after
	 * this tier restarts, and one already pruned would come back. */
	if !m.TS.IsZero() && time.Since(m.TS) > store.ActivityRetention {
		return
	}
	switch m.Level {
	case cards.LevelGood, cards.LevelWarn, cards.LevelBad:
	default:
		m.Level = cards.LevelGood
	}
	if len(m.Text) > 200 {
		m.Text = m.Text[:200]
	}
	if len(m.Detail) > 300 {
		m.Detail = m.Detail[:300]
	}
	added, err := s.cfg.Store.AddMoment(context.WithoutCancel(ctx), m)
	if err != nil {
		s.cfg.Logger.Printf("activity: %v", err)
		return
	}
	if added {
		s.nudgeHome("core/activity")
		// Said on a phone too, if it's news (notify.go): not a replay from long ago.
		if m.TS.IsZero() || time.Since(m.TS) < 10*time.Minute {
			go s.notifyMoment(context.WithoutCancel(ctx), m)
		}
	}
}

/* presenceSoon sweeps the neighbour table a moment from now: the kernel
 * said a device came or went, and a burst of that is one sweep. */
func (s *Server) presenceSoon(ctx context.Context) {
	e := s.ev()
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.presenceTimer != nil {
		return
	}
	e.presenceTimer = time.AfterFunc(time.Second, func() {
		e.mu.Lock()
		e.presenceTimer = nil
		e.mu.Unlock()
		if ctx.Err() == nil {
			s.sampleDevicePresence(ctx)
		}
	})
}

/* followSettled waits on the broker for changes applied, kept or undone:
 * a window running out is seen nowhere else. */
func (s *Server) followSettled(ctx context.Context) {
	if s.cfg.Broker == nil {
		return
	}
	epoch, after := "", int64(0)
	actor := proto.Actor{User: "activity"}
	said := ""
	for ctx.Err() == nil {
		var got struct {
			Epoch string `json:"epoch"`
			Seq   int64  `json:"seq"`
			Items []struct {
				Seq     int64     `json:"seq"`
				At      time.Time `json:"at"`
				Subject string    `json:"subject"`
				Scope   string    `json:"scope"`
				Outcome string    `json:"outcome"`
				Reason  string    `json:"reason"`
				Actor   string    `json:"actor"`
				Note    string    `json:"note"`
				Failed  bool      `json:"failed"`
				Changes []string  `json:"changes"`
			} `json:"items"`
		}
		cctx, cancel := context.WithTimeout(ctx, 28*time.Second)
		err := s.cfg.Broker.Call(cctx, "core.settled.wait",
			map[string]any{"epoch": epoch, "after": after, "wait_ms": 20000}, actor, &got)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if err.Error() != said {
				said = err.Error()
				s.cfg.Logger.Printf("settlements from the broker: %v; asking again", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
			continue
		}
		said = ""
		epoch, after = got.Epoch, got.Seq
		var names map[string]string // the devices' names, asked once a batch, when needed
		named := func(t string) string {
			if !macInText.MatchString(t) {
				return t
			}
			if names == nil {
				names = s.deviceLabels(ctx)
			}
			return nameMACs(t, names)
		}
		for _, it := range got.Items {
			level, text := settlementLine(it.Subject, it.Scope, it.Outcome, it.Reason, it.Failed)
			detail := named(it.Note)
			if who := actorWords(it.Actor); who != "" {
				if detail != "" {
					detail += " · "
				}
				detail += who
			}
			var lines []string
			for _, l := range it.Changes {
				lines = append(lines, named(l))
			}
			link := ""
			switch it.Subject {
			case "os":
				link = "maint" // Debian's updates, and the restart they may ask for
			case "apps":
				link = "m/apps" // an app restarted for the machine's name servers (1.137.0)
			}
			s.addMoment(ctx, store.Moment{TS: it.At, Source: "broker", Kind: "change", Level: level, Link: link,
				Text: text, Detail: detail, Lines: lines, Dedupe: "broker:" + got.Epoch + ":" + strconv.FormatInt(it.Seq, 10)})
		}
	}
}

// macInText is a hardware address anywhere in a line.
var macInText = regexp.MustCompile(`\b[0-9a-f]{2}(?::[0-9a-f]{2}){5}\b`)

/* nameMACs puts a device's name beside its hardware address, wherever one
 * is in s (1.199.6): "the internet paused for Sam’s iPad
 * (aa:bb:cc:dd:ee:ff)". An address with no name stays as it is. */
func nameMACs(s string, names map[string]string) string {
	return macInText.ReplaceAllStringFunc(s, func(mac string) string {
		if n := names[mac]; n != "" {
			return n + " (" + mac + ")"
		}
		return mac
	})
}

/* actorWords is who a change was for (1.199.6): "by robin"; one the
 * panel made by itself, for something somebody did, "by robin" too --
 * the broker says "panel, for robin" -- and one nobody asked for, "by
 * panel, by itself". */
func actorWords(actor string) string {
	switch {
	case actor == "" || actor == "-":
		return ""
	case actor == "panel":
		return "by panel, by itself"
	case strings.HasPrefix(actor, "panel, for "):
		return "by " + strings.TrimPrefix(actor, "panel, for ")
	}
	return "by " + actor
}

// settledSubjects names what each commit manager looks after.
var settledSubjects = map[string]string{
	"fw":         "Firewall rules",
	"dhcp":       "DNS & DHCP settings",
	"wg":         "VPN settings",
	"interfaces": "Network settings",
	"os":         "Debian's updates",
	"ap":         "Access point Wi-Fi",
}

/* settlementLine is the Activity card's line for what became of a change.
 * A window running out is a warning -- somebody's change was undone
 * without their saying so; everything else is ordinary. */
func settlementLine(subject, scope, outcome, reason string, failed bool) (level, text string) {
	/* Debian's nightly updates (1.129.0): what they installed, or why
	 * they could not. reason is the run's summary or its problem. */
	if subject == "os" {
		if outcome == "failed" {
			return cards.LevelWarn, "Debian's updates could not be installed: " + reason
		}
		if strings.Contains(reason, "a restart is needed") {
			return cards.LevelWarn, "Debian's updates: " + reason
		}
		return cards.LevelGood, "Debian's updates: " + reason
	}
	/* An app the panel restarted (1.137.0): for the machine's name
	 * servers; reason is the whole line. */
	if subject == "apps" {
		return cards.LevelGood, reason
	}
	what := settledSubjects[subject]
	if what == "" {
		what = "Settings (" + subject + ")"
	}
	if subject == "interfaces" && scope != "" && !strings.ContainsAny(scope, " :") {
		what = "Network settings for " + scope
	}
	switch outcome {
	case "applied":
		return cards.LevelGood, what + " changed"
	case "kept":
		return cards.LevelGood, what + " changed and kept"
	case "undone":
		if failed {
			return cards.LevelBad, what + ": the change could not be undone"
		}
		switch {
		case strings.HasPrefix(reason, "not confirmed"):
			return cards.LevelWarn, what + " put back: the change was " + reason
		case strings.HasPrefix(reason, "asked for by "):
			return cards.LevelGood, what + " put back, " + reason
		case reason != "":
			return cards.LevelWarn, what + " put back: " + reason
		}
		return cards.LevelGood, what + " put back"
	}
	return cards.LevelGood, what + ": " + outcome
}

/* auditMoment is the Activity card's line for an audit record, if it has
 * one: sign-ins, a module switched on or off, the panel upgraded or
 * rolled back, a backup restored. Everything else is on Recent changes. */
func auditMoment(e store.AuditEntry) (store.Moment, bool) {
	m := store.Moment{TS: e.TS, Source: "core", Level: cards.LevelGood}
	if e.ID > 0 {
		m.Link = "audit/" + strconv.FormatInt(e.ID, 10)
	}
	from := ""
	if e.RemoteAddr != "" {
		from = "from " + e.RemoteAddr
	}
	ok := e.Result == store.ResultOK
	switch e.Action {
	case "core.session.login":
		m.Kind, m.Detail = "signin", from
		switch e.Result {
		case store.ResultOK:
			m.Text = e.Actor + " signed in"
			/* A phone's session, made from its token whenever the app
			 * needs one (1.130.4, the operator's answer): said by the
			 * phone's name, not as somebody signing in. */
			if name, ok := strings.CutPrefix(e.Detail, "phone: "); ok {
				m.Text = e.Actor + "\u2019s " + name + " connected"
			}
		case store.ResultDenied:
			/* Not the first step of a sign-in with a second factor (the
			 * form asks for the code after the password is right), and
			 * not every request of somebody already turned away. */
			if e.Detail == "second factor not supplied" || e.Detail == "rate limited" || e.Detail == "phone: rate limited" {
				return m, false
			}
			m.Level, m.Text = cards.LevelWarn, "A sign-in as "+e.Actor+" was refused"
			// A token nobody holds has no account to name (1.130.4).
			if e.Detail == "phone: not paired" {
				m.Text = "A phone that is not paired tried to connect"
			}
			/* One line per address per ten minutes: somebody trying
			 * passwords must not push everything else off the card. */
			ts := e.TS
			if ts.IsZero() {
				ts = time.Now()
			}
			m.Dedupe = "signin-refused:" + e.RemoteAddr + ":" + strconv.FormatInt(ts.Unix()/600, 10)
		default:
			return m, false
		}
		return m, true
	/* Phones paired and revoked (1.130.4), as the Panels page lists them. */
	case "core.phone.pair":
		if !ok {
			return m, false
		}
		m.Kind, m.Detail = "signin", from
		m.Text = e.Actor + " paired " + strings.TrimPrefix(e.Detail, "paired ")
		return m, true
	case "core.phone.revoke":
		if !ok {
			return m, false
		}
		m.Kind, m.Detail = "change", from
		name := strings.TrimPrefix(e.Detail, "revoked ")
		if e.Target == e.Actor || e.Target == "" {
			m.Text = e.Actor + " revoked " + name
		} else {
			m.Text = e.Actor + " revoked " + e.Target + "\u2019s phone " + name
		}
		return m, true
	case "core.module.enable", "core.module.disable":
		if !ok {
			return m, false
		}
		verb := "switched on"
		if e.Action == "core.module.disable" {
			verb = "switched off"
		}
		m.Kind, m.Text, m.Detail = "change", moduleWord(e.Target)+" "+verb, "by "+e.Actor
		return m, true
	case "core.upgrade.apply", "core.upgrade.rollback", "core.upgrade.revert":
		if !ok {
			return m, false
		}
		m.Kind, m.Detail = "change", "by "+e.Actor
		m.Text = "The panel was upgraded"
		if e.Action != "core.upgrade.apply" {
			m.Text = "The panel was rolled back to the previous version"
		}
		if e.Target != "" {
			m.Text += " (" + e.Target + ")"
		}
		return m, true
	case "core.backup.restore.confirm":
		if !ok {
			return m, false
		}
		m.Kind, m.Text, m.Detail = "change", "A backup was restored", "by "+e.Actor
		return m, true
	}
	return m, false
}

func moduleWord(id string) string {
	if id == "" {
		return "A module"
	}
	return strings.ToUpper(id[:1]) + id[1:]
}

/* activityCardRows is how many moments Home's Activity card shows: five
 * (1.108.1, the operator's choice; decision 43 had eight, on two lines
 * each, and the card outgrew Home). The rest are on the Activity page,
 * which the card opens. */
const activityCardRows = 5

/* momentLink is the page a moment opens (1.120.0; the operator's answer
 * of 2 October: each line opens what it is about). Its own when it has one
 * -- an audit entry -- else by what it is: a panel the Panels page, a device
 * the Network page, a module's the module's page; and what has no page of
 * its own (the broker's changes kept or put back, an account version
 * dropped) the line itself, on the Activity page's Recent tab. */
func momentLink(m store.Moment) string {
	if m.Link != "" {
		return m.Link
	}
	switch m.Kind {
	case "fleet":
		return "panels"
	case "device":
		return "m/net"
	case "signin":
		return "audit"
	}
	if m.Source != "" && m.Source != "core" && m.Source != "broker" && modreg.ValidID(m.Source) {
		return "m/" + m.Source
	}
	return "recent/" + strconv.FormatInt(m.ID, 10)
}

/* activityCard is the newest moments. */
func (s *Server) activityCard(ctx context.Context) cards.Card {
	c := cards.Card{Type: cards.TypeList, Level: cards.LevelGood, List: &cards.List{Rows: []cards.Row{}}}
	ms, err := s.cfg.Store.ListMoments(ctx, activityCardRows)
	if err != nil {
		c.List.Empty = "The activity could not be read."
		return c
	}
	if len(ms) == 0 {
		c.List.Empty = "Nothing has happened yet."
	}
	for _, m := range ms {
		row := cards.Row{Name: m.Text, Detail: m.Detail, When: m.TS.UTC().Format(time.RFC3339), Link: momentLink(m)}
		if m.Level == cards.LevelWarn || m.Level == cards.LevelBad {
			row.Level = m.Level
		}
		c.List.Rows = append(c.List.Rows, row)
	}
	return c
}

/* handleActivity is a page of moments, newest first, each with the page it
 * opens: the Activity page's Recent tab (1.120.0). before is a moment's id;
 * more says whether asking again would return anything. */
func (s *Server) handleActivity(w http.ResponseWriter, r *http.Request) {
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	ms, err := s.cfg.Store.ListMomentsBefore(r.Context(), before, limit+1)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "Could not read the activity.")
		return
	}
	more := len(ms) > limit
	if more {
		ms = ms[:limit]
	}
	out := make([]store.Moment, 0, len(ms))
	for _, m := range ms {
		m.Link = momentLink(m)
		out = append(out, m)
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"moments": out, "more": more})
}
