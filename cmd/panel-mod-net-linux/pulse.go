package main

import (
	"context"
	"log"
	"sync"
	"time"

	"panel/internal/conntrack"
	"panel/internal/devid"
	"panel/internal/linuxnetinfo"
)

/* The Network page's Devices card (1.124.0; design/appliances.md, decisions
 * 141-144, the operator's choice of design A): the line's download, upload
 * and connections, and each device's download and upload, for the last
 * hour, kept here -- "kept by the panel", so the graphs are full the moment
 * the page opens -- and each device's connections now.
 *
 * In memory, in this daemon: net writes nothing to disk (it is read-only,
 * see internal/api/traffic_history.go), and an hour is what a restart loses
 * and an hour gives back. One reading every pulseEvery, for everyone at
 * once, whether or not a page is open: the price of a full hour, three
 * process spawns (ip addr, ip neigh, nft) every ten seconds.
 *
 * The page reads it from /pulse, which serves what the last reading found
 * -- the devices themselves too (names, addresses, what they are), so the
 * page polls one cheap endpoint instead of /clients' spawns. */

const (
	pulseEvery = 10 * time.Second
	pulseKeep  = 360 // an hour of readings
)

// pulseMissing marks a reading with no value: a counter that went back (an
// interface brought down and up, accounting reinstalled for a new device)
// or nothing to read. A gap on the graphs, never a zero.
const pulseMissing = -1.0

// devReading is one device at one reading.
type devReading struct {
	In, Out uint64 // cumulative bytes, from accounting
	Counted bool   // accounting had a figure for it
	Conns   int
}

// pulseReading is one reading of everything.
type pulseReading struct {
	At          time.Time
	Iface       string // the line: the uplink
	In, Out     uint64
	IfaceOK     bool
	Conns       int
	ConnsMax    int
	ConnsOK     bool
	Devices     map[string]devReading // by hardware address
	Clients     []clientView
	Scope       string // "lan" or "network"
	AcctRunning bool
}

type devSeries struct {
	prev     devReading
	havePrev bool
	down, up []float64
	conns    int
	lastSeen time.Time
}

// pulse holds the hour.
type pulse struct {
	mu       sync.Mutex
	keep     int
	at       time.Time
	prev     pulseReading
	havePrev bool
	down, up []float64
	conns    []float64
	devices  map[string]*devSeries
	last     pulseReading
}

func newPulse(keep int) *pulse {
	return &pulse{keep: keep, devices: map[string]*devSeries{}}
}

// rate is bytes a second between two cumulative readings, or pulseMissing.
func rate(prev, cur uint64, dt float64) float64 {
	if dt <= 0 || cur < prev {
		return pulseMissing
	}
	return float64(cur-prev) / dt
}

func pushKeep(s []float64, v float64, keep int) []float64 {
	s = append(s, v)
	if len(s) > keep {
		s = append(s[:0:0], s[len(s)-keep:]...)
	}
	return s
}

func missingRun(n int) []float64 {
	s := make([]float64, n)
	for i := range s {
		s[i] = pulseMissing
	}
	return s
}

/* record adds one reading: a value to every series, so they stay aligned
 * -- the newest at the end of each, all at the same instants. A device
 * seen for the first time starts with gaps for the readings before it; one
 * not in this reading gets a gap; one unseen for longer than the hour is
 * forgotten. */
func (p *pulse) record(r pulseReading) {
	p.mu.Lock()
	defer p.mu.Unlock()
	dt := 0.0
	if p.havePrev {
		dt = r.At.Sub(p.prev.At).Seconds()
	}
	down, up := pulseMissing, pulseMissing
	if p.havePrev && r.IfaceOK && p.prev.IfaceOK && r.Iface == p.prev.Iface {
		down, up = rate(p.prev.In, r.In, dt), rate(p.prev.Out, r.Out, dt)
	}
	before := len(p.down)
	p.down = pushKeep(p.down, down, p.keep)
	p.up = pushKeep(p.up, up, p.keep)
	c := pulseMissing
	if r.ConnsOK {
		c = float64(r.Conns)
	}
	p.conns = pushKeep(p.conns, c, p.keep)

	for mac, d := range r.Devices {
		s := p.devices[mac]
		if s == nil {
			n := before
			if n > p.keep-1 {
				n = p.keep - 1
			}
			s = &devSeries{down: missingRun(n), up: missingRun(n)}
			p.devices[mac] = s
		}
		dd, du := pulseMissing, pulseMissing
		if d.Counted && s.havePrev && s.prev.Counted && dt > 0 {
			dd, du = rate(s.prev.In, d.In, dt), rate(s.prev.Out, d.Out, dt)
		}
		s.down = pushKeep(s.down, dd, p.keep)
		s.up = pushKeep(s.up, du, p.keep)
		s.conns = d.Conns
		s.prev, s.havePrev = d, true
		s.lastSeen = r.At
	}
	horizon := time.Duration(p.keep) * pulseEvery
	for mac, s := range p.devices {
		if _, ok := r.Devices[mac]; ok {
			continue
		}
		if r.At.Sub(s.lastSeen) > horizon {
			delete(p.devices, mac)
			continue
		}
		s.down = pushKeep(s.down, pulseMissing, p.keep)
		s.up = pushKeep(s.up, pulseMissing, p.keep)
		s.conns = 0
		s.havePrev = false
	}
	p.prev, p.havePrev = r, true
	p.at = r.At
	p.last = r
}

