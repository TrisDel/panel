package netprobe

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/linuxnetinfo"
)

type fake struct {
	mu      sync.Mutex
	answers map[string][]error // per address, in turn; nil is answered
	rtt     map[string]time.Duration
}

func (f *fake) Ping(ctx context.Context, addr string) (time.Duration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := f.answers[addr]
	if len(q) == 0 {
		return f.rtt[addr], nil
	}
	err := q[0]
	f.answers[addr] = q[1:]
	if err != nil {
		return 0, err
	}
	return f.rtt[addr], nil
}

func TestTheWindowSumsLossAndDelay(t *testing.T) {
	lost := errors.New("no answer")
	f := &fake{answers: map[string][]error{"9.9.9.9": {lost, nil, lost, nil}}, rtt: map[string]time.Duration{
		"192.168.1.1": 2 * time.Millisecond, "1.1.1.1": 20 * time.Millisecond, "9.9.9.9": 30 * time.Millisecond}}
	p := &Prober{Pinger: f, Window: time.Minute}
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 4; i++ {
		p.Round(context.Background(), Targets("192.168.1.1"), now.Add(time.Duration(i)*10*time.Second))
	}
	rep := p.Report()
	if len(rep.Targets) != 3 || rep.Targets[0].Role != "gateway" || rep.Targets[0].Addr != "192.168.1.1" {
		t.Fatalf("targets: %+v", rep.Targets)
	}
	nine := rep.Targets[2]
	if nine.Addr != "9.9.9.9" || nine.Sent != 4 || nine.Lost != 2 || nine.LossPct != 50 || math.Abs(nine.AvgMs-30) > 0.01 {
		t.Errorf("9.9.9.9: %+v", nine)
	}
	if one := rep.Targets[1]; one.Lost != 0 || math.Abs(one.AvgMs-20) > 0.01 || one.Role != "internet" {
		t.Errorf("1.1.1.1: %+v", one)
	}
	// A minute on: the first round is out of the window.
	p.Round(context.Background(), Targets("192.168.1.1"), now.Add(65*time.Second))
	if nine = p.Report().Targets[2]; nine.Sent != 4 || nine.Lost != 1 { // the round at 0s, lost, is out
		t.Errorf("the window did not move: %+v", nine)
	}
	// The gateway changes: the old one goes.
	p.Round(context.Background(), Targets("10.0.0.1"), now.Add(70*time.Second))
	for _, s := range p.Report().Targets {
		if s.Addr == "192.168.1.1" {
			t.Errorf("an old gateway kept: %+v", p.Report().Targets)
		}
	}
	// None answered: no delay, all lost.
	f.answers["1.1.1.1"] = []error{lost, lost, lost, lost, lost, lost, lost, lost, lost}
	q := &Prober{Pinger: f}
	q.Round(context.Background(), []Target{{"1.1.1.1", "internet"}}, now)
	if s := q.Report().Targets[0]; s.LossPct != 100 || s.AvgMs != 0 {
		t.Errorf("all lost: %+v", s)
	}
}

func TestEchoesThatCannotBeSentAreNotLoss(t *testing.T) {
	f := &fake{answers: map[string][]error{"1.1.1.1": {fmt.Errorf("%w: operation not permitted", ErrUnavailable)}}}
	p := &Prober{Pinger: f}
	p.Round(context.Background(), []Target{{"1.1.1.1", "internet"}}, time.Now())
	rep := p.Report()
	if !strings.Contains(rep.Unavailable, "cannot be sent") || len(rep.Targets) != 0 {
		t.Errorf("%+v", rep)
	}
}

func TestTargets(t *testing.T) {
	if got := Targets(""); len(got) != 2 || got[0].Addr != "1.1.1.1" {
		t.Errorf("no gateway: %+v", got)
	}
	if got := Targets("9.9.9.9"); len(got) != 2 || got[0].Role != "gateway" || got[1].Addr != "1.1.1.1" {
		t.Errorf("a public gateway is asked once: %+v", got)
	}
}

// The real echo, to this machine itself; skipped where it cannot be sent.
func TestICMPToLoopback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	rtt, err := ICMP{}.Ping(ctx, "127.0.0.1")
	if errors.Is(err, ErrUnavailable) {
		t.Skipf("echoes cannot be sent here: %v", err)
	}
	if err != nil || rtt <= 0 || rtt > time.Second {
		t.Errorf("127.0.0.1: %v %v", rtt, err)
	}
	if _, err := (ICMP{}).Ping(ctx, "::1"); err == nil {
		t.Error("an IPv6 address taken")
	}
	/* Waited for no longer than asked: a deadline already past is no
	 * answer. (Not an address that never answers: some networks -- this
	 * test's sandbox among them -- answer every echo.) */
	gone, c2 := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer c2()
	if _, err := (ICMP{}).Ping(gone, "127.0.0.1"); err == nil {
		t.Error("an answer after the deadline")
	}
}

