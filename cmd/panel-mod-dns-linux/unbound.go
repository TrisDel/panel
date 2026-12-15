package main

import (
	"context"
	"sync"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	"panel/internal/dnsmasqstats"
)

/* When Unbound answers DNS (1.201.0; the broker's unbound_resolver.go),
 * the figures are Unbound's, asked of the broker (unbound-control is
 * root's), and the lookups are in Unbound's log. dnsmasq, behind it, only
 * sees the home's own names. Asked at most every five seconds. */
type unboundView struct {
	brk *broker.Client

	mu      sync.Mutex
	at      time.Time
	active  bool
	stats   map[string]float64
	err     string
	problem string // why Unbound could not take over, as the broker says
}

func (u *unboundView) look() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.brk == nil || time.Since(u.at) < signalEvery {
		return
	}
	u.at = time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	actor := proto.Actor{User: "dns"}
	var st struct {
		Unbound bool   `json:"unbound"`
		Problem string `json:"problem"`
	}
	if err := u.brk.Call(ctx, "dns.resolver.status", map[string]any{}, actor, &st); err != nil {
		u.active, u.stats, u.err = false, nil, ""
		return
	}
	u.active, u.problem = st.Unbound, st.Problem
	if !u.active {
		u.stats, u.err = nil, ""
		return
	}
	var got struct {
		OK      bool               `json:"ok"`
		Problem string             `json:"problem"`
		Stats   map[string]float64 `json:"stats"`
	}
	if err := u.brk.Call(ctx, "dns.resolver.stats", map[string]any{}, actor, &got); err != nil {
		u.stats, u.err = nil, err.Error()
		return
	}
	u.stats, u.err = got.Stats, got.Problem
}

// Active says whether Unbound answers DNS now.
func (u *unboundView) Active() bool {
	u.look()
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.active
}

/* Stats is Unbound's figures in dnsmasq's shape, for the page and Home's
 * card as they are: answered from the cache, asked upstream, the cache's
 * entries; and how many it blocked since it started, -1 when not known. */
func (u *unboundView) Stats() (dnsmasqstats.Stats, int, string) {
	u.look()
	u.mu.Lock()
	defer u.mu.Unlock()
	s := dnsmasqstats.Stats{Servers: []dnsmasqstats.Server{}}
	if u.stats == nil {
		if u.err == "" {
			u.err = "Unbound's figures could not be read"
		}
		return s, -1, u.err
	}
	m := u.stats
	s.AnsweredLocally = int(m["total.num.cachehits"])
	s.Forwarded = int(m["total.num.cachemiss"])
	s.CacheSize = int(m["rrset.cache.count"])
	/* Unbound keeps no figures per upstream server: one line for all of
	 * them, its average time to an answer it had to ask for. */
	if miss := int(m["total.num.cachemiss"]); miss > 0 {
		s.Servers = []dnsmasqstats.Server{{Addr: "upstream", Sent: miss,
			Failed: int(m["num.answer.rcode.SERVFAIL"]), LatencyMS: int(m["total.recursion.time.avg"]*1000 + 0.5)}}
	}
	blocked := -1
	if v, ok := m["num.rpz.action.nxdomain"]; ok {
		blocked = int(v)
	}
	return s, blocked, u.err
}

// Since is when Unbound started, from how long it has been up; zero when not known.
func (u *unboundView) Since() time.Time {
	u.look()
	u.mu.Lock()
	defer u.mu.Unlock()
	up, ok := u.stats["time.up"]
	if !ok {
		return time.Time{}
	}
	return time.Now().Add(-time.Duration(up * float64(time.Second)))
}

// Problem is why Unbound could not take over or be kept up to date, or "".
func (u *unboundView) Problem() string {
	u.look()
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.problem
}
