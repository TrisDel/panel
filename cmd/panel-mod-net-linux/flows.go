package main

import (
	"container/heap"
	"context"
	"log"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"panel/internal/conntrack"
	"panel/internal/dnswatch"
	"panel/internal/linuxnetinfo"
)

/* The Network page's connections (1.156.0; design/appliances.md,
 * decisions 265-268): every connection between the house and the
 * internet, each with its two ends, the device it is on, the name a device
 * asked for the far end (dnswatch, from the panel's own DNS answers), what
 * it has carried each way and at what rate now, and since when.
 *
 * Only what crosses the house's edge: a device's connection out, one in
 * through a port forward, and this machine's own. A device talking to the
 * panel -- its DNS, this very page -- or to another device at home is
 * neither, and would bury the rest.
 *
 * What it is FOR is not decided here: the panel's core adds who owns the
 * far end and the guess (internal/purpose), which need what only it has. */

// flowView is one connection as /flows serves it.
type flowView struct {
	ID uint32 `json:"id,omitempty"`
	// Dir: "out", a device's connection out; "in", one from outside to a
	// device (a port forward); "self", this machine's own (either way);
	// "vpn", a device on the VPN to this machine or one at home (1.186.0).
	Dir   string `json:"dir"`
	Proto string `json:"proto"`
	// The house's end: a device's address, empty for this machine.
	Device string `json:"device,omitempty"`
	MAC    string `json:"mac,omitempty"`
	// What the device calls itself (DHCP), and what it probably is.
	DeviceName string `json:"device_name,omitempty"`
	Kind       string `json:"kind,omitempty"`
	LocalPort  uint16 `json:"local_port,omitempty"`
	// The far end, and the name a device asked for it.
	Far     string `json:"far"`
	FarPort uint16 `json:"far_port,omitempty"`
	Name    string `json:"name,omitempty"`
	// Into and out of the house, bytes; rates in bytes a second, since the
	// last time /flows was asked (none on the first, or after a minute).
	Down     uint64   `json:"down"`
	Up       uint64   `json:"up"`
	Counted  bool     `json:"counted"`
	RateDown *float64 `json:"rate_down,omitempty"`
	RateUp   *float64 `json:"rate_up,omitempty"`
	Start    int64    `json:"start,omitempty"`
	State    string   `json:"state,omitempty"`
}

// flowWatch is what /flows keeps between asks: names, the last counters, the networks.
type flowWatch struct {
	names *dnswatch.Names

	mu       sync.Mutex
	namesErr string
	prev     map[uint32]prevCount
	prevAt   time.Time
	nets     []*net.IPNet
	vpn      []*net.IPNet // the VPN's networks (1.186.0)
	netsAt   time.Time
}

type prevCount struct{ orig, reply uint64 }

func newFlowWatch() *flowWatch {
	return &flowWatch{names: dnswatch.New(dnswatch.Most), prev: map[uint32]prevCount{}}
}

// keepEvery is how often the names are saved while the module runs.
const keepEvery = 5 * time.Minute

/* keep reads back the names saved before a restart, and saves them every
 * keepEvery and when the module stops (1.226.0; dnswatch.Save): a
 * connection open across an update keeps the name its device asked for.
 * Without a directory, nothing is kept, as before. */
func (fw *flowWatch) keep(ctx context.Context, dir string, logger *log.Logger) (final func()) {
	if dir == "" {
		return func() {}
	}
	path := filepath.Join(dir, "names.json")
	if n, err := fw.names.Load(path, time.Now()); err != nil {
		logger.Printf("the names kept before the restart could not be read: %v", err)
	} else if n > 0 {
		logger.Printf("%d names kept from before the restart", n)
	}
	save := func() {
		if err := fw.names.Save(path, time.Now()); err != nil {
			logger.Printf("the names could not be kept: %v", err)
		}
	}
	go func() {
		t := time.NewTicker(keepEvery)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				save()
			case <-ctx.Done():
				return
			}
		}
	}()
	// The last save, as the module stops: run's caller defers it.
	return save
}

/* listen reads DNS answers for the life of the process; what stopped it
 * is said on /flows, once, rather than retried in a loop that would log
 * every second on a machine where it cannot work. */
