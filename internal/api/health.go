package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"sort"
	"strings"
	"time"

	"panel/internal/cards"
	"panel/internal/netprobe"
	"panel/internal/store"
	"panel/internal/sysinfo"
)

/* A closer look (1.144.0; design/appliances.md, decisions 211-215):
 * "Everything at home is working" was the TCP probe to the gateway and
 * the paired panels. Now also: the line (loss and delay to the gateway
 * and two public addresses, kept by the net module), DNS, the cables (the
 * uplink and the home's network, and a port slower than it was), and the
 * machine itself (load, heat and a Pi's throttling and power, memory,
 * disks). Every 30 seconds; the household page says the worst in plain
 * words, an administrator sees every check with its figures (here and on
 * Home), and a problem's start and end are said on Activity. */

// The thresholds (decision 214).
const (
	healthLossPct     = 5.0
	healthDelayMs     = 150.0
	healthDNSFails    = 2
	healthHotC        = 80.0
	healthMemFreePct  = 5.0
	healthDiskFullPct = 90.0
	// healthLineMin is the echoes a target needs in its window before its figures count: a minute's.
	healthLineMin = 6
	// healthSlowForget: a port slower than its best for a week is taken to be its speed now.
	healthSlowForget = 7 * 24 * time.Hour
	// healthDNSName is looked up: what the machine's own updates need anyway.
	healthDNSName = "deb.debian.org"
)

// healthCheck is one check: what it measured, and -- not OK -- what is said of it.
type healthCheck struct {
	ID     string `json:"id"`
	Area   string `json:"area"` // internet, cables, machine
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Known  bool   `json:"known"`
	Figure string `json:"figure"`
	Level  string `json:"level,omitempty"` // warn or bad, when not OK
	Title  string `json:"title,omitempty"`
	Sub    string `json:"sub,omitempty"`
	// Short is the figure in a word or two, for Home's compact card (1.145.2): "0% lost", "2 ms", "41 °C".
	Short string `json:"short,omitempty"`
	// Start and End are what Activity says as it starts and ends; none for a cable, which the net module says itself.
	Start string `json:"-"`
	End   string `json:"-"`
}

type healthDNS struct {
	Known  bool
	Fails  int // in a row
	Ms     float64
	Server string
	Err    string
}

type speedSeen struct {
	Max int   `json:"max"`
	At  int64 `json:"at"` // when it was last at its best
}

// healthIn is what the checks are worked out from.
type healthIn struct {
	Now      time.Time
	Machine  string // "the router", "the machine"
	Line     *netprobe.Report
	Links    []netprobe.Link
	LinkKnow bool
	Speeds   map[string]speedSeen
	DNS      healthDNS
	Sys      *sysinfo.Report
	// Services are the panel's own, with their restarts in the last ten minutes (1.207.0).
	Services []serviceIn
	// Sharing is whether the devices' way out is there: NAT out of the uplink (1.208.0).
	Sharing *sharingIn
}

/* sharingIn is core.sharing.state (1.208.0): the operator's router had no
 * masquerade after a restart, and his devices no internet for it, while
 * the router's own pings -- which need none -- said all was well. */
type sharingIn struct {
	Uplink string
	NAT    *bool
}

/* The panel's own services (1.207.0): the operator's Isolated network's
 * DHCP restarted every three seconds for hours, and nothing said so. A
 * service failed, or restarted healthRestartsMax times or more in ten
 * minutes, is a problem -- said on Activity, and to who gets problems. */
const (
	healthRestartsMax    = 3
	healthRestartsWindow = 10 * time.Minute
)

type serviceIn struct {
	Unit, Words, Active, Sub, Last string
	Recent                         int // restarts in the window
}

type restartSample struct {
	At time.Time
	N  int
}

func speedWords(mbps int) string {
	if mbps >= 1000 && mbps%1000 == 0 {
		return fmt.Sprintf("%d Gb/s", mbps/1000)
	}
	if mbps >= 1000 {
		return fmt.Sprintf("%.1f Gb/s", float64(mbps)/1000)
	}
	return fmt.Sprintf("%d Mb/s", mbps)
}

