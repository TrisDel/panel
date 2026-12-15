package dnsmasqstats

import (
	"strings"
	"testing"
)

/* Captured from dnsmasq 2.91 after four real lookups and a SIGUSR1 -- not
 * composed from the documentation. Two names were asked for, one of them
 * three times, so two went upstream and two came from the cache.
 */
const realLog = `Sep 12 18:26:52 dnsmasq[84]: started, version 2.91 cachesize 150
Sep 12 18:26:52 dnsmasq[84]: using nameserver 1.1.1.1#53
Sep 12 18:26:52 dnsmasq[84]: read /etc/hosts - 4 names
Sep 12 18:26:53 dnsmasq[84]: time 1789237613
Sep 12 18:26:53 dnsmasq[84]: cache size 150, 0/3 cache insertions re-used unexpired cache entries.
Sep 12 18:26:53 dnsmasq[84]: queries forwarded 2, queries answered locally 2
Sep 12 18:26:53 dnsmasq[84]: queries for authoritative zones 0
Sep 12 18:26:53 dnsmasq[84]: pool memory in use 0, max 48, allocated 2400
Sep 12 18:26:53 dnsmasq[84]: server 1.1.1.1#53: queries sent 1, retried 0, failed 0, nxdomain replies 0, avg. latency 0ms
Sep 12 18:26:53 dnsmasq[84]: server 8.8.8.8#53: queries sent 1, retried 0, failed 0, nxdomain replies 0, avg. latency 0ms
Sep 12 18:26:53 dnsmasq[84]: server 8.8.4.4#53: queries sent 2, retried 0, failed 0, nxdomain replies 0, avg. latency 21ms
`

func TestParseRealOutput(t *testing.T) {
	s := Parse(realLog)
	if s.Forwarded != 2 || s.AnsweredLocally != 2 {
		t.Fatalf("query counts wrong: %+v", s)
	}
	if s.CacheSize != 150 || s.CacheInsertions != 3 || s.EvictedUnexpired != 0 {
		t.Fatalf("cache figures wrong: %+v", s)
	}
	if len(s.Servers) != 3 {
		t.Fatalf("expected three upstreams, got %d: %+v", len(s.Servers), s.Servers)
	}
	last := s.Servers[2]
	if last.Addr != "8.8.4.4#53" || last.Sent != 2 || last.LatencyMS != 21 {
		t.Fatalf("upstream parsed wrong: %+v", last)
	}
}

func TestCacheHitRate(t *testing.T) {
	// Two of four answered locally.
	if got := Parse(realLog).CacheHitRate(); got != 50 {
		t.Fatalf("expected 50%%, got %v", got)
	}
}

func TestAFreshResolverHasNoHitRate(t *testing.T) {
	/* Zero queries is not 100% cached. A resolver nobody has asked
	 * anything has no hit rate at all, and reporting 100 would put a
	 * flattering number on a dashboard for a service that has done
	 * nothing -- and divide by zero on the way.
	 */
	s := Stats{}
	if got := s.CacheHitRate(); got != 0 {
		t.Fatalf("expected 0 for no queries, got %v", got)
	}
	if s.Queries() != 0 {
		t.Fatal("no queries should count as none")
	}
}

func TestTheLastBlockWins(t *testing.T) {
	/* The log accumulates a block per SIGUSR1 and the caller has just sent
	 * one, so the figures wanted are the newest. Parsing forwards and
	 * overwriting gets that without having to find block boundaries.
	 */
	two := realLog +
		"Sep 12 18:30:00 dnsmasq[84]: cache size 150, 5/40 cache insertions re-used unexpired cache entries.\n" +
		"Sep 12 18:30:00 dnsmasq[84]: queries forwarded 10, queries answered locally 90\n" +
		"Sep 12 18:30:00 dnsmasq[84]: server 1.1.1.1#53: queries sent 10, retried 1, failed 2, nxdomain replies 3, avg. latency 42ms\n"
	s := Parse(two)
	if s.Forwarded != 10 || s.AnsweredLocally != 90 {
		t.Fatalf("the older block won: %+v", s)
	}
	if s.EvictedUnexpired != 5 {
		t.Fatalf("cache pressure from the older block: %+v", s)
	}
	/* And the servers must not accumulate across blocks -- three from the
	 * first reading plus one from the second would report 1.1.1.1 twice
	 * and show stale figures beside current ones.
	 */
	if len(s.Servers) != 1 {
		t.Fatalf("servers accumulated across blocks: %+v", s.Servers)
	}
	if s.Servers[0].Failed != 2 || s.Servers[0].NXDomain != 3 || s.Servers[0].LatencyMS != 42 {
		t.Fatalf("server figures wrong: %+v", s.Servers[0])
	}
}

