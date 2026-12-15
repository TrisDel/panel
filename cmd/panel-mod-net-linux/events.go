package main

import (
	"context"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"panel/internal/modevents"
	"panel/internal/netwatch"
)

/* What happens on the network, as it happens (1.100.0; design/appliances.md,
 * decisions 40 B and 41): the kernel's word on links, addresses, the way
 * out and the neighbour table, dnsmasq's lease file, and -- only while
 * somebody watches the Connections card -- the connection tracker. Told to
 * the web tier on GET /events (package modevents): which cards to ask for
 * again, what the core should look at again, and the moments for the
 * Activity card. */

// Interfaces that are machinery, not network: never a moment.
func quietIface(name string) bool {
	for _, p := range []string{"lo", "veth", "docker", "br-", "virbr", "wg", "tun", "tap"} {
		if name == p || (p != "lo" && strings.HasPrefix(name, p)) {
			return true
		}
	}
	return false
}

/* ifaceKind says what sort of interface a name is, as far as the lines
 * care: "wireless", "bridge", "vlan", or "" for a port with a cable. */
func ifaceKind(name string) string {
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	switch {
	case exists("/sys/class/net/" + name + "/wireless"):
		return "wireless"
	case exists("/sys/class/net/" + name + "/bridge"):
		return "bridge"
	case exists("/proc/net/vlan/"+name) || strings.Contains(name, "."):
		return "vlan"
	}
	return ""
}

/* momentFor is the Activity card's line for a change, or nil for one that
 * is not worth a line: IPv6 addresses (a privacy address is replaced
 * daily), a second way out, a neighbour (the core decides what is a new
 * device, from its own record). */
func momentFor(c netwatch.Change, wan string, kind func(string) string) *modevents.Moment {
	const v4 = 2 // AF_INET
	if quietIface(c.Iface) {
		return nil
	}
	uplink := c.Iface != "" && c.Iface == wan
	switch c.Kind {
	case "link":
		switch {
		case c.New:
			return &modevents.Moment{Kind: "link", Level: "good", Text: "New interface: " + c.Iface}
		case c.Gone:
			return &modevents.Moment{Kind: "link", Level: "warn", Text: "Interface removed: " + c.Iface}
		/* A bridge or a VLAN goes down because a port under it did, which
		 * has its own line: one unplug is one line. */
		case kind(c.Iface) == "bridge" || kind(c.Iface) == "vlan":
			return nil
		case kind(c.Iface) == "wireless":
			if c.Up {
				return &modevents.Moment{Kind: "link", Level: "good", Text: c.Iface + " is up"}
			}
			return &modevents.Moment{Kind: "link", Level: "warn", Text: c.Iface + " went down"}
		case c.Up:
			return &modevents.Moment{Kind: "link", Level: "good", Text: "Cable in on " + c.Iface}
		case uplink:
			return &modevents.Moment{Kind: "link", Level: "bad", Text: "Cable out on " + c.Iface + ", the uplink"}
		default:
			return &modevents.Moment{Kind: "link", Level: "warn", Text: "Cable out on " + c.Iface}
		}
	case "address":
		if c.Family != v4 {
			return nil
		}
		if !c.Added {
			return &modevents.Moment{Kind: "address", Level: "warn", Text: c.Iface + " lost " + c.Addr}
		}
		if strings.HasPrefix(c.Addr, "169.254.") {
			return &modevents.Moment{Kind: "address", Level: "warn",
				Text:   c.Iface + " got no answer from DHCP",
				Detail: "It gave itself " + c.Addr + ", which reaches only this cable."}
		}
		return &modevents.Moment{Kind: "address", Level: "good",
			Text: c.Iface + " has the address " + c.Addr + "/" + itoaInt(c.Prefix)}
	case "route":
		if c.Family != v4 {
			return nil
		}
		via := c.Iface
		if c.Addr != "" {
			via += " (gateway " + c.Addr + ")"
		}
		if c.Added && c.Remaining == 1 {
			return &modevents.Moment{Kind: "route", Level: "good", Text: "A way out again, through " + via}
		}
		if !c.Added && c.Remaining == 0 {
			return &modevents.Moment{Kind: "route", Level: "bad", Text: "No way out: the route through " + via + " is gone"}
		}
	}
	return nil
}