func pctWords(p float64) string {
	if p < 1 && p > 0 {
		return "under 1%"
	}
	return fmt.Sprintf("%.0f%%", math.Round(p))
}

// evaluateHealth is every check, in order: the internet, the cables, the machine.
func evaluateHealth(in healthIn) []healthCheck {
	var out []healthCheck
	M := strings.ToUpper(in.Machine[:1]) + in.Machine[1:]

	// The line: the better of the two public addresses is the internet's figure.
	loss := healthCheck{ID: "loss", Area: "internet", Name: "Packet loss", OK: true}
	delay := healthCheck{ID: "delay", Area: "internet", Name: "Delay", OK: true}
	if in.Line != nil && in.Line.Unavailable != "" {
		loss.Figure, delay.Figure = "cannot be measured here: "+in.Line.Unavailable, "cannot be measured here"
	} else if in.Line != nil {
		var gw *netprobe.Stats
		best, bestDelay := -1.0, -1.0
		var parts []string
		allLost, publicSeen := true, 0
		for i := range in.Line.Targets {
			t := in.Line.Targets[i]
			if t.Sent < healthLineMin {
				continue
			}
			if t.Role == "gateway" {
				gw = &in.Line.Targets[i]
				continue
			}
			publicSeen++
			parts = append(parts, t.Addr+" "+pctWords(t.LossPct))
			if best < 0 || t.LossPct < best {
				best = t.LossPct
			}
			if t.Lost < t.Sent {
				allLost = false
				if bestDelay < 0 || t.AvgMs < bestDelay {
					bestDelay = t.AvgMs
				}
			}
		}
		if gw != nil {
			parts = append(parts, "gateway "+pctWords(gw.LossPct))
		}
		if publicSeen > 0 {
			loss.Known, loss.Figure = true, strings.Join(parts, ", ")+" lost, over 5 minutes"
			loss.Short = pctWords(best) + " lost"
			switch {
			case allLost && gw != nil && gw.Lost < gw.Sent:
				loss.OK, loss.Level = false, cards.LevelBad
				loss.Title = "The internet isn't working"
				loss.Sub = "Your provider's equipment answers, but nothing beyond it does."
				loss.Start, loss.End = "The internet stopped answering beyond the provider", "The internet answers again"
			case allLost:
				loss.OK, loss.Level = false, cards.LevelBad
				loss.Title = "The internet isn't working"
				loss.Sub = "Nothing outside answers."
				loss.Start, loss.End = "The internet stopped answering", "The internet answers again"
			case best >= healthLossPct:
				loss.OK, loss.Level = false, cards.LevelWarn
				loss.Title = "The internet is unstable"
				loss.Sub = "Some of what is sent is lost (" + pctWords(best) + "). Video calls and games may stutter."
				if gw != nil && gw.LossPct >= healthLossPct {
					loss.Sub += " It is lost on the way to your provider already."
				}
				loss.Start, loss.End = "The internet is losing packets ("+pctWords(best)+")", "The internet is steady again"
			}
		}
		if bestDelay >= 0 {
			delay.Known, delay.Figure = true, fmt.Sprintf("%.0f ms", bestDelay)
			delay.Short = delay.Figure
			if gw != nil && gw.Lost < gw.Sent {
				delay.Figure += fmt.Sprintf(" (gateway %.0f ms)", gw.AvgMs)
			}
			if bestDelay >= healthDelayMs { // a line lost altogether has no delay to speak of
				delay.OK, delay.Level = false, cards.LevelWarn
				delay.Title = "The internet is slow to answer"
				delay.Sub = fmt.Sprintf("Answers take %.0f ms; pages and calls may lag.", bestDelay)
				delay.Start, delay.End = fmt.Sprintf("The internet is slow to answer (%.0f ms)", bestDelay), "The internet answers quickly again"
			}
		}
	}
	out = append(out, loss, delay)

	dns := healthCheck{ID: "dns", Area: "internet", Name: "DNS", OK: true, Known: in.DNS.Known}
	if in.DNS.Known {
		if in.DNS.Fails == 0 {
			dns.Figure = fmt.Sprintf("%s answered in %.0f ms (%s)", healthDNSName, in.DNS.Ms, in.DNS.Server)
		} else {
			times := "once"
			if in.DNS.Fails > 1 {
				times = fmt.Sprintf("%d times in a row", in.DNS.Fails)
			}
			dns.Figure = fmt.Sprintf("%s, %s, asking %s", in.DNS.Err, times, in.DNS.Server)
		}
		if in.DNS.Fails >= healthDNSFails {
			dns.OK, dns.Level = false, cards.LevelBad
			dns.Title = "Websites may not open"
			dns.Sub = M + " cannot look names up right now."
			dns.Start, dns.End = "DNS isn't answering", "DNS answers again"
		}
	}
	out = append(out, dns)

	// The cables.
	for _, l := range in.Links {
		c := healthCheck{ID: "link:" + l.Name, Area: "cables", OK: true, Known: in.LinkKnow}
		if l.Role == "wan" {
			c.Name = "Uplink cable (" + l.Name + ")"
		} else {
			c.Name = "Home network cable (" + l.Name + ")"
		}
		switch {
		case !l.Up:
			c.OK, c.Figure = false, "no carrier"
			if l.Role == "wan" {
				c.Level, c.Title, c.Sub = cards.LevelBad, "The internet cable is out", "The cable between "+in.Machine+" and the modem isn't connected."
			} else {
				c.Level, c.Title, c.Sub = cards.LevelWarn, "A cable at "+in.Machine+" is out", "The home network's cable ("+l.Name+") isn't connected."
			}
		case l.SpeedMbps > 0:
			c.Figure = "connected at " + speedWords(l.SpeedMbps)
			if seen, ok := in.Speeds[l.Name]; ok && seen.Max > l.SpeedMbps && in.Now.Sub(time.Unix(seen.At, 0)) < healthSlowForget {
				c.OK, c.Level = false, cards.LevelWarn
				c.Figure += ", " + speedWords(seen.Max) + " before"
				c.Title = "A cable is running slowly"
				what := "The uplink"
				if l.Role == "lan" {
					what = "The home network"
				}
				c.Sub = what + " connected at " + speedWords(l.SpeedMbps) + ", slower than its " + speedWords(seen.Max) + " before. Try another cable."
				c.Start = l.Name + " connected at " + speedWords(l.SpeedMbps) + ", slower than its " + speedWords(seen.Max) + " before"
				c.End = l.Name + " is back at " + speedWords(seen.Max)
			}
		default:
			c.Figure = "connected"
		}
		out = append(out, c)
	}

	// The devices' way out: the connection shared (1.208.0).
	if sh := in.Sharing; sh != nil && sh.Uplink != "" {
		c := healthCheck{ID: "sharing", Area: "internet", Name: "Sharing the connection", OK: true, Known: sh.NAT != nil,
			Figure: "NAT out of " + sh.Uplink}
		if sh.NAT != nil && !*sh.NAT {
			c.OK, c.Level = false, cards.LevelBad
			c.Figure = "no NAT out of " + sh.Uplink
			c.Title = "Your devices can't reach the internet"
			c.Sub = "The connection isn't shared: the firewall has no NAT out of " + sh.Uplink + ". The router itself is online. Panel puts it back within half a minute."
			c.Start, c.End = "Your devices lost the internet: the connection isn't shared (no NAT out of "+sh.Uplink+")", "The connection is shared again"
		}
		out = append(out, c)
	}

	// The panel's own services.
	for _, sv := range in.Services {
		c := healthCheck{ID: "service:" + sv.Unit, Area: "machine", Name: sv.Words, OK: true, Known: true, Figure: sv.Active}
		if sv.Sub != "" && sv.Sub != sv.Active {
			c.Figure += " (" + sv.Sub + ")"
		}
		if sv.Recent > 0 {
			c.Figure += fmt.Sprintf(", restarted %d %s in ten minutes", sv.Recent, plural(sv.Recent, "time", "times"))
		}
		said := ""
		if sv.Last != "" {
			said = " It said: “" + sv.Last + "”"
		}
		switch {
		case sv.Active == "failed":
			c.OK, c.Level = false, cards.LevelBad
			c.Title = sv.Words + " has stopped"
			c.Sub = "It failed and isn't running." + said
			c.Start, c.End = sv.Words+" stopped: it failed", sv.Words+" runs again"
		case sv.Recent >= healthRestartsMax:
			c.OK, c.Level = false, cards.LevelBad
			c.Title = sv.Words + " keeps failing"
			c.Sub = fmt.Sprintf("It has restarted %d times in ten minutes.", sv.Recent) + said
			c.Start, c.End = fmt.Sprintf("%s keeps failing (%d restarts in ten minutes)", sv.Words, sv.Recent), sv.Words+" runs steadily again"
		}
		out = append(out, c)
	}

	// The machine.
	if s := in.Sys; s != nil {
		if len(s.Load) == 3 && s.Host.NCPU > 0 {
			c := healthCheck{ID: "load", Area: "machine", Name: "Load", OK: true, Known: true,
				Figure: fmt.Sprintf("%.2f over 15 minutes, %d cores", s.Load[2], s.Host.NCPU)}
			if s.Load[2] > float64(s.Host.NCPU) {
				c.OK, c.Level = false, cards.LevelWarn
				c.Title, c.Sub = M+" is very busy", "It has had more work than it can do for a while; things may be slow."
				c.Start = fmt.Sprintf("%s is overloaded (load %.1f on %d cores)", M, s.Load[2], s.Host.NCPU)
				c.End = M + "'s load is normal again"
			}
			out = append(out, c)
		}
		if se := s.Sensors; se != nil {
			if se.Celsius != nil || se.Throttled != nil {
				c := healthCheck{ID: "heat", Area: "machine", Name: "Temperature", OK: true, Known: true}
				hot := ""
				if se.Celsius != nil {
					c.Figure = fmt.Sprintf("%.0f °C", *se.Celsius)
					c.Short = c.Figure
					if *se.Celsius >= healthHotC {
						hot = fmt.Sprintf("It is at %.0f °C", *se.Celsius)
					}
				}
				if th := se.Throttled; th != nil && (th.Throttled || th.SoftLimit || th.Capped) {
					c.Figure = strings.TrimPrefix(c.Figure+", slowed down by its firmware", ", ")
					if hot == "" {
						hot = "Its firmware is slowing it down to keep it cool"
					}
				}
				if hot != "" {
					c.OK, c.Level = false, cards.LevelWarn
					c.Title, c.Sub = M+" is running hot", hot+"; give it some air."
					c.Start, c.End = M+" is running hot ("+c.Figure+")", M+" has cooled down"
				}
				out = append(out, c)
			}
			if th := se.Throttled; th != nil {
				c := healthCheck{ID: "power", Area: "machine", Name: "Power", OK: !th.UnderVoltage, Known: true, Figure: "steady"}
				if th.UnderVoltage {
					c.Level, c.Figure = cards.LevelWarn, "under-voltage ("+th.Raw+")"
					c.Title, c.Sub = M+"'s power supply is too weak", "It is getting too little power; use the supply made for it."
					c.Start, c.End = "Under-voltage: "+in.Machine+"'s power supply is too weak", "The power is steady again"
				}
				out = append(out, c)
			}
		}
		if m := s.Memory; m != nil && m.TotalBytes > 0 {
			free := 100 - m.UsedPct
			c := healthCheck{ID: "memory", Area: "machine", Name: "Memory", OK: true, Known: true, Figure: pctWords(free) + " free"}
			if free < healthMemFreePct {
				c.OK, c.Level = false, cards.LevelWarn
				c.Title, c.Sub = M+" is almost out of memory", "Only "+pctWords(free)+" is free; things may stop working."
				c.Start, c.End = M+" is almost out of memory ("+pctWords(free)+" free)", M+" has memory to spare again"
			}
			out = append(out, c)
		}
		disks := append([]sysinfo.Disk{}, s.Disks...)
		sort.Slice(disks, func(i, j int) bool { return disks[i].MountPoint < disks[j].MountPoint })
		for _, d := range disks {
			c := healthCheck{ID: "disk:" + d.MountPoint, Area: "machine", Name: "Storage " + d.MountPoint, OK: true, Known: true,
				Figure: pctWords(d.UsedPct) + " full"}
			if d.ReadOnly {
				c.Figure += ", read-only"
			}
			if d.Errors > 0 {
				c.Figure += fmt.Sprintf(", %d %s", d.Errors, plural(d.Errors, "error", "errors"))
			}
			/* A failing disk (1.165.0, decision 279) before a full one: the
			 * kernel makes the machine's own disk read-only when it can no
			 * longer trust it, and nothing can be saved or upgraded then. */
			switch {
			case d.ReadOnly && ownMount(d.MountPoint):
				c.OK, c.Level = false, cards.LevelBad
				c.Title = M + "'s storage has gone read-only"
				c.Sub = "Nothing can be saved and no upgrade can be put in. This is usually a failing SD card or disk: " +
					"restart " + in.Machine + ", and if it happens again, replace the card and restore a backup."
				c.Start, c.End = M+"'s storage went read-only ("+d.MountPoint+")", d.MountPoint+" can be written to again"
			case d.ReadOnly:
				c.OK, c.Level = false, cards.LevelWarn
				c.Title, c.Sub = d.MountPoint+" is read-only", "Nothing can be saved on it."
				c.Start, c.End = d.MountPoint+" went read-only", d.MountPoint+" can be written to again"
			case d.Errors > 0:
				c.OK, c.Level = false, cards.LevelWarn
				c.Title = M + "'s storage has had errors"
				c.Sub = fmt.Sprintf("The file system on %s has counted %d %s, the last %s. A failing SD card or disk does this: "+
					"take a backup, and replace it before it goes read-only.", d.MountPoint, d.Errors, plural(d.Errors, "error", "errors"),
					whenWords(in.Now, d.LastError))
				c.Start, c.End = fmt.Sprintf("Errors on %s (%d)", d.MountPoint, d.Errors), d.MountPoint+" has no errors now"
			case d.UsedPct >= healthDiskFullPct:
				c.OK, c.Level = false, cards.LevelWarn
				c.Title, c.Sub = M+"'s storage is almost full", d.MountPoint+" is "+pctWords(d.UsedPct)+" full."
				c.Start, c.End = d.MountPoint+" is "+pctWords(d.UsedPct)+" full", d.MountPoint+" has room again"
			}
			out = append(out, c)
		}
	}
	return out
}

