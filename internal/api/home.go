package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"panel/internal/cards"
	"panel/internal/events"
	"panel/internal/homecards"
	"panel/internal/httpx"
	"panel/internal/store"
)

/* Home's cards, live (1.99.0; design/appliances.md, decisions 36-40).
 *
 * # WHAT THIS IS
 *
 * The modules declare their cards in their manifests and answer GET /cards
 * with each card's content in its type's shape (package cards). The core
 * has three of its own -- Clients, Busiest devices, Recent changes -- whose
 * data is the core's to join. This tier asks for them, keeps the last of
 * each, and pushes a card to the page only when it changed.
 *
 * # ONLY WHILE A HOME IS OPEN (decision 40, A and D)
 *
 * The page's shell subscribes every page to every channel it may read, so
 * "somebody has a tab open" says nothing about Home. So the cards travel
 * on channels of their own, home.cards.<permission>, which the shell does
 * not join and Home opens itself -- and closes when it is left or its tab
 * goes to the background. No listener, no work: the modules are not asked
 * anything while nobody is looking.
 *
 * # AT EACH CARD'S OWN PACE
 *
 * A card's manifest says how often (`every`): the traffic chart twice a
 * second, the device list every two, the VPN every fifteen. The loop wakes
 * four times a second and asks each module, once, for whichever of its
 * cards are due.
 *
 * # ONE CHANNEL PER PERMISSION
 *
 * A card goes only to accounts that could open its module's page. The hub
 * checks a channel's permission when somebody subscribes, so cards are
 * grouped by the permission they need and each group has its channel,
 * registered the first time a card needs it.
 */

// homeCardPrefix names the channels cards travel on.
const homeCardPrefix = "home.cards."

// coreDecls are the core's own cards.
var coreDecls = []cards.Decl{
	{ID: "clients", Type: cards.TypeGauge, Title: "Clients", Link: "m/net", Default: true, Every: 2,
		When: "router", Perm: "net.access"},
	{ID: "busiest", Type: cards.TypeList, Title: "Busiest devices", Link: "m/net", Default: true, Every: 2,
		Wide: true, When: "router", Perm: "net.access", Private: true},
	/* Every minute as a floor: an audit record written asks for it at
	 * once (1.100.0). */
	{ID: "changes", Type: cards.TypeList, Title: "Recent changes", Link: "audit", Default: true, Every: 60,
		Wide: true, Perm: "core.audit.read"},
	/* What happened, as it happens (1.100.0; decisions 41-43). Asked for
	 * when a moment is recorded; the minute is for "3 minutes ago". Read
	 * with the audit permission: it names who signed in and from where. */
	{ID: "activity", Type: cards.TypeList, Title: "Activity", Link: "recent", Default: true, Every: 60,
		Wide: true, Perm: "core.activity.read"}, // its own since 1.171.0 (decision 304)
	/* The closer look (1.144.0, health.go; decision 212): every check
	 * with its figures, the problems first, for who may read the
	 * machine's state; the household page says the same in plain words. */
	{ID: "health", Type: cards.TypeList, Title: "Health", Link: "household", Default: true, Every: 30,
		Perm: "sys.access"},
	/* What other panels ask of this one (1.180.0, fleet_requests.go): said
	 * under Worth a look while one waits, for who may answer it. */
	{ID: "requests", Type: cards.TypeList, Title: "Requests from other panels", Link: "panels", Default: true, Every: 60,
		Perm: "core.fleet.pair"},
	/* New devices to sort (1.199.0, device_places.go; decisions 401-405):
	 * under Worth a look while one is new, for who may sort them. */
	{ID: "newdevices", Type: cards.TypeList, Title: "New devices", Link: "m/net", Default: true, Every: 60,
		When: "router", Perm: "core.user.write"},
	/* The backups this NAS keeps for other panels (1.185.0, decision 374):
	 * for the Fleet page's look at it, and Home if somebody adds it. */
	{ID: "kept", Type: cards.TypeStatus, Title: "Backups of other panels", Link: "m/nas", Every: 300,
		When: "nas", Perm: "nas.manage"},
}

