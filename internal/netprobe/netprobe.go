/* Package netprobe measures the line (1.144.0; design/appliances.md,
 * decisions 211-215): an echo to the gateway and to two public addresses
 * every so often, kept for a window, and summed up as loss and delay.
 *
 * The gateway, because it tells "your line" from "the internet beyond
 * it"; two public addresses (1.1.1.1 and 9.9.9.9, the operator's choice),
 * so that one of them being down is not an outage -- the better of the two
 * is the internet's figure.
 *
 * ICMP and not TCP here, unlike the reachability probe beside it: loss and
 * delay are what an echo measures, and a refused or dropped echo is only
 * counted as lost when echoes can be sent at all -- a machine that cannot
 * open the socket says so (Unavailable) rather than reporting 100% loss. */
package netprobe

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"
)

// Target is an address echoed, and what it stands for: "gateway" or "internet".
type Target struct {
	Addr string `json:"addr"`
	Role string `json:"role"`
}

// Public are the two outside addresses (decision 213).
var Public = []string{"1.1.1.1", "9.9.9.9"}

// ErrUnavailable wraps a failure to send at all: no socket, no permission.
var ErrUnavailable = errors.New("echoes cannot be sent from here")

// Pinger sends one echo and waits for its answer.
type Pinger interface {
	Ping(ctx context.Context, addr string) (time.Duration, error)
}

type sample struct {
	at  time.Time
	ok  bool
	rtt time.Duration
}

// Prober keeps the window of echoes.
type Prober struct {
	Pinger Pinger
	// Window is how long echoes are kept: five minutes (decision 214).
	Window time.Duration
	// Timeout is how long an echo is waited for.
	Timeout time.Duration

	mu          sync.Mutex
	samples     map[string][]sample
	roles       map[string]string
	unavailable string
	rounds      []RoundResult
}

/* RoundResult is one round as a whole (1.190.0, the outage log): whether
 * the internet answered -- any of the public addresses -- and whether the
 * gateway did, if there was one to ask. A round that could not be sent
 * (no socket, no permission) is not kept: it says nothing either way. */
type RoundResult struct {
	At       time.Time `json:"at"`
	Internet bool      `json:"internet"`
	// Gateway is nil when no gateway was asked.
	Gateway *bool `json:"gateway,omitempty"`
}

/* Rounds are the rounds kept, at or after since, oldest first -- the
 * window's, five minutes. */
func (p *Prober) Rounds(since time.Time) []RoundResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := []RoundResult{}
	for _, r := range p.rounds {
		if !r.At.Before(since) {
			out = append(out, r)
		}
	}
	return out
}

// Stats is one target's window.
type Stats struct {
	Addr    string  `json:"addr"`
	Role    string  `json:"role"`
	Sent    int     `json:"sent"`
	Lost    int     `json:"lost"`
	LossPct float64 `json:"loss_pct"`
	// AvgMs is the mean time of the answered ones; 0 with none answered.
	AvgMs float64 `json:"avg_ms"`
}

// Report is the window: each target, or why none could be echoed.
type Report struct {
	Targets     []Stats `json:"targets"`
	Unavailable string  `json:"unavailable,omitempty"`
}

func (p *Prober) window() time.Duration {
	if p.Window > 0 {
		return p.Window
	}
	return 5 * time.Minute
}

/* Round echoes each target once, together, and keeps the answers. A
 * target no longer asked about (the gateway changed) goes from the window. */
func (p *Prober) Round(ctx context.Context, targets []Target, now time.Time) {
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	type got struct {
		t   Target
		rtt time.Duration
		err error
	}
	out := make(chan got, len(targets))
	for _, t := range targets {
		go func(t Target) {
			c, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			rtt, err := p.Pinger.Ping(c, t.Addr)
			out <- got{t, rtt, err}
		}(t)
	}
	results := make([]got, 0, len(targets))
	for range targets {
		results = append(results, <-out)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.samples == nil {
		p.samples, p.roles = map[string][]sample{}, map[string]string{}
	}
	keep := map[string]bool{}
	p.unavailable = ""
	round := RoundResult{At: now}
	sent := false
	for _, r := range results {
		if !errors.Is(r.err, ErrUnavailable) {
			sent = true
			switch r.t.Role {
			case "gateway":
				up := r.err == nil
				round.Gateway = &up
			default:
				round.Internet = round.Internet || r.err == nil
			}
		}
	}
	if sent {
		p.rounds = append(p.rounds, round)
	}
	for _, r := range results {
		keep[r.t.Addr] = true
		p.roles[r.t.Addr] = r.t.Role
		if errors.Is(r.err, ErrUnavailable) {
			p.unavailable = r.err.Error()
			continue
		}
		p.samples[r.t.Addr] = append(p.samples[r.t.Addr], sample{now, r.err == nil, r.rtt})
	}
	cut := now.Add(-p.window())
	i := 0
	for i < len(p.rounds) && p.rounds[i].At.Before(cut) {
		i++
	}
	p.rounds = p.rounds[:copy(p.rounds, p.rounds[i:])]
	for addr, ss := range p.samples {
		if !keep[addr] {
			delete(p.samples, addr)
			delete(p.roles, addr)
			continue
		}
		i := 0
		for i < len(ss) && ss[i].at.Before(cut) {
			i++
		}
		p.samples[addr] = ss[i:]
	}
}

// Report sums the window up, the gateway first.
func (p *Prober) Report() Report {
	p.mu.Lock()
	defer p.mu.Unlock()
	rep := Report{Targets: []Stats{}, Unavailable: p.unavailable}
	for addr, ss := range p.samples {
		st := Stats{Addr: addr, Role: p.roles[addr], Sent: len(ss)}
		var sum time.Duration
		for _, s := range ss {
			if s.ok {
				sum += s.rtt
			} else {
				st.Lost++
			}
		}
		if st.Sent > 0 {
			st.LossPct = float64(st.Lost) * 100 / float64(st.Sent)
		}
		if n := st.Sent - st.Lost; n > 0 {
			st.AvgMs = float64(sum.Microseconds()) / 1000 / float64(n)
		}
		rep.Targets = append(rep.Targets, st)
	}
	sort.Slice(rep.Targets, func(i, j int) bool {
		if (rep.Targets[i].Role == "gateway") != (rep.Targets[j].Role == "gateway") {
			return rep.Targets[i].Role == "gateway"
		}
		return rep.Targets[i].Addr < rep.Targets[j].Addr
	})
	return rep
}

// Targets is the gateway (when there is one) and the public addresses.
func Targets(gateway string) []Target {
	var out []Target
	if gateway != "" {
		out = append(out, Target{gateway, "gateway"})
	}
	for _, a := range Public {
		if a != gateway {
			out = append(out, Target{a, "internet"})
		}
	}
	return out
}