/* ownMount says a filesystem holds the machine's own system or the
 * panel's state, so read-only there is the machine failing, not a choice. */
func ownMount(m string) bool {
	if m == "/" {
		return true
	}
	for _, p := range []string{"/usr/local/sbin", "/var/db/panel", "/etc"} {
		if strings.HasPrefix(p+"/", m+"/") {
			return true
		}
	}
	return false
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// whenWords: "today at 14:02", or "on 9 Oct 2026"; "at a time not recorded" for none.
func whenWords(now time.Time, unix int64) string {
	if unix <= 0 {
		return "at a time not recorded"
	}
	t := time.Unix(unix, 0).In(now.Location())
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return "today at " + t.Format("15:04")
	}
	return "on " + t.Format("2 Jan 2006")
}

// healthProblems is the checks not OK, the bad before the warnings, in their order otherwise.
func healthProblems(checks []healthCheck) []healthCheck {
	var bad, warn []healthCheck
	for _, c := range checks {
		switch {
		case c.OK:
		case c.Level == cards.LevelBad:
			bad = append(bad, c)
		default:
			warn = append(warn, c)
		}
	}
	return append(bad, warn...)
}

/* healthTrack is what the tick remembers between looks: which problems
 * have been said started, and how many looks each has been fine since --
 * one is said ended after two, so a figure on its line is not a start and
 * an end every half minute. Kept in household state, so a restart does
 * not say them again. */
