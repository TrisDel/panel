package main

import (
	"net"
	"sync"
	"time"

	"panel/internal/linuxnetinfo"
)

/* Asking a quiet device whether it is still there (1.199.9).
 *
 * The operator, away from home for an hour: "Panel says 11 devices online,
 * but not possible. It says my phone is online but quiet." A device is
 * online when the kernel's neighbour table has it, and the kernel keeps a
 * STALE entry -- one it has not heard from lately -- until the table is
 * big enough to collect, which a home's never is. Nothing sent to the
 * phone, so nothing found out it had gone.
 *
 * So each reading, a device STALE for a minute or more gets one UDP packet
 * to the discard port. Sending it is what makes the kernel check: STALE,
 * then DELAY, then three unicast ARP (or neighbour solicitation) probes. A
 * device that is there answers them -- a sleeping phone too, its Wi-Fi
 * wakes for them -- and is REACHABLE again; one that has gone does not,
 * and the entry is FAILED: off the list, and the "left" event follows from
 * netwatch as it does for any entry that goes. The packet itself is
 * dropped by whoever gets it; nothing listens on port 9.
 *
 * At most one each probeEvery a device, so a phone that dozes costs a
 * packet every two minutes. */

const probeEvery = 2 * time.Minute

type prober struct {
	mu   sync.Mutex
	last map[string]time.Time
	now  func() time.Time
	send func(addr, iface string) error
}

var stillThere = &prober{last: map[string]time.Time{}, now: time.Now, send: udpPoke}

// probe asks each LAN device gone quiet whether it is still there.
func (p *prober) probe(neigh []linuxnetinfo.Neighbor, facts []linuxnetinfo.Fact) {
	lan := map[string]bool{}
	for _, f := range facts {
		if f.Role == linuxnetinfo.Lan {
			lan[f.Interface] = true
		}
	}
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := map[string]bool{}
	for _, n := range neigh {
		if !lan[n.Interface] || !n.NeedsProbe() {
			continue
		}
		key := n.Interface + "|" + n.Addr
		seen[key] = true
		if t, ok := p.last[key]; ok && now.Sub(t) < probeEvery {
			continue
		}
		p.last[key] = now
		_ = p.send(n.Addr, n.Interface)
	}
	// Forget what is no longer quiet, so the map stays the size of the table.
	for k := range p.last {
		if !seen[k] {
			delete(p.last, k)
		}
	}
}

// udpPoke sends one byte to addr's discard port, out of iface for a link-local address.
func udpPoke(addr, iface string) error {
	ip := net.ParseIP(addr)
	if ip == nil {
		return nil
	}
	to := &net.UDPAddr{IP: ip, Port: 9}
	if ip.IsLinkLocalUnicast() {
		to.Zone = iface
	}
	c, err := net.DialUDP("udp", nil, to)
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.Write([]byte{0})
	return err
}
