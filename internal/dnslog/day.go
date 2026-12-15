package dnslog

import (
	"bytes"
	"io"
	"net/netip"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

/* Day is today's lookups, counted from the log as it grows: how many were
 * asked, how many blocked, which names were blocked most and by whom, and
 * which devices asked most. Bounded, whatever the house asks. */
type Day struct {
	// Started is when the panel started this log, and why; zero for a log it did not.
	Started time.Time
	Why     string
	// First is the clock time of the log's first line ("06:12"), as dnsmasq wrote it.
	First string

	Questions int
	Blocked   int

	blocked map[string]*named // name -> how often, by whom
	asking  map[string]int    // client -> questions
	lastAsk map[string]string // name -> the client that last asked it
	lines   int               // lines read, for First
}

type named struct {
	n  int
	by map[string]int
}

const (
	// Bounds: names blocked kept, devices kept, names remembered for who asked.
	mostNames   = 10000
	mostClients = 2000
	mostAsks    = 20000
)

// NameCount is a blocked name, how often, and who asked it most.
type NameCount struct {
	Name string        `json:"name"`
	N    int           `json:"n"`
	By   []ClientCount `json:"by"`
}

// ClientCount is a device, by its address, and how often.
type ClientCount struct {
	Client string `json:"client"`
	N      int    `json:"n"`
}

func (d *Day) init() {
	if d.blocked == nil {
		d.blocked = map[string]*named{}
		d.asking = map[string]int{}
		d.lastAsk = map[string]string{}
	}
}

/* Feed counts whole lines. dnsmasq's shape:
 *
 *	Oct  9 06:12:01 dnsmasq[812]: query[A] doubleclick.net from 192.168.50.72
 *	Oct  9 06:12:01 dnsmasq[812]: config doubleclick.net is NXDOMAIN
 *
 * A name the blocklist answers is "config ... is NXDOMAIN" (the same test
 * as dnsmasqstats.CountBlocked); who asked it is whoever asked it last. */
func (d *Day) Feed(text string) {
	d.init()
	for _, line := range strings.Split(text, "\n") {
		if line == "" {
			continue
		}
		d.lines++
		if d.lines == 1 && len(line) >= 15 && line[9] == ':' {
			d.First = line[7:12]
		}
		if d.lines <= markerLines {
			if t, why, ok := ParseMarker(line); ok {
				d.Started, d.Why = t, why
			}
		}
		if _, info, ok := strings.Cut(line, "] info: "); ok && strings.Contains(line, " unbound[") {
			d.unbound(info)
			continue
		}
		_, rest, ok := strings.Cut(line, "]: ")
		if !ok {
			continue
		}
		switch {
		case strings.HasPrefix(rest, "query["):
			_, q, _ := strings.Cut(rest, "] ")
			name, client, ok := strings.Cut(q, " from ")
			if !ok {
				continue
			}
			d.asked(strings.ToLower(name), client)
		case strings.HasPrefix(rest, "config ") && strings.HasSuffix(rest, " is NXDOMAIN"):
			name := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(rest, "config "), " is NXDOMAIN"))
			d.blockedBy(name, d.lastAsk[name])
		}
	}
}

/* unbound counts one of Unbound's lines (1.201.0), with log-time-ascii --
 * the same clock as dnsmasq's at the start of the line:
 *
 *	Oct 29 06:12:01 unbound[812:0] info: 192.168.50.72 doubleclick.net. A IN
 *	Oct 29 06:12:01 unbound[812:1] info: rpz: applied [blocklist] doubleclick.net. rpz-nxdomain 192.168.50.72@41234 doubleclick.net. A IN
 *
 * info is what follows "info: ". The blocked line names who asked itself. */
func (d *Day) unbound(info string) {
	if r, ok := strings.CutPrefix(info, "rpz: applied ["); ok {
		f := strings.Fields(r)
		// "blocklist]" name action client@port qname type class
		if len(f) >= 4 {
			client, _, _ := strings.Cut(f[3], "@")
			d.blockedBy(strings.ToLower(strings.TrimSuffix(f[1], ".")), client)
		}
		return
	}
	if f := strings.Fields(info); len(f) == 4 && f[3] == "IN" && strings.HasSuffix(f[1], ".") && isAddr(f[0]) {
		d.asked(strings.ToLower(strings.TrimSuffix(f[1], ".")), f[0])
	}
}

// asked counts a question: name, by client.
func (d *Day) asked(name, client string) {
	d.Questions++
	if _, had := d.asking[client]; had || len(d.asking) < mostClients {
		d.asking[client]++
	}
	if len(d.lastAsk) >= mostAsks {
		d.lastAsk = map[string]string{}
	}
	d.lastAsk[name] = client
}