type healthTrack struct {
	Open map[string]string `json:"open"` // id -> its End words
	Fine map[string]int    `json:"fine"`
}

const (
	healthTrackKV  = "health.track"
	healthSpeedsKV = "health.speeds"
	healthFineEnds = 2
)

// healthMoments is what Activity says this look, and the track after it.
func healthMoments(tr healthTrack, checks []healthCheck) (said []store.Moment, next healthTrack) {
	next = healthTrack{Open: map[string]string{}, Fine: map[string]int{}}
	// A check that is gone (a disk unmounted, a port removed) ends without a word.
	for _, c := range checks {
		end, open := tr.Open[c.ID]
		switch {
		case !c.OK:
			if !open && c.Start != "" {
				said = append(said, store.Moment{Source: "core", Kind: "health", Level: c.Level, Text: c.Start, Link: "household"})
			}
			if c.Start != "" {
				next.Open[c.ID] = c.End
			}
		case open:
			if n := tr.Fine[c.ID] + 1; n >= healthFineEnds {
				if end != "" {
					said = append(said, store.Moment{Source: "core", Kind: "health", Level: cards.LevelGood, Text: end, Link: "household"})
				}
			} else {
				next.Open[c.ID], next.Fine[c.ID] = end, n
			}
		}
	}
	return said, next
}

