// Package dnsmasqstats reads dnsmasq's own statistics.
//
// # HOW DNSMASQ REPORTS
//
// There is no socket and no status file. dnsmasq writes a block of
// statistics to its log when it receives SIGUSR1, and that is the whole
// interface. So reading these figures means signalling the process and
// then reading the log it just appended to -- which is why this package
// takes log text rather than doing the work itself, and why the caller has
// to own the signal.
//
// The figures are cumulative since the daemon started, not since the last
// signal, with one exception noted below. Two readings and the difference
// between them give a rate; a single reading gives a total.
//
// # WHAT THE NUMBERS MEAN
//
//	queries forwarded 2, queries answered locally 2
//
// "answered locally" is the cache plus /etc/hosts plus anything configured
// as an address; "forwarded" went upstream. The cache hit rate the panel
// shows is locally/(locally+forwarded), which is what somebody means by
// "how much is my resolver actually saving".
//
//	cache size 150, 0/3 cache insertions re-used unexpired cache entries
//
// The second pair is eviction pressure: how many insertions had to reclaim
// an entry that had not yet expired. Nonzero and climbing means the cache
// is too small for the traffic, which is the one actionable thing in this
// output.
//
//	server 1.1.1.1#53: queries sent 1, retried 0, failed 0, nxdomain
//	replies 0, avg. latency 0ms
//
// One line per upstream. Worth having per-server rather than totalled: an
// upstream that is failing or slow is invisible in an average across
// several, and "which of my resolvers is the bad one" is a question with
// an answer.
package dnsmasqstats

import (
	"bufio"
	"regexp"
	"strconv"
	"strings"
)

// Stats is one reading of dnsmasq's statistics.
type Stats struct {
	// Cumulative since the daemon started.
	Forwarded       int `json:"forwarded"`
	AnsweredLocally int `json:"answered_locally"`

	CacheSize       int `json:"cache_size"`
	CacheInsertions int `json:"cache_insertions"`
	// EvictedUnexpired is insertions that had to reclaim an entry which had
	// not expired -- cache pressure, and the one figure here that suggests
	// a change worth making.
	EvictedUnexpired int `json:"evicted_unexpired"`

	Servers []Server `json:"servers"`
}

/* CountBlocked counts blocked answers in a slice of query-log lines.
 *
 * dnsmasq does not report this. Established by measurement: three blocked
 * lookups appeared as "queries answered locally 3" in the statistics
 * block, indistinguishable from cache hits. The only place a blocked name
 * shows up as one is the query log, where it reads:
 *
 *	config doubleclick.net is NXDOMAIN
 *
 * "config" because the answer came from configuration -- an `address=`
 * directive, which is what a blocklist renders to. A cache hit says
 * "cached", a forwarded query says "forwarded", and neither can be
 * confused with this.
 *
 * Counting from a log rather than asking for a number means the figure is
 * only as complete as the log: rotated away, and the count starts again.
 * The alternative is no figure at all, and a count since the last rotation
 * is worth more than nothing as long as the page says which it is.
 */
func CountBlocked(log string) int {
	n := 0
	for _, line := range strings.Split(log, "\n") {
		/* Anchored on both halves. "is NXDOMAIN" alone would also match an
		 * upstream NXDOMAIN reply, which is a name that does not exist
		 * rather than one this machine refused -- counting those would
		 * inflate the figure with every typo on the network. */
		if strings.Contains(line, "config ") && strings.HasSuffix(line, " is NXDOMAIN") {
			n++
		}
	}
	return n
}

// Server is one upstream resolver's figures.
type Server struct {
	Addr      string `json:"addr"`
	Sent      int    `json:"sent"`
	Retried   int    `json:"retried"`
	Failed    int    `json:"failed"`
	NXDomain  int    `json:"nxdomain"`
	LatencyMS int    `json:"latency_ms"`
}

// CacheHitRate is the share of queries answered without going upstream, as
// a percentage. Zero queries reports 0 rather than dividing by nothing --
// a resolver nobody has asked anything has no hit rate, and 100% would be
// the wrong answer to give a dashboard.
func (s Stats) CacheHitRate() float64 {
	total := s.Forwarded + s.AnsweredLocally
	if total == 0 {
		return 0
	}
	return float64(s.AnsweredLocally) / float64(total) * 100
}

// Queries is how many have been answered either way.
func (s Stats) Queries() int { return s.Forwarded + s.AnsweredLocally }

var (
	/* Anchored on the phrases rather than field positions.
	 *
	 * dnsmasq's log lines carry a syslog-style prefix whose width depends
	 * on the date, the hostname and the pid, so counting fields from the
	 * start of the line is not stable. Every pattern below matches from
	 * its own keyword onwards and ignores whatever came before it.
	 */
	reQueries  = regexp.MustCompile(`queries forwarded (\d+), queries answered locally (\d+)`)
	reCache    = regexp.MustCompile(`cache size (\d+), (\d+)/(\d+) cache insertions re-used`)
	reServer   = regexp.MustCompile(`server ([^:]+): queries sent (\d+), retried (\d+), failed (\d+)`)
	reNXDomain = regexp.MustCompile(`nxdomain replies (\d+)`)
	reLatency  = regexp.MustCompile(`avg\. latency (\d+)ms`)
)

/* Parse reads the most recent statistics block out of dnsmasq's log.
 *
 * Most recent, not first: the log accumulates a block per SIGUSR1 and the
 * caller has just sent one, so the interesting figures are at the end.
 * Reading forwards and overwriting as it goes means the last block wins
 * without needing to find where blocks begin -- which matters because
 * there is no delimiter between them beyond the "time NNNN" line, and
 * relying on that would break the day dnsmasq stops emitting it.
 *
 * Servers are the exception: they accumulate within a block and have to be
 * reset when a new block starts, or a log with several blocks reports the
 * same upstream several times. The "queries forwarded" line is the first
 * of every block, so it doubles as the marker.
 */
func Parse(log string) Stats {
	var s Stats
	sc := bufio.NewScanner(strings.NewReader(log))
	for sc.Scan() {
		line := sc.Text()

		if m := reQueries.FindStringSubmatch(line); m != nil {
			s.Forwarded = atoi(m[1])
			s.AnsweredLocally = atoi(m[2])
			// A new block begins here; discard servers from the last one.
			s.Servers = nil
			continue
		}
		if m := reCache.FindStringSubmatch(line); m != nil {
			s.CacheSize = atoi(m[1])
			s.EvictedUnexpired = atoi(m[2])
			s.CacheInsertions = atoi(m[3])
			continue
		}
		if m := reServer.FindStringSubmatch(line); m != nil {
			srv := Server{
				Addr:    strings.TrimSpace(m[1]),
				Sent:    atoi(m[2]),
				Retried: atoi(m[3]),
				Failed:  atoi(m[4]),
			}
			// These two sit on the same line but are optional: older
			// dnsmasq builds omit them, and a missing field should leave a
			// zero rather than failing the whole line.
			if n := reNXDomain.FindStringSubmatch(line); n != nil {
				srv.NXDomain = atoi(n[1])
			}
			if l := reLatency.FindStringSubmatch(line); l != nil {
				srv.LatencyMS = atoi(l[1])
			}
			s.Servers = append(s.Servers, srv)
		}
	}
	if s.Servers == nil {
		// A list rather than null, so a page mapping over it on a fresh
		// resolver gets an empty table instead of a type error.
		s.Servers = []Server{}
	}
	return s
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}