// homeEntry is one card on offer: whose it is, and its declaration.
type homeEntry struct {
	Key    string `json:"key"` // "net/traffic"
	Module string `json:"module"`
	// Panel names the paired panel a card is from (1.102.0, peerhome.go).
	Panel string `json:"panel,omitempty"`
	cards.Decl
}

type homeState struct {
	mu       sync.Mutex
	last     map[string][]byte    // key -> the card as last sent
	at       map[string]time.Time // key -> when it was last asked for
	fails    map[string]int       // key -> failures in a row
	inflight map[string]bool      // group -> being asked now
	busy     homecards.Busy

	chmu  sync.Mutex
	chans map[string]bool // channels registered
}

func (s *Server) home() *homeState {
	s.homeOnce.Do(func() {
		s.homeS = &homeState{last: map[string][]byte{}, at: map[string]time.Time{},
			fails: map[string]int{}, inflight: map[string]bool{}, chans: map[string]bool{}}
	})
	return s.homeS
}

/* homeOrder is where Home puts the cards it starts with (decision 38):
 * today's front page, card for card. A card this list does not name --
 * a module added later -- goes after them, in the order it is declared. */
var homeOrder = []string{"core/health", "net/traffic", "core/activity", "core/clients", "core/busiest", "core/newdevices", "core/requests", "net/connections",
	"dns/dns", "vpn/vpn", "sys/status", "core/changes"}

/* homeCatalog is every card on offer now: the enabled modules' and the
 * core's, less those whose `when` module is off (the router's cards on a
 * device that is not one), in Home's order. */
func (s *Server) homeCatalog() []homeEntry {
	on := map[string]bool{}
	var out []homeEntry
	mods := s.cfg.Modules.List()
	for _, m := range mods {
		on[m.ID] = m.Enabled
	}
	offered := func(d cards.Decl) bool {
		if d.When == "" {
			return true
		}
		enabled, known := on[d.When]
		/* No such module in this build means an older layout, where the
		 * router's cards were always there. */
		return !known || enabled
	}
	for _, m := range mods {
		if !m.Enabled {
			continue
		}
		for _, d := range m.Cards {
			if offered(d) && (d.App == "" || slices.Contains(m.Apps, d.App)) {
				out = append(out, homeEntry{Key: m.ID + "/" + d.ID, Module: m.ID, Decl: d})
			}
		}
	}
	for _, d := range coreDecls {
		/* The backups kept for other panels (1.185.0) only on a NAS: an
		 * older layout without one has no NAS, unlike its router cards. */
		if offered(d) && (d.ID != "kept" || on["nas"]) {
			out = append(out, homeEntry{Key: "core/" + d.ID, Module: "core", Decl: d})
		}
	}
	rank := func(k string) int {
		for i, o := range homeOrder {
			if o == k {
				return i
			}
		}
		return len(homeOrder)
	}
	sort.SliceStable(out, func(i, j int) bool { return rank(out[i].Key) < rank(out[j].Key) })
	return out
}

func homeChannel(perm string) string { return homeCardPrefix + perm }

// ensureChannel registers a card channel the first time it is needed.
func (s *Server) ensureChannel(h *homeState, perm string) string {
	name := homeChannel(perm)
	h.chmu.Lock()
	defer h.chmu.Unlock()
	if !h.chans[name] {
		err := s.cfg.Hub.Register(events.Channel{
			Name: name, Perm: perm, Delivery: events.Lossy, Replay: 0,
			Desc: "Home's cards that need " + perm + ", pushed as they change while a Home is open.",
		})
		if err == nil || errors.Is(err, events.ErrDuplicate) {
			h.chans[name] = true
		}
	}
	return name
}

/* homeGroup is what is asked for in one request. Each card on its own, so
 * a slow one -- the Internet card waits on a TCP handshake -- holds up
 * nothing else; except the core's Clients and Busiest devices, which are
 * the same reading of the net module's /clients and are asked together. */
func homeGroup(e homeEntry) string {
	if e.Module == "core" && (e.ID == "clients" || e.ID == "busiest") {
		return "core/devices"
	}
	return e.Key
}

/* dispatch asks for the given cards, a group at a time, each group unless
 * it is still being asked from last time; done is closed when all of them
 * have answered or given up. */