// healthNow is the last look, for the pages.
func (s *Server) healthNow() []healthCheck {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	return append([]healthCheck(nil), s.healthLast...)
}

func (s *Server) healthEvery() time.Duration {
	if s.cfg.HealthEvery > 0 {
		return s.cfg.HealthEvery
	}
	return 30 * time.Second
}

func (s *Server) machineWord(ctx context.Context) string {
	if m, ok := s.cfg.Modules.Get("router"); ok && m.Enabled {
		return "the router"
	}
	return "the machine"
}

/* lookUpName is the DNS check: deb.debian.org asked of the router's own
 * DNS -- dnsmasq, which the home's devices ask -- or, on a machine that
 * routes nobody, of its own resolver.
 *
 * Of 127.0.0.1, not of the router's address on the home network, as
 * 1.144.0 did (1.144.1, the operator's "no answer 13 time(s) in a row from
 * 192.168.50.1"): a question from this machine to its own LAN address
 * arrives on lo, from that address, and the firewall's input chain lets
 * DNS in only on the LAN interface and lo only from 127.0.0.0/8 -- so it
 * was dropped, while every device was answered. dnsmasq binds loopback as
 * well (bind-dynamic), and 127.0.0.1 is let in. */
func (s *Server) lookUpName(ctx context.Context) (float64, string, error) {
	server := "this machine's resolver"
	if s.machineWord(ctx) == "the router" {
		server = "127.0.0.1"
	}
	look := s.cfg.LookUp
	if look == nil {
		look = lookUpWith
	}
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	start := time.Now()
	err := look(c, server, healthDNSName)
	return float64(time.Since(start).Microseconds()) / 1000, server, err
}

