package api

import (
	"bufio"
	"context"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

/* The last few minutes of interface counters, kept in memory so a page
 * that has just opened can draw a full chart.
 *
 * # WHY
 *
 * The traffic chart shows sixty seconds at half-second resolution. Those
 * samples come from the browser polling the net module, so they only
 * exist from the moment somebody opened the page -- and the persisted
 * history is sampled once a minute, which gives the sixty-second window
 * exactly one point.
 *
 * So the chart opened empty and filled in from the right over the
 * following minute. On a screenshot it looks like the router has been
 * idle for fifty seconds and then suddenly started, which is the page
 * assembling rather than opening.
 *
 * # WHY /proc/net/dev RATHER THAN THE MODULE
 *
 * The net module reads its counters with `ip -s`, which is a process
 * spawn -- affordable when a browser asks, not affordable on a ticker
 * that runs whether or not anybody is watching. /proc/net/dev carries the
 * same two numbers for one file read and no fork.
 *
 * That is the whole reason this lives here rather than being another
 * module endpoint: the cost is what decides where it can run.
 */

// trafficRingWindow is how much history to keep. Twice the chart's window,
// so a page still fills even if it opened a moment after a gap.
const trafficRingWindow = 2 * time.Minute

// trafficRingEvery is how often to read the counters. Half-second would
// match the chart exactly and doubles the samples for a smoothness nobody
// can see on a trace this wide; one second is enough to draw it.
const trafficRingEvery = time.Second

type trafficSample struct {
	At time.Time `json:"at"`
	// In and Out are BYTES PER SECOND, already differenced.
	//
	// The raw counters are cumulative, and handing those to a browser
	// would make every consumer repeat the differencing -- including
	// getting the first sample wrong, which has no predecessor.
	In  float64 `json:"in"`
	Out float64 `json:"out"`
}

type trafficRing struct {
	mu      sync.Mutex
	samples map[string][]trafficSample
	// last holds the previous raw counters, which is what a rate is
	// computed against.
	last   map[string][2]uint64
	lastAt time.Time
}

func newTrafficRing() *trafficRing {
	return &trafficRing{
		samples: map[string][]trafficSample{},
		last:    map[string][2]uint64{},
	}
}

/* Recent returns the samples held for one interface.
 *
 * A copy, because the caller marshals it while the ticker keeps writing.
 */
func (r *trafficRing) Recent(iface string) []trafficSample {
	r.mu.Lock()
	defer r.mu.Unlock()
	src := r.samples[iface]
	out := make([]trafficSample, len(src))
	copy(out, src)
	return out
}

/* sample reads every interface's counters once and appends a rate.
 *
 * The first read after a start has nothing to difference against, so it
 * records the counters and returns -- a rate needs two points and
 * inventing one from a single reading would put a spike at the left edge
 * of every freshly opened chart.
 */
func (r *trafficRing) sample(now time.Time) {
	counters, err := readProcNetDev()
	if err != nil {
		return
	}
	r.sampleWith(counters, now)
}

/* sampleWith is sample with the reading supplied, so a test can drive a
 * counter reset and a clock without a machine that has one. */
func (r *trafficRing) sampleWith(counters map[string][2]uint64, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()

	prevAt := r.lastAt
	r.lastAt = now

	for name, cur := range counters {
		prev, had := r.last[name]
		r.last[name] = cur
		if !had || prevAt.IsZero() {
			continue
		}
		secs := now.Sub(prevAt).Seconds()
		if secs <= 0 {
			continue
		}

		/* A counter that went backwards means the interface was reset --
		 * brought down and up, or the kernel wrapped it. Not a negative
		 * rate, and not a huge positive one either: the sample is
		 * dropped and the next pair is honest. */
		if cur[0] < prev[0] || cur[1] < prev[1] {
			continue
		}

		s := trafficSample{
			At:  now,
			In:  float64(cur[0]-prev[0]) / secs,
			Out: float64(cur[1]-prev[1]) / secs,
		}
		kept := append(r.samples[name], s)
		cut := now.Add(-trafficRingWindow)
		i := 0
		for i < len(kept) && kept[i].At.Before(cut) {
			i++
		}
		/* Moved down within the same array (1.189.0). It was copied into
		 * a new one -- once the window was full, every interface's, every
		 * second, for ever. Recent hands out a copy, so nothing outside
		 * holds this array. */
		if i > 0 {
			kept = kept[:copy(kept, kept[i:])]
		}
		r.samples[name] = kept
	}

	/* An interface that has gone is forgotten (1.189.0): a container's veth,
	 * a VPN's tunnel, a dial-up link. Kept, each kept its two minutes of
	 * samples for as long as the panel ran, and a machine whose apps
	 * restart makes a new one each time. */
	for name := range r.last {
		if _, ok := counters[name]; !ok {
			delete(r.last, name)
			delete(r.samples, name)
		}
	}
}

/* readProcNetDev returns each interface's cumulative rx and tx bytes.
 *
 * The same two numbers `ip -s` reports, for one file read and no fork --
 * which is what makes a once-a-second ticker affordable at all.
 */
func readProcNetDev() (map[string][2]uint64, error) {
	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return nil, err
	}
	defer f.Close()

	out := map[string][2]uint64{}
	sc := bufio.NewScanner(f)
	line := 0
	for sc.Scan() {
		line++
		// Two header lines, then one per interface.
		if line <= 2 {
			continue
		}
		text := sc.Text()
		name, rest, ok := strings.Cut(text, ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		fields := strings.Fields(rest)
		// bytes packets errs drop fifo frame compressed multicast | bytes ...
		if len(fields) < 9 {
			continue
		}
		rx, err1 := strconv.ParseUint(fields[0], 10, 64)
		tx, err2 := strconv.ParseUint(fields[8], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		out[name] = [2]uint64{rx, tx}
	}
	return out, sc.Err()
}

/* SampleTraffic keeps the ring filled.
 *
 * Runs whether or not anybody is watching, unlike the vitals publisher --
 * and that is the point. The ring exists so a page that opens can show
 * the minute BEFORE it opened, which cannot be collected on demand.
 *
 * It is affordable precisely because it is one file read: the rule that
 * stopped the vitals publisher running while idle is the same rule that
 * permits this one.
 */
func (s *Server) SampleTraffic(ctx context.Context) {
	t := time.NewTicker(trafficRingEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.traffic.sample(now)
		}
	}
}