func (s *Server) dispatch(ctx context.Context, h *homeState, due []homeEntry) (done chan struct{}) {
	groups := map[string][]homeEntry{}
	now := time.Now()
	h.mu.Lock()
	for _, e := range due {
		g := homeGroup(e)
		if h.inflight[g] && groups[g] == nil {
			continue
		}
		h.inflight[g] = true
		groups[g] = append(groups[g], e)
		/* Asked for now, whoever asked: the loop does not ask again on its
		 * next tick for what the snapshot just fetched. */
		h.at[e.Key] = now
	}
	h.mu.Unlock()
	var wg sync.WaitGroup
	for g, entries := range groups {
		wg.Add(1)
		go func(g string, entries []homeEntry) {
			defer wg.Done()
			s.fetchGroup(ctx, h, entries)
			h.mu.Lock()
			delete(h.inflight, g)
			h.mu.Unlock()
		}(g, entries)
	}
	done = make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	return done
}

/* nudgeHome asks for cards now rather than at their pace: something said
 * they changed (1.100.0; decision 40 B). A card being asked for already
 * is asked again once that answer is in, since the answer may predate
 * what was said. */
func (s *Server) nudgeHome(keys ...string) {
	h := s.home()
	h.mu.Lock()
	for _, k := range keys {
		h.at[k] = time.Time{}
	}
	h.mu.Unlock()
	select {
	case s.homeWakeCh() <- struct{}{}:
	default:
	}
}

func (s *Server) homeWakeCh() chan struct{} {
	s.homeWakeOnce.Do(func() { s.homeWake = make(chan struct{}, 1) })
	return s.homeWake
}

// PublishHome runs the cards loop until ctx ends.
func (s *Server) PublishHome(ctx context.Context) {
	h := s.home()
	for _, e := range s.homeCatalog() {
		s.ensureChannel(h, e.Perm)
	}
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.homeWakeCh():
		}
		// Other panels' cards, while a Home that may see them is open.
		s.peerTick(ctx)
		cat := s.homeCatalog()
		watching := map[string]bool{}
		wantCT := false
		for _, e := range cat {
			name := s.ensureChannel(h, e.Perm)
			if s.cfg.Hub.Listeners(name) > 0 {
				watching[e.Perm] = true
			}
		}
		for _, e := range cat {
			if e.Key == "net/connections" && watching[e.Perm] {
				wantCT = true
			}
		}
		/* The kernel's word on every connection only while somebody
		 * watches the Connections card (activity.go). */
		s.setWantConntrack(wantCT)
		now := time.Now()
		var due []homeEntry
		h.mu.Lock()
		for _, e := range cat {
			if !watching[e.Perm] {
				/* Nobody is watching this card: it is not asked for, and
				 * what it last showed is forgotten -- so the next Home to
				 * show it asks afresh rather than being handed a reading
				 * from hours ago as current, and one failure then is not
				 * counted as the second of a run. Card by card, not only
				 * when nobody at all is watching: another account's Home
				 * open all day keeps nothing of this one's fresh. */
				delete(h.last, e.Key)
				delete(h.at, e.Key)
				delete(h.fails, e.Key)
				continue
			}
			if h.inflight[homeGroup(e)] {
				continue
			}
			if now.Sub(h.at[e.Key]) >= time.Duration(e.Every*float64(time.Second))-50*time.Millisecond {
				due = append(due, e)
			}
		}
		h.mu.Unlock()
		if len(due) > 0 {
			s.dispatch(ctx, h, due)
		}
	}
}

/* fetchGroup asks for one group's cards, keeps them, and pushes those that
 * changed. A card that does not come -- the module did not answer, or
 * answered with a card that is not the shape it says -- is not left
 * showing its last reading as if it were current: it is marked not
 * reporting (homecards.NotReporting), and from the second failure in a row
 * the status line hears of it. */