func (fw *flowWatch) listen(ctx context.Context, logger *log.Logger) {
	err := dnswatch.Listen(ctx, fw.names)
	if err != nil {
		logger.Printf("names for connections: %v", err)
		fw.mu.Lock()
		fw.namesErr = err.Error()
		fw.mu.Unlock()
	}
}

// networks is the house's own networks, read at most every half minute.
func (fw *flowWatch) networks(ctx context.Context) []*net.IPNet {
	fw.mu.Lock()
	if time.Since(fw.netsAt) < 30*time.Second && fw.nets != nil {
		n := fw.nets
		fw.mu.Unlock()
		return n
	}
	fw.mu.Unlock()
	_, facts, err := overview(ctx)
	var nets, vpn []*net.IPNet
	if err == nil {
		nets, _ = hostNetworks(facts)
		vpn = tunnelNetworks(facts)
	}
	fw.mu.Lock()
	fw.nets, fw.vpn, fw.netsAt = nets, vpn, time.Now()
	fw.mu.Unlock()
	return nets
}

/* tunnelNetworks are the VPN's own networks, the devices on it each an
 * address there (1.186.0, decision 375). */
func tunnelNetworks(facts []linuxnetinfo.Fact) []*net.IPNet {
	var out []*net.IPNet
	for _, f := range facts {
		// One without a network is not one to read: ParseCIDR says so.
		if f.Role != linuxnetinfo.Tunnel {
			continue
		}
		if _, n, err := net.ParseCIDR(f.Network); err == nil {
			out = append(out, n)
		}
	}
	return out
}

/* sideOf says where an address is: "home" (on one of the house's
 * networks), "vpn" (a device on the VPN, 1.186.0), "self" (this machine),
 * "skip" (loopback, link-local, multicast, broadcast: never a connection
 * to the internet) or "far". */
