package api

import (
	"bufio"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/homecards"
	"panel/internal/httpx"
	"panel/internal/store"
)

/* How much of the internet is being used now, and by what (1.217.0; the
 * operator, 30 November 2026: "Maybe also show under internet is fine how
 * much internet is being used of total or something would be cool. Like
 * using 23% something. But check what would work."). What works: the
 * line's download speed is known once it has been measured, or entered,
 * for sharing the line fairly (core.shaping.state, down_kbit); what comes
 * in on the internet's port this second is in the traffic ring; and which
 * device is busiest is the net module's /clients counters, two readings
 * apart. Unmeasured, the speed alone is said. */

type usageNow struct {
	mu     sync.Mutex
	at     time.Time
	cached map[string]any
	// The clients' counters last read, to difference.
	prevAt time.Time
	prev   map[string]float64
}

const usageEvery = 5 * time.Second

// usageView is the household data's "usage", read at most every usageEvery; nil when nothing can be said.
func (s *Server) usageView(ctx context.Context) map[string]any {
	s.usage.mu.Lock()
	defer s.usage.mu.Unlock()
	now := time.Now()
	if s.usage.cached != nil && now.Sub(s.usage.at) < usageEvery {
		return s.usage.cached
	}
	out := s.readUsage(ctx, now)
	s.usage.at, s.usage.cached = now, out
	return out
}

func (s *Server) readUsage(ctx context.Context, now time.Time) map[string]any {
	wan := defaultRouteIface("/proc/net/route")
	if wan == "" || s.traffic == nil {
		return nil
	}
	recent := s.traffic.Recent(wan)
	if len(recent) == 0 {
		return nil
	}
	// The last few seconds, evened out: one second jumps about.
	var in, out float64
	n := 0
	for i := len(recent) - 1; i >= 0 && n < 5; i-- {
		in += float64(recent[i].In)
		out += float64(recent[i].Out)
		n++
	}
	in, out = in/float64(n), out/float64(n)
	v := map[string]any{"down_bps": math.Round(in * 8), "up_bps": math.Round(out * 8)}
	if s.cfg.Broker != nil {
		var st struct {
			DownKbit int `json:"down_kbit"`
			UpKbit   int `json:"up_kbit"`
		}
		c, cancel := context.WithTimeout(ctx, 2*time.Second)
		if err := s.cfg.Broker.Call(c, "core.shaping.state", map[string]any{}, proto.Actor{User: "-"}, &st); err == nil && st.DownKbit > 0 {
			v["line_down_bps"] = st.DownKbit * 1000
			pct := 100 * in * 8 / float64(st.DownKbit*1000)
			if pct > 100 {
				pct = 100
			}
			v["pct"] = math.Round(pct)
		}
		cancel()
	}
	if mac, bps := s.busiestNow(ctx, now); mac != "" && bps > 0 {
		v["top_mac"] = mac
		v["top_bps"] = math.Round(bps * 8)
		v["top_label"] = s.deviceLabels(ctx)[mac]
		if owners, err := s.cfg.Store.DeviceOwners(ctx); err == nil && owners[mac] != 0 {
			v["top_person"] = owners[mac]
		}
	}
	return v
}

/* busiestNow is the device moving the most now, in bytes a second, from
 * the net module's counters against the last reading (within a minute). */
func (s *Server) busiestNow(ctx context.Context, now time.Time) (string, float64) {
	var reply struct {
		Clients []homecards.Client `json:"clients"`
	}
	if err := s.moduleGetAs(ctx, "net", "/clients", "net.access", &reply); err != nil {
		return "", 0
	}
	cur := map[string]float64{}
	for _, c := range reply.Clients {
		t := 0.0
		if c.BytesIn != nil {
			t += *c.BytesIn
		}
		if c.BytesOut != nil {
			t += *c.BytesOut
		}
		if c.MAC != "" {
			cur[strings.ToLower(c.MAC)] = t
		}
	}
	prev, prevAt := s.usage.prev, s.usage.prevAt
	s.usage.prev, s.usage.prevAt = cur, now
	secs := now.Sub(prevAt).Seconds()
	if prev == nil || secs <= 0 || secs > 60 {
		return "", 0
	}
	best, bestRate := "", 0.0
	for mac, t := range cur {
		if p, ok := prev[mac]; ok && t >= p {
			if r := (t - p) / secs; r > bestRate {
				best, bestRate = mac, r
			}
		}
	}
	return best, bestRate
}

/* defaultRouteIface is the interface of the default route: the internet's
 * port, whichever it is (the operator moves it: NetRoles' wan_iface). */
func defaultRouteIface(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Scan() // the header
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 8 && fields[1] == "00000000" && fields[7] == "00000000" {
			return fields[0]
		}
	}
	return ""
}

/* householdPersonRole is POST /api/household/person-role {person, role}:
 * a grown-up or a child ("" for panel's guess again), by a grown-up of the
 * house or an administrator. Nobody makes themselves a grown-up who is
 * not one: a child does not sort the household. */
func (s *Server) householdPersonRole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := httpx.User(ctx)
	refuse := func(msg string) { httpx.JSON(w, http.StatusOK, map[string]any{"ok": false, "problem": msg}) }
	var req struct {
		Person int64  `json:"person"`
		Role   string `json:"role"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || req.Person == 0 {
		refuse("Say who, and whether a grown-up or a child.")
		return
	}
	if !s.sortsDevices(ctx, u) {
		refuse("A grown-up of the house says who is a child.")
		return
	}
	if err := s.cfg.Store.SetPersonRole(ctx, req.Person, req.Role); err != nil {
		refuse(err.Error())
		return
	}
	label, _ := s.scheduleTarget(ctx, req.Person, "")
	words := map[string]string{store.RoleGrownUp: "a grown-up", store.RoleChild: "a child", "": "as panel guesses"}[req.Role]
	s.hhAudit(r, "core.people.role", label, words, true, "")
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}