func itoaInt(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

/* watchNetwork runs the kernel's watchers until ctx ends, restarting one
 * that fails after a pause: a module that stops hearing the kernel must
 * not stop answering. */
func watchNetwork(ctx context.Context, hub *modevents.Hub, home *homeCards, leaseFile string, logger *log.Logger) {
	keepGoing := func(name string, run func() error) {
		go func() {
			said := ""
			for ctx.Err() == nil {
				// Said once, not every ten seconds: a machine with no
				// lease file yet (no DHCP served) is not an emergency.
				if err := run(); err != nil && ctx.Err() == nil && err.Error() != said {
					said = err.Error()
					logger.Printf("%s: %v; trying again every 10s", name, err)
				}
				select {
				case <-ctx.Done():
				case <-time.After(10 * time.Second):
				}
			}
		}()
	}

	flaps := newFlapLimiter(30*time.Second, func(m *modevents.Moment) {
		hub.Publish(modevents.Event{Moment: m})
	})

	keepGoing("rtnetlink", func() error {
		return netwatch.Watch(ctx, func(cs []netwatch.Change) {
			cards, topics := false, false
			for _, c := range cs {
				if c.Kind == "neighbour" {
					topics = true
					continue
				}
				cards = true
			}
			/* The uplink as it was: pulling its cable may already have
			 * taken the default route with it, and read afterwards it
			 * would be nobody -- and the line only a warning. */
			wan := home.lastWAN(ctx)
			if cards {
				// The uplink and the interface list may be different now.
				home.forgetTopology()
			}
			for _, c := range cs {
				m := momentFor(c, wan, ifaceKind)
				if m == nil {
					continue
				}
				if c.Kind == "link" && !c.New && !c.Gone {
					flaps.offer(c.Iface, c.Up, m)
					continue
				}
				hub.Publish(modevents.Event{Moment: m})
			}
			if cards {
				hub.Publish(modevents.Event{Cards: []string{"internet", "traffic"}})
			}
			if topics {
				hub.Publish(modevents.Event{Topics: []string{"neighbours"}})
			}
		})
	})

	if leaseFile != "" {
		keepGoing("leases", func() error {
			return netwatch.WatchFile(ctx, leaseFile, func() {
				hub.Publish(modevents.Event{Topics: []string{"leases"}})
			})
		})
	}

	/* The connection tracker says something for every connection opened
	 * and closed, which on a busy router is thousands a minute: listened
	 * to only while a Home shows the Connections card, and passed on at
	 * most every two seconds -- the card's old pace, now its fastest. */
	var mu sync.Mutex
	var stopCT context.CancelFunc
	hub.OnWant("conntrack", func(on bool) {
		mu.Lock()
		defer mu.Unlock()
		if !on {
			if stopCT != nil {
				stopCT()
				stopCT = nil
			}
			return
		}
		if stopCT != nil {
			return
		}
		ctCtx, cancel := context.WithCancel(ctx)
		stopCT = cancel
		go func() {
			var last time.Time
			var pending bool
			var pmu sync.Mutex
			err := netwatch.WatchConntrack(ctCtx, func(int) {
				pmu.Lock()
				defer pmu.Unlock()
				if pending {
					return
				}
				wait := 2*time.Second - time.Since(last)
				if wait <= 0 {
					last = time.Now()
					hub.Publish(modevents.Event{Cards: []string{"connections"}})
					return
				}
				pending = true
				time.AfterFunc(wait, func() {
					pmu.Lock()
					pending = false
					last = time.Now()
					pmu.Unlock()
					hub.Publish(modevents.Event{Cards: []string{"connections"}})
				})
			})
			if err != nil && ctCtx.Err() == nil {
				logger.Printf("conntrack events: %v (the Connections card keeps its pace)", err)
				/* Not listening any more, so the next Home to want it
				 * starts it again. */
				mu.Lock()
				stopCT = nil
				mu.Unlock()
				cancel()
			}
		}()
	})
}

/* flapLimiter keeps a port going up and down from filling the Activity
 * card: one line per interface per window, and at the end of a window in
 * which it changed again, one line saying where it ended up and how often
 * it changed. */
type flapLimiter struct {
	mu     sync.Mutex
	window time.Duration
	say    func(*modevents.Moment)
	ifs    map[string]*flapState
}

type flapState struct {
	saidAt  time.Time
	saidUp  bool
	nowUp   bool
	latest  *modevents.Moment
	changes int
	timer   *time.Timer
}

func newFlapLimiter(window time.Duration, say func(*modevents.Moment)) *flapLimiter {
	return &flapLimiter{window: window, say: say, ifs: map[string]*flapState{}}
}

func (l *flapLimiter) offer(iface string, up bool, m *modevents.Moment) {
	l.mu.Lock()
	defer l.mu.Unlock()
	st := l.ifs[iface]
	if st == nil || time.Since(st.saidAt) >= l.window {
		if st != nil && st.timer != nil {
			st.timer.Stop()
		}
		l.ifs[iface] = &flapState{saidAt: time.Now(), saidUp: up, nowUp: up}
		l.say(m)
		return
	}
	st.nowUp, st.latest = up, m
	st.changes++
	if st.timer == nil {
		st.timer = time.AfterFunc(l.window-time.Since(st.saidAt), func() { l.settle(iface) })
	}
}

func (l *flapLimiter) settle(iface string) {
	l.mu.Lock()
	st := l.ifs[iface]
	if st == nil || st.latest == nil {
		l.mu.Unlock()
		return
	}
	m := *st.latest
	times := itoaInt(st.changes+1) + " times"
	if st.nowUp == st.saidUp {
		// Back where it was said to be: it went and came back.
		word := "down and up"
		if !st.nowUp {
			word = "up and down"
		}
		m = modevents.Moment{Kind: "link", Level: "warn", Text: iface + " went " + word + " again"}
	}
	m.Detail = "It changed " + times + " in " + l.window.String() + "."
	l.ifs[iface] = &flapState{saidAt: time.Now(), saidUp: st.nowUp, nowUp: st.nowUp}
	l.mu.Unlock()
	l.say(&m)
}