func sideOf(a string, nets []*net.IPNet, own []net.IP, vpn ...*net.IPNet) string {
	ip := net.ParseIP(a)
	if ip == nil {
		return "skip"
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsMulticast() || ip.IsUnspecified() ||
		ip.IsLinkLocalMulticast() || ip.Equal(net.IPv4bcast) {
		return "skip"
	}
	for _, o := range own {
		if o.Equal(ip) {
			return "self"
		}
	}
	for _, n := range vpn {
		if n.Contains(ip) {
			return "vpn"
		}
	}
	for _, n := range nets {
		if n.Contains(ip) {
			return "home"
		}
	}
	return "far"
}

/* viewOf is a flow as the page reads it, or false for one that does not
 * cross the house's edge, or is not under way: TCP once established, UDP
 * once answered. */
func viewOf(f conntrack.Flow, nets []*net.IPNet, own []net.IP, vpn ...*net.IPNet) (flowView, bool) {
	if f.Proto == "tcp" && f.State != "ESTABLISHED" {
		return flowView{}, false
	}
	if f.Proto != "tcp" && !f.Replied {
		return flowView{}, false
	}
	v := flowView{ID: f.ID, Proto: f.Proto, Counted: f.Counted, Start: f.Start, State: f.State}
	src, dst, back := sideOf(f.Src, nets, own, vpn...), sideOf(f.Dst, nets, own, vpn...), sideOf(f.RSrc, nets, own, vpn...)
	switch {
	case src == "vpn" && (dst == "self" || dst == "home"):
		/* A device on the VPN to this machine -- its page, its DNS -- or
		 * to one at home: the house's own, reached from away (1.186.0). */
		v.Dir, v.Device = "vpn", f.Src
		v.LocalPort, v.Far, v.FarPort = f.SPort, f.Dst, f.DPort
		v.Down, v.Up = f.BytesReply, f.BytesOrig
	case (src == "home" || src == "self" || src == "vpn") && dst == "far":
		// Out: a device (or this machine) opened it; the reply comes back into the house.
		v.Dir = "out"
		if src == "self" {
			v.Dir = "self"
		} else {
			v.Device = f.Src
		}
		v.LocalPort, v.Far, v.FarPort = f.SPort, f.Dst, f.DPort
		v.Down, v.Up = f.BytesReply, f.BytesOrig
	case src == "far" && dst == "self" && (back == "home" || back == "self"):
		// In: from outside to this machine's address, sent on to a device
		// (a port forward), or answered by this machine itself.
		v.Dir = "in"
		if back == "self" {
			v.Dir = "self"
		} else {
			v.Device = f.RSrc
		}
		v.LocalPort, v.Far, v.FarPort = f.RSPort, f.Src, f.SPort
		v.Down, v.Up = f.BytesOrig, f.BytesReply
	case src == "far" && dst == "home":
		// In, to a device's own public address (IPv6, no NAT).
		v.Dir, v.Device = "in", f.Dst
		v.LocalPort, v.Far, v.FarPort = f.DPort, f.Src, f.SPort
		v.Down, v.Up = f.BytesOrig, f.BytesReply
	default:
		return flowView{}, false
	}
	return v, true
}

/* flows is /flows: the connections, with names, devices and rates; and
 * whether the kernel is counting, and whether names are being read. */
func (fw *flowWatch) flows(ctx context.Context, pl *pulse, now time.Time, most int) map[string]any {
	counting, starts := conntrack.Accounting()
	if !counting || !starts {
		// Switched off since, or the conntrack module loaded after this one started.
		conntrack.EnsureAccounting()
		counting, starts = conntrack.Accounting()
	}
	fw.mu.Lock()
	namesErr := fw.namesErr
	fw.mu.Unlock()
	names := "on"
	if namesErr != "" {
		names = namesErr
	}
	all, err := conntrack.ReadFlows()
	if err != nil {
		return map[string]any{"unavailable": err.Error(), "names": names}
	}
	var clients []clientView
	if pl != nil {
		clients = pl.clients()
	}
	nets := fw.networks(ctx)
	fw.mu.Lock()
	vpn := fw.vpn
	fw.mu.Unlock()
	out, sums := fw.annotateTop(all, nets, ownAddresses(), clients, now, most, vpn...)
	all = nil // what the kernel said is not needed past here; the GC may have it
	every := map[string]any{"total": sums.total, "devices": len(sums.devices)}
	if sums.rated {
		every["rate_down"], every["rate_up"] = sums.down, sums.up
	}
	return map[string]any{"flows": out, "all": every, "counting": counting, "starts": starts, "names": names,
		"named": fw.names.Len(), "at": now.Unix()}
}

/* flowsMost is how many connections /flows says, busiest first, when
 * asked for a limit (1.188.0); flowsMostMost the most it may be asked for.
 * A house with tens of thousands of connections had all of them listed,
 * twice a page-refresh, through two processes: the Network page reads a
 * list a person searches, and the busiest thousand is that list. What is
 * said of all of them -- how many, by how many devices, how fast -- is
 * counted over every one. */
const (
	flowsMost     = 1000
	flowsMostMost = 5000
)

// flowSums is what /flows says of every connection across the edge, kept or not.
type flowSums struct {
	total    int
	devices  map[string]bool
	down, up float64
	rated    bool
}

/* flowHeap holds the busiest connections seen so far, the least busy on
 * top -- the one the next busier connection replaces. Least busy: fewest
 * bytes, and of those, the newest (the list puts the oldest first). */
type flowHeap []flowView

func (h flowHeap) Len() int { return len(h) }
func (h flowHeap) Less(i, j int) bool {
	a, b := h[i].Down+h[i].Up, h[j].Down+h[j].Up
	if a != b {
		return a < b
	}
	return h[i].Start > h[j].Start
}
func (h flowHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *flowHeap) Push(x any)   { *h = append(*h, x.(flowView)) }
func (h *flowHeap) Pop() any {
	old := *h
	v := old[len(old)-1]
	*h = old[:len(old)-1]
	return v
}

/* annotate is the flows that cross the house's edge, as the page reads
 * them: the device's name and kind, the far end's name, the rates since
 * the last time, busiest first. */
func (fw *flowWatch) annotate(all []conntrack.Flow, nets []*net.IPNet, own []net.IP, clients []clientView, now time.Time, vpn ...*net.IPNet) []flowView {
	out, _ := fw.annotateTop(all, nets, own, clients, now, 0, vpn...)
	return out
}

/* annotateTop is annotate keeping only the most busiest (every one, when
 * most is 0), with what is said of all of them: kept in a heap as they are
 * read, so a long list is never held whole (1.188.0). Rates are worked out
 * for every connection, kept or not -- the next look needs them all. */
func (fw *flowWatch) annotateTop(all []conntrack.Flow, nets []*net.IPNet, own []net.IP, clients []clientView, now time.Time, most int, vpn ...*net.IPNet) ([]flowView, flowSums) {
	byAddr := map[string]linuxnetinfo.Client{}
	kinds := map[string]string{}
	for _, c := range clients {
		for _, a := range c.Addresses {
			byAddr[a.Addr] = c.Client
			if c.Device != nil {
				kinds[a.Addr] = c.Device.Kind
			}
		}
	}

	fw.mu.Lock()
	prev, since := fw.prev, now.Sub(fw.prevAt)
	next := make(map[uint32]prevCount, len(all))
	fw.mu.Unlock()

	sums := flowSums{devices: map[string]bool{}}
	keep := len(all)
	if most > 0 && most < keep {
		keep = most
	}
	out := make(flowHeap, 0, keep)
	for _, f := range all {
		v, ok := viewOf(f, nets, own, vpn...)
		if !ok {
			continue
		}
		if v.Device != "" {
			if c, ok := byAddr[v.Device]; ok {
				v.MAC, v.DeviceName = c.MAC, c.Name
			}
			v.Kind = kinds[v.Device]
		}
		if a, err := netip.ParseAddr(v.Far); err == nil {
			v.Name, _ = fw.names.Lookup(a, now)
		}
		if f.Counted && f.ID != 0 {
			next[f.ID] = prevCount{f.BytesOrig, f.BytesReply}
			if p, had := prev[f.ID]; had && since > 0 && since < time.Minute && f.BytesOrig >= p.orig && f.BytesReply >= p.reply {
				secs := since.Seconds()
				o, r := float64(f.BytesOrig-p.orig)/secs, float64(f.BytesReply-p.reply)/secs
				if v.Dir == "in" || (v.Dir == "self" && v.Far == f.Src) {
					v.RateDown, v.RateUp = &o, &r
				} else {
					v.RateDown, v.RateUp = &r, &o
				}
			}
		}
		sums.total++
		if v.Device != "" {
			sums.devices[v.Device] = true
		}
		if v.RateDown != nil {
			sums.down += *v.RateDown
			sums.up += *v.RateUp
			sums.rated = true
		}
		switch {
		case most <= 0 || len(out) < most:
			heap.Push(&out, v)
		case busier(v, out[0]):
			out[0] = v
			heap.Fix(&out, 0)
		}
	}
	fw.mu.Lock()
	fw.prev, fw.prevAt = next, now
	fw.mu.Unlock()

	// Busiest first, then the oldest: a list that does not shuffle while read.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Down+out[i].Up != out[j].Down+out[j].Up {
			return out[i].Down+out[i].Up > out[j].Down+out[j].Up
		}
		return out[i].Start < out[j].Start
	})
	return []flowView(out), sums
}