func (s *Server) fetchGroup(ctx context.Context, h *homeState, entries []homeEntry) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	mod := entries[0].Module
	got := s.askCards(ctx, entries)
	changed := map[string]map[string]json.RawMessage{} // perm -> key -> card
	h.mu.Lock()
	for _, e := range entries {
		c, ok := got[e.ID]
		if ok && c.Type == e.Type && c.Validate() == nil {
			// The core counts its own, in coreCards.
			if mod != "core" {
				h.fails[e.Key] = 0
			}
		} else {
			h.fails[e.Key]++
			var last *cards.Card
			if b, had := h.last[e.Key]; had {
				var l cards.Card
				if json.Unmarshal(b, &l) == nil {
					last = &l
				}
			}
			if c, ok = homecards.NotReporting(e.Type, e.Title+" is not reporting", last, h.fails[e.Key]); !ok {
				continue
			}
		}
		b, err := json.Marshal(c)
		if err != nil || bytes.Equal(h.last[e.Key], b) {
			continue
		}
		h.last[e.Key] = b
		if changed[e.Perm] == nil {
			changed[e.Perm] = map[string]json.RawMessage{}
		}
		changed[e.Perm][e.Key] = b
	}
	h.mu.Unlock()
	for perm, m := range changed {
		if err := s.cfg.Hub.Publish(homeChannel(perm), "cards", map[string]any{"cards": m}); err != nil {
			s.cfg.Logger.Printf("home cards publish: %v", err)
		}
	}
}

// askCards asks for one group's cards (homeGroup): the module's, or the
// core's own. What did not come is missing from the answer.
func (s *Server) askCards(ctx context.Context, entries []homeEntry) map[string]cards.Card {
	mod := entries[0].Module
	if mod == "core" {
		return s.coreCards(ctx, entries)
	}
	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		ids = append(ids, e.ID)
	}
	var reply cards.Reply
	if err := s.moduleGetAs(ctx, mod, "/cards?ids="+strings.Join(ids, ","), entries[0].Perm, &reply); err != nil {
		return nil
	}
	return reply.Cards
}

// coreCards makes the core's own cards.
func (s *Server) coreCards(ctx context.Context, want []homeEntry) map[string]cards.Card {
	h := s.home()
	out := map[string]cards.Card{}
	need := map[string]bool{}
	for _, e := range want {
		need[e.ID] = true
	}
	if need["clients"] || need["busiest"] {
		var present []homecards.Client
		var reply struct {
			Clients     *[]homecards.Client `json:"clients"`
			Unavailable string              `json:"unavailable"`
		}
		reply.Clients = &present
		err := s.moduleGetAs(ctx, "net", "/clients", "net.access", &reply)
		/* The module answers "unavailable" with a 200 when it cannot read
		 * the neighbour table: that is a failure, not an empty network. */
		if err == nil && reply.Unavailable != "" {
			err = errors.New(reply.Unavailable)
		}
		/* The record counted, not read whole (1.189.0): only the devices
		 * online now are looked up. */
		now := time.Now()
		counts := homecards.SeenCounts{LastOf: map[string]time.Time{}}
		if err == nil && need["clients"] {
			macs := make([]string, 0, len(present))
			for _, c := range present {
				if c.MAC != "" {
					macs = append(macs, c.MAC)
				}
			}
			if r, w, j, last, derr := s.cfg.Store.DevicesSeenCounts(ctx, macs, now.Add(-7*24*time.Hour), now.Add(-time.Hour)); derr == nil {
				counts = homecards.SeenCounts{Recorded: r, Week: w, Joined: j, LastOf: last}
			}
		}
		h.mu.Lock()
		stale := func(id, typ string) cards.Card {
			key := "core/" + id
			h.fails[key]++
			var last *cards.Card
			if b, had := h.last[key]; had {
				var l cards.Card
				if json.Unmarshal(b, &l) == nil {
					last = &l
				}
			}
			c, _ := homecards.NotReporting(typ, "cannot read the network", last, h.fails[key])
			return c
		}
		if err != nil {
			if need["clients"] {
				out["clients"] = stale("clients", cards.TypeGauge)
			}
			if need["busiest"] {
				out["busiest"] = stale("busiest", cards.TypeList)
			}
		}
		if err == nil {
			h.fails["core/clients"], h.fails["core/busiest"] = 0, 0
		}
		h.mu.Unlock()
		if err == nil {
			if need["clients"] {
				out["clients"] = homecards.ClientsCounted(present, counts, now)
			}
			if need["busiest"] {
				rows := h.busy.Rows(present, float64(time.Now().UnixNano())/1e9)
				out["busiest"] = homecards.Busiest(present, rows)
			}
		}
	}
	if need["changes"] {
		out["changes"] = s.changesCard(ctx)
	}
	if need["health"] {
		out["health"] = healthCard(s.healthNow())
	}
	if need["activity"] {
		out["activity"] = s.activityCard(ctx)
	}
	if need["newdevices"] {
		out["newdevices"] = s.newDevicesCard(ctx)
	}
	if need["requests"] {
		out["requests"] = s.requestsCard(ctx)
	}
	if need["kept"] {
		out["kept"] = keptCard(s.keptBackups(ctx, actorFor("panel")))
	}
	return out
}