/* lookUpWith asks server -- an address, an address and port, or this
 * machine's resolver -- for name's addresses. Its failure in a few words:
 * Go's own says "lookup x on <resolv.conf's server>: dial udp <the
 * server asked>", naming two servers for one question. */
func lookUpWith(ctx context.Context, server, name string) error {
	r := net.DefaultResolver
	addr := ""
	if ip := net.ParseIP(server); ip != nil {
		addr = net.JoinHostPort(server, "53")
	} else if h, _, err := net.SplitHostPort(server); err == nil && net.ParseIP(h) != nil {
		addr = server
	}
	if addr != "" {
		r = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "udp", addr)
		}}
	}
	got, err := r.LookupHost(ctx, name)
	var dnsErr *net.DNSError
	switch {
	case errors.As(err, &dnsErr) && dnsErr.IsTimeout:
		return errors.New("no answer")
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		return errors.New(name + " is not known")
	case errors.As(err, &dnsErr):
		return errors.New(dnsErr.Err)
	case err == nil && len(got) == 0:
		return fmt.Errorf("no address for %s", name)
	}
	return err
}

/* healthTick is a look: the line and the cables from the net module, the
 * machine from the sys module, DNS asked here; the checks worked out,
 * kept for the pages, and their starts and ends said. */
func (s *Server) healthTick(ctx context.Context) {
	s.healthRun.Lock()
	defer s.healthRun.Unlock()
	now := s.now()
	in := healthIn{Now: now, Machine: s.machineWord(ctx)}
	var line struct {
		Line  netprobe.Report  `json:"line"`
		Links *[]netprobe.Link `json:"links"`
	}
	if err := s.moduleGetAs(ctx, "net", "/line", "net.access", &line); err == nil {
		in.Line = &line.Line
		if line.Links != nil {
			in.Links, in.LinkKnow = *line.Links, true
		}
	}
	var sys sysinfo.Report
	if err := s.moduleGetAs(ctx, "sys", "/overview", "sys.access", &sys); err == nil {
		in.Sys = &sys
	}

	in.Services = s.servicesIn(ctx, now)
	in.Sharing = s.sharingIn(ctx)

	ms, server, err := s.lookUpName(ctx)
	s.healthMu.Lock()
	in.DNS = healthDNS{Known: true, Ms: ms, Server: server}
	if err != nil {
		s.healthDNSFails++
		in.DNS.Err = err.Error()
	} else {
		s.healthDNSFails = 0
	}
	in.DNS.Fails = s.healthDNSFails
	s.healthMu.Unlock()

	// Each port's best speed, forgotten after a week below it.
	speeds := map[string]speedSeen{}
	if v, _ := s.cfg.Store.HouseholdGet(ctx, healthSpeedsKV); v != "" {
		json.Unmarshal([]byte(v), &speeds)
	}
	in.Speeds = speeds
	checks := evaluateHealth(in)
	changed := false
	for _, l := range in.Links {
		if !l.Up || l.SpeedMbps <= 0 {
			continue
		}
		seen, ok := speeds[l.Name]
		switch {
		case !ok || l.SpeedMbps >= seen.Max || now.Sub(time.Unix(seen.At, 0)) >= healthSlowForget:
			speeds[l.Name] = speedSeen{Max: l.SpeedMbps, At: now.Unix()}
			changed = changed || !ok || seen.Max != l.SpeedMbps || now.Sub(time.Unix(seen.At, 0)) > time.Hour
		}
	}
	if changed {
		b, _ := json.Marshal(speeds)
		s.cfg.Store.HouseholdSet(ctx, healthSpeedsKV, string(b))
	}

	var tr healthTrack
	if v, _ := s.cfg.Store.HouseholdGet(ctx, healthTrackKV); v != "" {
		json.Unmarshal([]byte(v), &tr)
	}
	said, next := healthMoments(tr, checks)
	b, _ := json.Marshal(next)
	if string(b) != func() string { o, _ := json.Marshal(tr); return string(o) }() {
		s.cfg.Store.HouseholdSet(ctx, healthTrackKV, string(b))
	}
	for _, m := range said {
		s.addMoment(ctx, m)
	}
	s.healthMu.Lock()
	s.healthLast = checks
	s.healthMu.Unlock()
}