// busier says whether a is listed before b: more bytes, or as many and older.
func busier(a, b flowView) bool {
	if a.Down+a.Up != b.Down+b.Up {
		return a.Down+a.Up > b.Down+b.Up
	}
	return a.Start < b.Start
}

// handleFlows serves /flows.
func handleFlows(fw *flowWatch, pl *pulse) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		/* A limit when asked (the web tier asks for flowsMost), else every
		 * one, as before. */
		most := 0
		if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 {
			most = min(n, flowsMostMost)
		}
		writeJSON(w, http.StatusOK, fw.flows(r.Context(), pl, time.Now(), most))
	}
}

/* namesMost is how many names one /names may ask about: the blocks there
 * may be (the broker's BlocksMax). */
const namesMost = 256

/* addrsOf is /names: for each name asked (?name=...), the addresses the
 * house's devices were given for it lately -- what a far end blocked by
 * name stands for (1.157.0). */
func (fw *flowWatch) addrsOf(names []string, now time.Time) map[string][]string {
	out := map[string][]string{}
	for i, n := range names {
		if i >= namesMost {
			break
		}
		n = strings.TrimSuffix(strings.ToLower(n), ".")
		if n == "" {
			continue
		}
		addrs := []string{}
		for _, a := range fw.names.AddrsOf(n, now) {
			addrs = append(addrs, a.String())
		}
		out[n] = addrs
	}
	return out
}

// handleNames serves /names.
func handleNames(fw *flowWatch) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"names": fw.addrsOf(r.URL.Query()["name"], time.Now())})
	}
}
