package api

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"panel/internal/httpx"
)

/* Every change waiting to be confirmed, in one answer (1.130.2;
 * design/appliances.md, decision 174).
 *
 * The page's pending band asks each module's /pending every five seconds,
 * and the panel's own update separately. The app is not to poll (decisions
 * 36-40: "not a good experience"), so it reads this once, and again when
 * core.pending says something changed.
 *
 * # WHAT IS IN IT
 *
 * One item per subject with a change waiting, among those the account may
 * see: a module's when it holds that module's access permission (as its
 * page needs), the panel's own update with panel.admin. Each item carries
 * the paths that keep it, roll it back and give it more time, so a client
 * does not need to know which doors belong to which subject.
 *
 * DHCP is not a subject of its own: its settings are committed with DNS's
 * (the dhcp module's /pending asks dns.conf.pending), so asking both would
 * list one change twice.
 *
 * # WHEN core.pending SPEAKS
 *
 * "changed", with nothing in it -- what each account may see differs, so
 * each asks again:
 *   - after any request that changes something in a subject's module (a
 *     commit can start from many of a module's endpoints, not one);
 *   - after the panel's own update is applied, kept, reverted or rolled
 *     back, or the panel restarted into it;
 *   - a moment after the soonest deadline still to come in an answer this
 *     gave, which is when a module's change nobody kept rolls itself back.
 *     Nothing else would say so: the broker undoes it on its own. A
 *     deadline already passed is not waited for (1.130.3): the panel's own
 *     update keeps its deadline while it runs unkept -- the next boot is
 *     what undoes it, not a clock -- and waiting for a moment already gone
 *     said "changed" at once, every client read again, and the read armed
 *     it again: hundreds of reads a second.
 * A client also asks again on the stream's "ready" and "gap", as Home does.
 */

const pendingChannel = "core.pending"

// pendingSubject is one module whose changes wait to be confirmed.
type pendingSubject struct {
	ID   string
	Name string // as the page's pending band names it
	// Extend: the module gives more time (fw, dns, vpn); net does not.
	Extend bool
}

/* pendingSubjects are the web page's PENDING_SUBJECTS (web/app.js), in its
 * order and with its words: TestPendingSubjectsAreThePagesOwn says so. */
var pendingSubjects = []pendingSubject{
	{ID: "fw", Name: "the firewall ruleset", Extend: true},
	{ID: "dns", Name: "the DHCP and DNS configuration", Extend: true},
	{ID: "vpn", Name: "the VPN tunnel", Extend: true},
	{ID: "net", Name: "the network interfaces"},
	{ID: "wifi", Name: "the Wi-Fi", Extend: true},
	{ID: "ap", Name: "an access point’s Wi-Fi", Extend: true},
}

// isPendingSubject: a module whose changes are followed for core.pending.
// DHCP's are DNS's, so it counts too.
func isPendingSubject(id string) bool {
	if id == "dhcp" {
		return true
	}
	for _, p := range pendingSubjects {
		if p.ID == id {
			return true
		}
	}
	return false
}

// pendingChanged has every client following core.pending ask again.
func (s *Server) pendingChanged() {
	_ = s.cfg.Hub.Publish(pendingChannel, "changed", map[string]any{})
}

// pendingTimer says "changed" once the soonest deadline has passed.
type pendingTimer struct {
	mu sync.Mutex
	at time.Time
	t  *time.Timer
}

// pendingSlack is how long after a deadline the change is read again: the
// broker's own timer has to have fired and undone it first.
const pendingSlack = 2 * time.Second

/* armPendingTimer arranges a "changed" just after deadline, unless one is
 * already arranged sooner. Each answer arms it for its own soonest; the
 * answers that follow arm it for theirs. A deadline already passed arms
 * nothing (see above). */
func (s *Server) armPendingTimer(deadline time.Time) {
	now := time.Now()
	if !deadline.After(now) {
		return
	}
	at := deadline.Add(pendingSlack)
	p := &s.pendingTimer
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.t != nil && !p.at.IsZero() && p.at.After(now) && !at.Before(p.at) {
		return
	}
	if p.t != nil {
		p.t.Stop()
	}
	p.at = at
	var t *time.Timer
	t = time.AfterFunc(time.Until(at), func() {
		/* Only this timer's own arming is cleared: one armed meanwhile,
		 * between this firing and taking the lock, stays the one to keep
		 * (review, 1.130.3). */
		p.mu.Lock()
		if p.t == t {
			p.at = time.Time{}
			p.t = nil
		}
		p.mu.Unlock()
		s.pendingChanged()
	})
	p.t = t
}

// pendingItem is one change waiting, as /api/pending answers it.
type pendingItem struct {
	Subject      string     `json:"subject"`
	Name         string     `json:"name"`
	Token        string     `json:"token,omitempty"`
	RemainingSec int        `json:"remaining_sec"`
	Deadline     *time.Time `json:"deadline,omitempty"`
	Actor        string     `json:"actor,omitempty"`
	Removing     bool       `json:"removing,omitempty"`
	/* MayKeep: whether the one asking may keep or undo it (1.171.0) --
	 * one who may only look at the module's page sees it waiting, with
	 * nothing to press (decision 304). */
	MayKeep bool `json:"may_keep"`
	// Release: the panel's own update, which a restart undoes rather than
	// a clock; RemainingSec 0 and no Deadline when nothing else holds it.
	Release  bool   `json:"release,omitempty"`
	Version  string `json:"version,omitempty"`
	Confirm  string `json:"confirm"`
	Rollback string `json:"rollback"`
	Extend   string `json:"extend,omitempty"`
}