/* sharingIn reads core.sharing.state; nil when it can't be read, or the
 * machine shares nothing. A putting back the broker's watch did since the
 * last look is said on Activity -- and so to who gets problems -- even when
 * it was quicker than this check: half a minute without the internet is a
 * drop somebody noticed. */
func (s *Server) sharingIn(ctx context.Context) *sharingIn {
	if s.cfg.Broker == nil {
		return nil
	}
	var got struct {
		Sharing     bool   `json:"sharing"`
		Uplink      string `json:"uplink"`
		NAT         *bool  `json:"nat"`
		Pending     bool   `json:"pending"`
		RestoredAt  int64  `json:"restored_at"`
		RestoredWhy string `json:"restored_why"`
	}
	if err := s.cfg.Broker.Call(ctx, "core.sharing.state", map[string]any{}, actorFor("health"), &got); err != nil {
		return nil
	}
	s.healthMu.Lock()
	seen := s.healthSharingAt
	s.healthSharingAt = got.RestoredAt
	s.healthMu.Unlock()
	// New since the last look; at the panel's own start, only if recent.
	if fresh := got.RestoredAt != 0 && got.RestoredAt != seen; fresh && (seen != 0 || s.now().Unix()-got.RestoredAt < 300) {
		s.addMoment(ctx, store.Moment{Source: "core", Kind: "health", Level: cards.LevelWarn,
			Text: "Panel put the shared connection back", Detail: upFirst(got.RestoredWhy) + ": your devices had no internet until then.",
			Link: "household", Dedupe: fmt.Sprintf("sharing-%d", got.RestoredAt)})
	}
	// While a firewall change waits to be confirmed, what's loaded is that change: not judged.
	if !got.Sharing || got.Pending {
		return nil
	}
	return &sharingIn{Uplink: got.Uplink, NAT: got.NAT}
}