/* changesCard is what happened lately, in language rather than in verbs:
 * the three newest entries of the trail. */
func (s *Server) changesCard(ctx context.Context) cards.Card {
	c := cards.Card{Type: cards.TypeList, Level: cards.LevelGood, List: &cards.List{Rows: []cards.Row{}}}
	entries, err := s.cfg.Store.ListAudit(ctx, store.AuditQuery{Limit: 3})
	if err != nil {
		c.List.Empty = "The trail could not be read."
		return c
	}
	if len(entries) == 0 {
		c.List.Empty = "Nothing recorded yet."
	}
	for _, e := range entries {
		who := e.Actor
		if who == "" {
			who = "system"
		}
		if e.Detail != "" {
			who += " · " + e.Detail
		}
		row := cards.Row{Name: readableAction(e), Detail: who, When: e.TS.UTC().Format(time.RFC3339)}
		if e.Result != "" && e.Result != "ok" {
			row.Cols = []cards.Col{{Text: e.Result, Class: "bad"}}
		}
		c.List.Rows = append(c.List.Rows, row)
	}
	return c
}

/* readableAction is a verb for somebody passing the front page. A verb
 * with no entry shows as itself: a wrong plain-English label is worse than
 * a precise obscure one. */
var readableActions = map[string]string{
	"core.session.login":   "Signed in",
	"core.session.logout":  "Signed out",
	"core.session.expired": "Session expired",
	"core.user.create":     "Account created",
	"core.user.update":     "Account changed",
	"core.user.delete":     "Account removed",
	"core.user.password":   "Password changed",
	"core.role.grant":      "Permission granted",
	"core.role.revoke":     "Permission revoked",
	"core.broker.ping":     "Broker reached",
}

func readableAction(e store.AuditEntry) string {
	name := readableActions[e.Action]
	if name == "" {
		name = e.Action
	}
	if e.Target != "" && e.Target != e.Action {
		name += " · " + e.Target
	}
	return name
}

/* handleHome is GET /api/home: the cards on offer to this account, and the
 * newest of each -- asked for now if nobody has been watching. The page
 * draws this, then follows the channels for what changes. */
func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	grants := httpx.Grants(r.Context())
	h := s.home()
	var mine []homeEntry
	for _, e := range s.homeCatalog() {
		if grants.Can(e.Perm) {
			mine = append(mine, e)
		}
	}
	/* What nobody has asked for lately is asked for now -- for a second at
	 * most: a card slower than that arrives on the stream, or in the
	 * snapshot the page asks for again once its stream is open. */
	cardsNow := s.homeSnapshot(r.Context(), mine)
	chans := map[string]bool{}
	for _, e := range mine {
		chans[s.ensureChannel(h, e.Perm)] = true
	}
	// The paired panels', for an account that may see them (4c).
	if grants.Can(peerPerm) {
		pcat, pcards := s.peerCatalog(r.Context())
		if len(pcat) > 0 {
			mine = append(mine, pcat...)
			for k, b := range pcards {
				cardsNow[k] = b
			}
			chans[s.ensureChannel(h, peerPerm)] = true
		}
	}
	names := make([]string, 0, len(chans))
	for n := range chans {
		names = append(names, n)
	}
	sort.Strings(names)
	if mine == nil {
		mine = []homeEntry{}
	}
	httpx.JSON(w, http.StatusOK, map[string]any{
		"catalog": mine, "cards": cardsNow, "channels": names,
	})
}