// mayKeep is whether grants hold one of the module's permissions beyond seeing it.
func (s *Server) mayKeep(grants interface{ Can(string) bool }, id string) bool {
	for _, m := range s.cfg.Modules.List() {
		if m.ID != id {
			continue
		}
		for _, p := range m.Permissions {
			if p.Name != id+".access" && grants.Can(p.Name) {
				return true
			}
		}
	}
	return false
}

func (s *Server) handlePending(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	grants := httpx.Grants(ctx)
	u := httpx.User(ctx)

	items := make([]*pendingItem, len(pendingSubjects)+1)
	var wg sync.WaitGroup
	for i, sub := range pendingSubjects {
		if !grants.Can(sub.ID + ".access") {
			continue
		}
		wg.Add(1)
		go func(i int, sub pendingSubject) {
			defer wg.Done()
			it := s.modulePending(ctx, sub, u.Username, u.ID)
			if it != nil {
				it.MayKeep = s.mayKeep(grants, sub.ID)
			}
			items[i+1] = it
		}(i, sub)
	}
	if grants.Can("panel.admin") {
		wg.Add(1)
		go func() {
			defer wg.Done()
			items[0] = s.releasePending(r)
		}()
	}
	wg.Wait()

	out := []*pendingItem{}
	var soonest time.Time
	for _, it := range items {
		if it == nil {
			continue
		}
		out = append(out, it)
		if it.Deadline != nil && it.Deadline.After(time.Now()) && (soonest.IsZero() || it.Deadline.Before(soonest)) {
			soonest = *it.Deadline
		}
	}
	if !soonest.IsZero() {
		s.armPendingTimer(soonest)
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"pending": out})
}

/* modulePending asks one module, as the person asking: with their name and
 * the one grant its /pending needs, which they hold. A module that is off,
 * not running or not answering has nothing waiting -- disabling one is
 * refused while it has. */
func (s *Server) modulePending(ctx context.Context, sub pendingSubject, user string, uid int64) *pendingItem {
	mod, ok := s.cfg.Modules.Get(sub.ID)
	if !ok || !mod.Available || !mod.Enabled {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://module/pending", nil)
	if err != nil {
		return nil
	}
	req.Header.Set("X-Panel-User", user)
	req.Header.Set("X-Panel-User-Id", itoa(uid))
	req.Header.Set("X-Panel-Grants", sub.ID+".access")
	resp, err := moduleClient(mod.Socket).Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	var got struct {
		Pending *struct {
			Token        string `json:"token"`
			Deadline     string `json:"deadline"`
			RemainingSec int    `json:"remaining_sec"`
			Actor        string `json:"actor"`
			Removing     bool   `json:"removing"`
		} `json:"pending"`
	}
	if json.NewDecoder(resp.Body).Decode(&got) != nil || got.Pending == nil {
		return nil
	}
	p := got.Pending
	it := &pendingItem{Subject: sub.ID, Name: sub.Name, Token: p.Token, RemainingSec: p.RemainingSec,
		Actor: p.Actor, Removing: p.Removing,
		Confirm: "/api/m/" + sub.ID + "/confirm", Rollback: "/api/m/" + sub.ID + "/rollback"}
	if sub.Extend {
		it.Extend = "/api/m/" + sub.ID + "/extend"
	}
	if d, err := time.Parse(time.RFC3339Nano, p.Deadline); err == nil {
		it.Deadline = &d
	} else if p.RemainingSec > 0 {
		d := time.Now().Add(time.Duration(p.RemainingSec) * time.Second)
		it.Deadline = &d
	}
	return it
}

/* releasePending is the panel's own update while it runs unconfirmed, as
 * the page's band reads it (pendingRelease in web/app.js): only once the
 * new version is the one running -- while it installs there is nothing to
 * keep yet. */
func (s *Server) releasePending(r *http.Request) *pendingItem {
	if s.cfg.Broker == nil {
		return nil
	}
	var out struct {
		Version string `json:"version"`
		Pending *struct {
			Version   string `json:"version"`
			Confirmed bool   `json:"confirmed"`
			Deadline  string `json:"deadline"`
		} `json:"pending"`
	}
	if err := s.cfg.Broker.Call(r.Context(), "core.upgrade.state", map[string]any{}, s.actorOf(r), &out); err != nil {
		return nil
	}
	st := out.Pending
	if st == nil || st.Confirmed || out.Version != st.Version {
		return nil
	}
	it := &pendingItem{Subject: "upgrade", Name: "version " + st.Version, Release: true, MayKeep: true, Version: st.Version,
		Confirm: "/api/upgrade/confirm", Rollback: "/api/upgrade/revert"}
	if d, err := time.Parse(time.RFC3339Nano, st.Deadline); err == nil {
		it.Deadline = &d
		it.RemainingSec = max(0, int(time.Until(d).Seconds()+0.5))
	}
	return it
}

/* thenPending says core.pending changed once h has answered: for the
 * panel's own update, kept, reverted, rolled back, applied or restarted
 * into. Said whatever h answered -- a refusal changes nothing, and a
 * client asking again finds that out for the price of one read. */
func (s *Server) thenPending(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h(w, r)
		s.pendingChanged()
	}
}