/* servicesIn reads the panel's services from the broker, with each one's
 * restarts in the last ten minutes: systemd counts them since the unit
 * started, so the count now less the oldest within the window. A unit
 * started anew (its count smaller) starts again from its count. */
func (s *Server) servicesIn(ctx context.Context, now time.Time) []serviceIn {
	if s.cfg.Broker == nil {
		return nil
	}
	var got struct {
		Services []struct {
			Unit     string `json:"unit"`
			Words    string `json:"words"`
			Loaded   bool   `json:"loaded"`
			Active   string `json:"active"`
			Sub      string `json:"sub"`
			Restarts int    `json:"restarts"`
			Last     string `json:"last"`
		} `json:"services"`
	}
	if err := s.cfg.Broker.Call(ctx, "core.services.state", map[string]any{}, actorFor("health"), &got); err != nil {
		return nil
	}
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	if s.healthRestarts == nil {
		s.healthRestarts = map[string][]restartSample{}
	}
	var out []serviceIn
	for _, sv := range got.Services {
		if !sv.Loaded {
			delete(s.healthRestarts, sv.Unit)
			continue
		}
		hist := s.healthRestarts[sv.Unit]
		if n := len(hist); n > 0 && sv.Restarts < hist[n-1].N {
			hist = nil // the unit started anew: its count from nothing
		}
		hist = append(hist, restartSample{At: now, N: sv.Restarts})
		for len(hist) > 1 && now.Sub(hist[0].At) > healthRestartsWindow {
			hist = hist[1:]
		}
		s.healthRestarts[sv.Unit] = hist
		// Inactive is a service stopped on purpose (Unbound while dnsmasq answers): not watched.
		if sv.Active == "inactive" {
			continue
		}
		out = append(out, serviceIn{Unit: sv.Unit, Words: sv.Words, Active: sv.Active, Sub: sv.Sub, Last: sv.Last,
			Recent: sv.Restarts - hist[0].N})
	}
	return out
}

// healthCard is Home's Health card for an administrator: the problems first, then the rest.
func healthCard(checks []healthCheck) cards.Card {
	c := cards.Card{Type: cards.TypeList, Level: cards.LevelGood, List: &cards.List{Rows: []cards.Row{}}}
	if len(checks) == 0 {
		c.List.Empty = "Not looked at yet."
		return c
	}
	/* Compact when all is well (1.145.2, decision 221): the problems as
	 * rows, the line's loss and delay and the temperature as one line of
	 * figures (a figure that is a problem is its row instead), and every
	 * check behind "Show all", in a drawer. It listed every check, ten
	 * rows saying what the line at the top of Home already said. */
	probs := healthProblems(checks)
	if len(probs) > 0 {
		c.Level, c.Msg = probs[0].Level, probs[0].Title
		if len(probs) > 1 {
			c.Note = fmt.Sprintf("%d problems", len(probs))
		} else {
			c.Note = "1 problem"
		}
	} else {
		c.Note = fmt.Sprintf("all %d fine", len(checks))
	}
	row := func(h healthCheck) cards.Row {
		r := cards.Row{Name: h.Name, Detail: h.Figure, Link: "household"}
		if !h.OK {
			r.Level = h.Level
			r.Detail = h.Title + " · " + h.Figure
		} else if !h.Known && h.Figure == "" {
			r.Detail = "not measured yet"
		}
		return r
	}
	for _, p := range probs {
		c.List.Rows = append(c.List.Rows, row(p))
		c.List.More = append(c.List.More, row(p))
	}
	for _, h := range checks {
		if h.OK {
			c.List.More = append(c.List.More, row(h))
		}
	}
	for _, id := range []string{"loss", "delay", "heat"} {
		for _, h := range checks {
			if h.ID == id && h.OK && h.Known && h.Short != "" {
				c.List.Figures = append(c.List.Figures, h.Short)
			}
		}
	}
	if len(probs) == 0 && len(c.List.Figures) == 0 {
		c.List.Empty = fmt.Sprintf("All %d checks are fine.", len(checks))
	}
	return c
}