// blockedBy counts a blocked answer: name, for client ("" not known).
func (d *Day) blockedBy(name, client string) {
	d.Blocked++
	e := d.blocked[name]
	if e == nil {
		if len(d.blocked) >= mostNames {
			return
		}
		e = &named{by: map[string]int{}}
		d.blocked[name] = e
	}
	e.n++
	if client != "" {
		e.by[client]++
	}
}

// isAddr says whether s is an IP address.
func isAddr(s string) bool {
	_, err := netip.ParseAddr(s)
	return err == nil
}

// TopBlocked is the names blocked most, at most n, each with its three who asked most.
func (d *Day) TopBlocked(n int) []NameCount {
	out := make([]NameCount, 0, len(d.blocked))
	for name, e := range d.blocked {
		out = append(out, NameCount{Name: name, N: e.n, By: top(e.by, 3)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].N != out[j].N {
			return out[i].N > out[j].N
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// Asking is the devices that asked most, at most n.
func (d *Day) Asking(n int) []ClientCount { return top(d.asking, n) }

func top(m map[string]int, n int) []ClientCount {
	out := make([]ClientCount, 0, len(m))
	for c, k := range m {
		out = append(out, ClientCount{Client: c, N: k})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].N != out[j].N {
			return out[i].N > out[j].N
		}
		return out[i].Client < out[j].Client
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

/* Reader keeps a Day for a log file, reading only what was added since it
 * last looked; a new file (the Keeper's, at midnight) starts a new Day. */
type Reader struct {
	Path string

	mu   sync.Mutex
	day  *Day
	off  int64
	part []byte // a line not yet ended
	head []byte // how the file began
}

// headBytes is how much of the file's beginning tells one day's log from the next.
const headBytes = 256

func readHead(path string) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	b := make([]byte, headBytes)
	n, _ := io.ReadFull(f, b)
	return b[:n]
}

/* readMost is the most one look reads: a 200 MB log is read over a few
 * looks. 16 MB, down from 64 at 1.188.0, now that the DNS page's overview
 * looks too: a look holds about three times what it reads while it splits
 * it into lines, and 64 MB made that a 200 MB moment on a small router. At
 * a look every ten seconds a 200 MB log is caught up in about two minutes. */
var readMost int64 = 16 << 20

// Today is a Day's figures at one look.
type Today struct {
	Started   time.Time
	Why       string
	First     string
	Questions int
	Blocked   int
	Top       []NameCount
	Asking    []ClientCount
}

/* Look reads what was added and says the day so far: the top names blocked
 * and devices asking, at most top and asking of each. */
func (r *Reader) Look(topN, askN int) (Today, error) {
	d, err := r.look()
	if err != nil {
		return Today{}, err
	}
	defer r.mu.Unlock()
	return Today{Started: d.Started, Why: d.Why, First: d.First, Questions: d.Questions, Blocked: d.Blocked,
		Top: d.TopBlocked(topN), Asking: d.Asking(askN)}, nil
}

/* Counts reads what was added and says only the day's questions and blocked
 * answers -- for the overview, which needs no lists (1.188.0). */
func (r *Reader) Counts() (questions, blocked int, err error) {
	d, err := r.look()
	if err != nil {
		return 0, 0, err
	}
	defer r.mu.Unlock()
	return d.Questions, d.Blocked, nil
}

// look reads, and returns the Day with the lock held when there is no error.
func (r *Reader) look() (*Day, error) {
	r.mu.Lock()
	fi, err := os.Stat(r.Path)
	if err != nil {
		r.mu.Unlock()
		return nil, err
	}
	/* A new day: a shorter file, or one that no longer begins as it did --
	 * another file in its place, or emptied by the Keeper and grown past
	 * where this last read before it looked again. */
	head := readHead(r.Path)
	if r.day == nil || fi.Size() < r.off || !bytes.HasPrefix(head, r.head) && !bytes.HasPrefix(r.head, head) {
		r.day, r.off, r.part = &Day{}, 0, nil
	}
	r.head = head
	if fi.Size() > r.off {
		f, err := os.Open(r.Path)
		if err != nil {
			r.mu.Unlock()
			return nil, err
		}
		defer f.Close()
		want := fi.Size() - r.off
		if want > readMost {
			want = readMost
		}
		buf := make([]byte, want)
		n, err := f.ReadAt(buf, r.off)
		if err != nil && err != io.EOF {
			r.mu.Unlock()
			return nil, err
		}
		buf = buf[:n]
		r.off += int64(n)
		all := append(r.part, buf...)
		cut := bytes.LastIndexByte(all, '\n')
		if cut < 0 {
			r.part = all
		} else {
			r.day.Feed(string(all[:cut]))
			r.part = append([]byte(nil), all[cut+1:]...)
		}
	}
	return r.day, nil
}
