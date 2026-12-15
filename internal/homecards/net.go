package homecards

import (
	"strings"
	"sync"

	"panel/internal/cards"
)

/* Connections is the net module's connection-table card: the kernel's
 * conntrack count, as a share of the table's limit as well as a count,
 * because 21,258 means nothing on its own. spark is the recent counts,
 * oldest first (see Spark). */
func Connections(count, max int64, problem string, spark []float64) cards.Card {
	c := cards.Card{Type: cards.TypeNumber, Level: cards.LevelGood}
	n := &cards.Number{Format: "count"}
	c.Number = n
	if problem != "" {
		/* A kernel with no stateful rule tracks nothing: said plainly, not
		 * as "0 connections", which reads as an idle network. Nothing is
		 * wrong, so this is not a problem for the status line. */
		n.Caption = problem
		n.Bar = cards.F(0)
		return c
	}
	n.Value = cards.F(float64(count))
	n.Caption = "active now · of " + cards.Count(max)
	share := 0.0
	if max > 0 {
		share = float64(count) / float64(max) * 100
	}
	/* A real number where there is one, and a plain "under 1%" where the
	 * honest answer is "hardly any". */
	c.Note = "under 1%"
	if share >= 1 {
		c.Note = cards.Pct(share)
	}
	/* A floor of 1%, so a real reading is never an invisible bar -- 5 of
	 * 8192 on an idle appliance would draw nothing and look like a card
	 * that failed to load -- and a ceiling, since the kernel can briefly
	 * report more than its maximum while the table is resized. */
	drawn := share
	if share > 0 && drawn < 1 {
		drawn = 1
	}
	if drawn > 100 {
		drawn = 100
	}
	n.Bar = cards.F(drawn)
	if len(spark) > 1 {
		n.Spark = append([]float64(nil), spark...)
	}
	/* Near the limit the kernel starts dropping new connections, which
	 * looks like the internet being broken rather than a full table. */
	if share >= 90 {
		n.Hot = true
		c.Level, c.Msg = cards.LevelBad, "the connection table is nearly full"
	}
	return c
}

/* Internet is the reachability probe, as a status card: what the status
 * line's claim rests on. Named for what was tried when it fails -- "no
 * internet" with no detail is the least useful thing a router can say. */
func Internet(reachable bool, target, detail string) cards.Card {
	c := cards.Card{Type: cards.TypeStatus, Level: cards.LevelGood, Status: &cards.Status{}}
	if reachable {
		c.Status.Text = "Reaching " + target
		return c
	}
	c.Level = cards.LevelBad
	/* "no route out" (as the page said before 1.99.0), not "no internet connection", when there is no default
	 * route at all: the claim the page can support is whether an interface
	 * holds one, not what is beyond it. */
	c.Msg = "no route out"
	if target != "" {
		c.Msg = "cannot reach " + target
	}
	c.Status.Text = strings.ToUpper(c.Msg[:1]) + c.Msg[1:]
	c.Status.Detail = detail
	return c
}

// Spark is a short history of one figure, for a number's sparkline: the
// last Keep readings, each added when the card is asked for.
type Spark struct {
	mu   sync.Mutex
	Keep int
	vals []float64
}

// Add records a reading and returns the history, oldest first.
func (s *Spark) Add(v float64) []float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	keep := s.Keep
	if keep <= 0 {
		keep = 40
	}
	s.vals = append(s.vals, v)
	if len(s.vals) > keep {
		s.vals = s.vals[len(s.vals)-keep:]
	}
	return append([]float64(nil), s.vals...)
}

/* Rates turns byte counters into rates, per interface, between one call
 * and the next -- the chart's arithmetic, moved off the page (1.99.0).
 *
 * A counter that went DOWN was reset (the interface came back, the
 * machine rebooted) and gives no rate rather than a negative one; an
 * interval over five seconds is a gap, not a rate -- nobody was watching,
 * and one enormous average over it would read as a burst. */
type Rates struct {
	mu   sync.Mutex
	prev map[string][3]float64 // in, out, at
}

// Sample records counters taken at `at` (Unix seconds) and returns the
// rates since the last sample of each interface that has one.
func (r *Rates) Sample(at float64, counters map[string][2]float64) map[string][]float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.prev == nil {
		r.prev = map[string][3]float64{}
	}
	out := map[string][]float64{}
	for name, c := range counters {
		if p, ok := r.prev[name]; ok {
			dt := at - p[2]
			if dt > 0 && dt < 5 && c[0] >= p[0] && c[1] >= p[1] {
				out[name] = []float64{(c[0] - p[0]) / dt, (c[1] - p[1]) / dt}
			}
		}
		r.prev[name] = [3]float64{c[0], c[1], at}
	}
	for name := range r.prev {
		if _, ok := counters[name]; !ok {
			delete(r.prev, name)
		}
	}
	return out
}

/* Traffic is the chart card's newest point: the rates of every interface,
 * so each viewer's choice of interface is in the one broadcast. wan is the
 * uplink, which "" -- the default choice -- stands for. */
func Traffic(at float64, rates map[string][]float64, wan string, choices []string) cards.Card {
	c := cards.Card{Type: cards.TypeChart, Level: cards.LevelGood, Chart: &cards.Chart{
		Unit: "bps", Series: []string{"download", "upload"},
		At: at, Values: rates, Default: wan, Choices: choices,
	}}
	if c.Chart.Values == nil {
		c.Chart.Values = map[string][]float64{}
	}
	// No uplink is the Internet card's to report, once; the chart says
	// which interface is missing where it is drawn.
	return c
}