func TestAnOlderDnsmasqWithoutLatency(t *testing.T) {
	// nxdomain and latency are newer additions; a build without them must
	// leave zeroes rather than failing the line.
	const old = "Sep 12 18:26:53 dnsmasq[84]: queries forwarded 1, queries answered locally 0\n" +
		"Sep 12 18:26:53 dnsmasq[84]: server 9.9.9.9#53: queries sent 5, retried 0, failed 1\n"
	s := Parse(old)
	if len(s.Servers) != 1 || s.Servers[0].Sent != 5 || s.Servers[0].Failed != 1 {
		t.Fatalf("the line was not parsed: %+v", s.Servers)
	}
	if s.Servers[0].LatencyMS != 0 {
		t.Fatalf("a missing latency should be zero, got %d", s.Servers[0].LatencyMS)
	}
}

func TestNothingUsefulInTheLog(t *testing.T) {
	// A log with no statistics block -- dnsmasq started but never
	// signalled. Zeroes and an empty list, not a panic.
	s := Parse("Sep 12 18:26:52 dnsmasq[84]: started, version 2.91 cachesize 150\n")
	if s.Queries() != 0 || s.Servers == nil {
		t.Fatalf("expected empty stats with a non-nil server list: %+v", s)
	}
}

func TestServersIsAListNotNull(t *testing.T) {
	// So a page mapping over it gets an empty table, not a type error.
	if Parse("").Servers == nil {
		t.Fatal("Servers must serialise as [] rather than null")
	}
}

/* Captured from dnsmasq 2.91 with log-queries on, against a config with
 * `address=/blocked.test/` -- which is what a rendered blocklist is.
 */
const realQueryLog = `Sep 13 12:22:45 dnsmasq[99]: using only locally-known addresses for blocked.test
Sep 13 12:22:46 dnsmasq[99]: query[A] blocked.test from 127.0.0.1
Sep 13 12:22:46 dnsmasq[99]: config blocked.test is NXDOMAIN
Sep 13 12:22:46 dnsmasq[99]: query[A] example.com from 127.0.0.1
Sep 13 12:22:46 dnsmasq[99]: forwarded example.com to 1.1.1.1
Sep 13 12:22:46 dnsmasq[99]: reply example.com is 104.20.23.154
Sep 13 12:22:46 dnsmasq[99]: query[A] cached.example from 127.0.0.1
Sep 13 12:22:46 dnsmasq[99]: cached cached.example is 10.0.0.1
`

func TestCountBlockedFindsRefusedNames(t *testing.T) {
	if got := CountBlocked(realQueryLog); got != 1 {
		t.Fatalf("expected one blocked query, got %d", got)
	}
}

func TestAnUpstreamNXDOMAINIsNotABlock(t *testing.T) {
	/* The distinction that makes the figure mean anything.
	 *
	 * A name that does not exist anywhere gets NXDOMAIN from upstream, and
	 * counting those would inflate "blocked" with every typo on the
	 * network -- a figure that goes up when somebody mistypes a domain is
	 * not a measure of blocking.
	 *
	 * "config" is what distinguishes them: the answer came from an
	 * `address=` directive on this machine, which is what a blocklist
	 * renders to.
	 */
	const upstream = `Sep 13 12:30:00 dnsmasq[99]: query[A] no-such-name.invalid from 10.0.0.5
Sep 13 12:30:00 dnsmasq[99]: forwarded no-such-name.invalid to 1.1.1.1
Sep 13 12:30:00 dnsmasq[99]: reply no-such-name.invalid is NXDOMAIN
`
	if got := CountBlocked(upstream); got != 0 {
		t.Fatalf("an upstream NXDOMAIN was counted as blocked: %d", got)
	}
}

func TestCountBlockedOnALogWithNoQueryLogging(t *testing.T) {
	// The ordinary case: query logging is off, so there is nothing to
	// count and the answer is zero rather than an error.
	if got := CountBlocked(realLog); got != 0 {
		t.Fatalf("expected zero, got %d", got)
	}
	if got := CountBlocked(""); got != 0 {
		t.Fatalf("empty log should count zero, got %d", got)
	}
}

func TestSeveralBlocksAreAllCounted(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 5; i++ {
		b.WriteString("Sep 13 12:22:46 dnsmasq[99]: config ads.example.com is NXDOMAIN\n")
	}
	b.WriteString("Sep 13 12:22:46 dnsmasq[99]: cached ok.example is 10.0.0.1\n")
	if got := CountBlocked(b.String()); got != 5 {
		t.Fatalf("expected five, got %d", got)
	}
}