func TestLinks(t *testing.T) {
	addr := func(a string) []linuxnetinfo.Address {
		return []linuxnetinfo.Address{{Family: "inet", Addr: a, Prefix: 24}}
	}
	list := []linuxnetinfo.Interface{
		{Name: "lo", OperState: "UNKNOWN", Addresses: addr("127.0.0.1")},
		{Name: "eth0", OperState: "UP", Addresses: addr("203.0.113.5"), Egress: true},
		{Name: "eth1", OperState: "DOWN", Addresses: addr("192.168.50.1")},
		{Name: "br-lan", Kind: "bridge", OperState: "UP", Addresses: addr("172.20.0.1")},
		{Name: "docker0", Kind: "bridge", OperState: "UP", Addresses: addr("100.64.0.1")},
		{Name: "eth2", OperState: "UP"},
	}
	facts := []linuxnetinfo.Fact{{Interface: "eth0", Role: linuxnetinfo.Wan}, {Interface: "eth1", Role: linuxnetinfo.Lan}, {Interface: "eth2", Role: linuxnetinfo.Unused}}
	speeds := map[string]int{"eth0": 1000, "eth1": 1000, "br-lan": -1}
	got := Links(list, facts, "", func(n string) int { return speeds[n] })
	want := "eth0 wan up 1000|eth1 lan down 0|br-lan lan up 0"
	if s := linkWords(got); s != want {
		t.Errorf("links: %s, not %s", s, want)
	}
	// The uplink's cable out: no default route, so no WAN role; known by its last name.
	list[1].OperState, list[1].Egress = "DOWN", false
	facts[0].Role = linuxnetinfo.Unused
	if s := linkWords(Links(list, facts, "eth0", nil)); !strings.HasPrefix(s, "eth0 wan down 0|") {
		t.Errorf("the uplink with its cable out: %s", s)
	}
	if s := linkWords(Links(list, facts, "", nil)); strings.Contains(s, "eth0") {
		t.Errorf("an uplink never known: %s", s)
	}
}

func linkWords(ls []Link) string {
	var p []string
	for _, l := range ls {
		st := "down"
		if l.Up {
			st = "up"
		}
		p = append(p, fmt.Sprintf("%s %s %s %d", l.Name, l.Role, st, l.SpeedMbps))
	}
	return strings.Join(p, "|")
}

/* Each round as a whole (1.190.0): the internet up when either public
 * address answers, down when neither does; the gateway said when it was
 * asked; a round that could not be sent not kept; and only the window's. */
func TestRoundsSayWhetherTheInternetAnswered(t *testing.T) {
	lost := errors.New("no answer")
	f := &fake{answers: map[string][]error{
		"1.1.1.1":     {nil, lost, lost},
		"9.9.9.9":     {lost, nil, lost},
		"192.168.1.1": {nil, nil, lost},
	}}
	p := &Prober{Pinger: f, Window: time.Minute}
	t0 := time.Unix(1791480000, 0)
	for i := 0; i < 3; i++ {
		p.Round(context.Background(), Targets("192.168.1.1"), t0.Add(time.Duration(i)*10*time.Second))
	}
	got := p.Rounds(t0)
	if len(got) != 3 || !got[0].Internet || !got[1].Internet || got[2].Internet ||
		got[0].Gateway == nil || !*got[0].Gateway || *got[2].Gateway {
		t.Fatalf("rounds: %+v", got)
	}
	if n := len(p.Rounds(t0.Add(15 * time.Second))); n != 1 {
		t.Errorf("since: %d rounds, want 1", n)
	}
	// No gateway asked: none said.
	q := &Prober{Pinger: &fake{}}
	q.Round(context.Background(), Targets(""), t0)
	if r := q.Rounds(time.Time{}); len(r) != 1 || r[0].Gateway != nil || !r[0].Internet {
		t.Errorf("without a gateway: %+v", r)
	}
	// Nothing could be sent: no round.
	u := &Prober{Pinger: &fake{answers: map[string][]error{"1.1.1.1": {ErrUnavailable}, "9.9.9.9": {ErrUnavailable}}}}
	u.Round(context.Background(), Targets(""), t0)
	if r := u.Rounds(time.Time{}); len(r) != 0 {
		t.Errorf("a round that could not be sent was kept: %+v", r)
	}
	// Out of the window: gone.
	p.Round(context.Background(), Targets("192.168.1.1"), t0.Add(2*time.Minute))
	if r := p.Rounds(time.Time{}); len(r) != 1 {
		t.Errorf("the window keeps %d rounds, want 1", len(r))
	}
}