// pulseDevice is one device as /pulse serves it.
type pulseDevice struct {
	clientView
	Online bool      `json:"online"`
	Down   []float64 `json:"down"`
	Up     []float64 `json:"up"`
	Conns  int       `json:"connections"`
}

// clients is the devices as the last reading found them.
func (p *pulse) clients() []clientView {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]clientView(nil), p.last.Clients...)
}

// view is what /pulse serves: the series oldest first, bytes a second,
// pulseMissing where there was nothing.
func (p *pulse) view() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.havePrev {
		return map[string]any{"unavailable": "the first reading has not been taken yet"}
	}
	devs := make([]pulseDevice, 0, len(p.last.Clients))
	for _, c := range p.last.Clients {
		d := pulseDevice{clientView: c, Online: true, Down: []float64{}, Up: []float64{}}
		if s := p.devices[c.MAC]; s != nil {
			d.Down = append([]float64(nil), s.down...)
			d.Up = append([]float64(nil), s.up...)
			d.Conns = s.conns
		}
		devs = append(devs, d)
	}
	cp := func(s []float64) []float64 { return append([]float64{}, s...) }
	return map[string]any{
		"every":      int(pulseEvery / time.Second),
		"at":         p.at.Unix(),
		"scope":      p.last.Scope,
		"accounting": p.last.AcctRunning,
		"line": map[string]any{
			"iface":           p.last.Iface,
			"down":            cp(p.down),
			"up":              cp(p.up),
			"connections":     cp(p.conns),
			"connections_max": p.last.ConnsMax,
		},
		"devices": devs,
	}
}

/* run takes a reading every pulseEvery until ctx ends; the first at once. */
func (p *pulse) run(ctx context.Context, read func(context.Context) pulseReading, logger *log.Logger) {
	t := time.NewTicker(pulseEvery)
	defer t.Stop()
	for {
		rctx, cancel := context.WithTimeout(ctx, pulseEvery)
		p.record(read(rctx))
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

/* readPulse is one reading of the machine: the uplink's counters, the
 * connection table, and the devices (as /clients finds them) with their
 * accounting counters and connections. */
func readPulse(home *homeCards, leaseFile string, acct *accountant, ident *devid.Identifier, logger *log.Logger) func(context.Context) pulseReading {
	return func(ctx context.Context) pulseReading {
		r := pulseReading{At: time.Now(), Devices: map[string]devReading{}, Scope: "lan"}
		if wan := home.lastWAN(ctx); wan != "" && validIfaceName(wan) {
			if in, out, err := ifaceCounters(wan); err == nil {
				r.Iface, r.In, r.Out, r.IfaceOK = wan, in, out, true
			}
		}
		if counts, err := conntrack.ReadCounts(); err == nil && counts.Max > 0 {
			r.Conns, r.ConnsMax, r.ConnsOK = counts.Count, counts.Max, true
		}
		clients, facts, err := readClients(ctx, leaseFile, acct, logger)
		if err != nil {
			return r
		}
		r.AcctRunning = acct != nil && acct.running()
		r.Clients = withDevices(clients, ident)

		// Connections by address, then by device.
		byAddr := map[string]int{}
		networks, scope := hostNetworks(facts)
		r.Scope = scope
		if hosts, err := conntrack.ReadHostsKeep(conntrack.KeepOn(networks, ownAddresses())); err == nil {
			for _, h := range hosts {
				byAddr[h.Addr] = h.Connections
			}
		}
		for _, c := range clients {
			if c.MAC == "" {
				continue
			}
			d := devReading{}
			for _, a := range c.Addresses {
				d.Conns += byAddr[a.Addr]
			}
			if c.BytesIn != nil && c.BytesOut != nil {
				d.In, d.Out, d.Counted = *c.BytesIn, *c.BytesOut, true
			}
			r.Devices[c.MAC] = d
		}
		return r
	}
}

// readClients is /clients' work: the devices on the LAN, their names, and
// their accounting counters when accounting runs.
func readClients(ctx context.Context, leaseFile string, acct *accountant, logger *log.Logger) ([]linuxnetinfo.Client, []linuxnetinfo.Fact, error) {
	_, facts, err := overview(ctx)
	if err != nil {
		return nil, nil, err
	}
	neigh, err := neighbors(ctx)
	if err != nil {
		return nil, facts, err
	}
	stillThere.probe(neigh, facts)
	clients := linuxnetinfo.Clients(neigh, facts)
	if names, err := leaseNames(leaseFile); err != nil {
		logger.Printf("clients: lease names unavailable: %v", err)
	} else {
		clients = linuxnetinfo.WithNames(clients, names)
	}
	/* The Isolated and Guest networks' devices (1.198.1): their resolver
	 * keeps no names (it hands none out as names to ask), so each is
	 * called what it said when it asked for an address, as recorded. */
	clients = withSeenNames(clients, devid.DefaultSeenDir)
	if acct != nil {
		addrs := lanAddresses(clients)
		acct.reconcile(ctx, addrs)
		if in, out := acct.read(ctx, addrs); in != nil {
			clients = linuxnetinfo.WithTraffic(clients, in, out)
		}
	}
	return clients, facts, nil
}

// withSeenNames names each client that has no name by the hostname it gave when it asked for an address.
func withSeenNames(clients []linuxnetinfo.Client, seenDir string) []linuxnetinfo.Client {
	for i := range clients {
		if clients[i].Name != "" {
			continue
		}
		if s, err := devid.ReadSeen(seenDir, clients[i].MAC); err == nil && s.Hostname != "" {
			clients[i].Name = s.Hostname
		}
	}
	return clients
}
