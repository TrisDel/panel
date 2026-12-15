/* Package pausesched is a pause schedule (1.140.0; design/appliances.md,
 * decisions 201-204): the times a person's or a device's internet is
 * paused each week, and the exceptions made to them.
 *
 * Two sets of times, as the operator chose: school days and the weekend.
 * A time belongs to the day it ENDS on -- "school 08:30-15:00" on a
 * weekday, "bedtime 21:00-07:00" on the night before one -- so the school
 * set holds Monday to Friday and Sunday to Thursday nights, the weekend
 * set Saturday and Sunday and Friday and Saturday nights. A time whose end
 * is not after its start goes past midnight.
 *
 * Kept and read in the machine's own clock: the times are the house's.
 * Nothing here pauses anything; the panel does, from InForce. */
package pausesched

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Window is one blocked time: "21:00" to "07:00".
type Window struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Schedule is the times for school days and the weekend, and the exceptions in force.
type Schedule struct {
	School  []Window `json:"school"`
	Weekend []Window `json:"weekend"`
	By      string   `json:"by"`
	At      int64    `json:"at"`
	/* AllowUntil lifts the schedule until then (Unix seconds): "Allow 1
	 * hour", "Allow until 07:00". */
	AllowUntil int64  `json:"allow_until,omitempty"`
	AllowBy    string `json:"allow_by,omitempty"`
	/* DayOff lifts every blocked time that ends on that day
	 * ("2006-01-02"): "No schedule today". Tonight's bedtime, ending
	 * tomorrow, stays. */
	DayOff   string `json:"day_off,omitempty"`
	DayOffBy string `json:"day_off_by,omitempty"`
	/* AlsoUntil takes a person's devices free of their rules too, until
	 * then (1.216.0): "the phone too, tonight". */
	AlsoUntil int64  `json:"also_until,omitempty"`
	AlsoBy    string `json:"also_by,omitempty"`
}

// MaxWindows is the most blocked times a set holds.
const MaxWindows = 8

func minutes(hhmm string) (int, error) {
	h, m, ok := strings.Cut(hhmm, ":")
	if !ok || len(h) != 2 || len(m) != 2 {
		return 0, fmt.Errorf("%q is not a time like 21:00", hhmm)
	}
	hh, e1 := strconv.Atoi(h)
	mm, e2 := strconv.Atoi(m)
	if e1 != nil || e2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, fmt.Errorf("%q is not a time like 21:00", hhmm)
	}
	return hh*60 + mm, nil
}

// Check refuses times that are not times, a time that ends where it starts, and too many.
func (s Schedule) Check() error {
	for name, set := range map[string][]Window{"school days": s.School, "the weekend": s.Weekend} {
		if len(set) > MaxWindows {
			return fmt.Errorf("%s: at most %d times", name, MaxWindows)
		}
		for _, w := range set {
			f, err := minutes(w.From)
			if err != nil {
				return fmt.Errorf("%s: %v", name, err)
			}
			t, err := minutes(w.To)
			if err != nil {
				return fmt.Errorf("%s: %v", name, err)
			}
			if f == t {
				return fmt.Errorf("%s: %s to %s is no time at all", name, w.From, w.To)
			}
		}
	}
	return nil
}

// Empty says it has no times at all.
func (s Schedule) Empty() bool { return len(s.School) == 0 && len(s.Weekend) == 0 }

// SchoolDay says the day is Monday to Friday.
func SchoolDay(t time.Time) bool { return t.Weekday() != time.Saturday && t.Weekday() != time.Sunday }

// Day is a date as DayOff keeps it.
func Day(t time.Time) string { return t.Format("2006-01-02") }

// Block is one blocked time, as it falls.
type Block struct {
	Start, End time.Time
}

// blocks are the times that fall from the day before t's to the day after, in t's clock, sorted.
func (s Schedule) blocks(t time.Time) []Block {
	loc := t.Location()
	y, mo, d := t.Date()
	var out []Block
	for off := -1; off <= 1; off++ {
		for _, set := range []struct {
			ws     []Window
			school bool
		}{{s.School, true}, {s.Weekend, false}} {
			for _, w := range set.ws {
				f, err1 := minutes(w.From)
				e, err2 := minutes(w.To)
				if err1 != nil || err2 != nil || f == e {
					continue
				}
				start := time.Date(y, mo, d+off, f/60, f%60, 0, 0, loc)
				endDay := d + off
				if e <= f {
					endDay++
				}
				end := time.Date(y, mo, endDay, e/60, e%60, 0, 0, loc)
				if SchoolDay(end) != set.school {
					continue
				}
				out = append(out, Block{start, end})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out
}

/* BlockAt is the blocked time t falls in -- joined with any that it runs into
 * -- by the schedule alone, the day off taken out; ok false when none. */
func (s Schedule) BlockAt(t time.Time) (Block, bool) {
	var live []Block
	for _, b := range s.blocks(t) {
		if s.DayOff != "" && Day(b.End) == s.DayOff {
			continue
		}
		live = append(live, b)
	}
	var cur Block
	found := false
	for _, b := range live {
		if !b.Start.After(t) && t.Before(b.End) {
			if !found || b.End.After(cur.End) {
				cur, found = b, true
			}
			if b.Start.Before(cur.Start) {
				cur.Start = b.Start
			}
		}
	}
	if !found {
		return Block{}, false
	}
	// Run on through blocked times that start before this one ends.
	for changed := true; changed; {
		changed = false
		for _, b := range live {
			if !b.Start.After(cur.End) && b.End.After(cur.End) {
				cur.End, changed = b.End, true
			}
		}
	}
	return cur, true
}

// State is what the schedule does at a time.
type State struct {
	// Block is the blocked time it is in, by the schedule.
	Block   Block
	Blocked bool
	// Paused: blocked, and not allowed. AllowedUntil: blocked, and allowed until then.
	Paused       bool
	AllowedUntil time.Time
	// DayOff: today's blocked times are lifted.
	DayOff bool
	// Next is when the next blocked time starts, within a week.
	Next time.Time
}

// InForce is the State at t.
func (s Schedule) InForce(t time.Time) State {
	st := State{DayOff: s.DayOff != "" && s.DayOff == Day(t)}
	st.Block, st.Blocked = s.BlockAt(t)
	if st.Blocked {
		if s.AllowUntil > t.Unix() {
			st.AllowedUntil = time.Unix(s.AllowUntil, 0).In(t.Location())
		} else {
			st.Paused = true
		}
	}
	// The next start: a look forward a day at a time, a week at most.
	for d := 0; d < 8 && st.Next.IsZero(); d++ {
		at := t.AddDate(0, 0, d)
		for _, b := range s.blocks(at) {
			if b.Start.After(t) && (s.DayOff == "" || Day(b.End) != s.DayOff) && (!st.Blocked || b.Start.After(st.Block.End)) {
				if st.Next.IsZero() || b.Start.Before(st.Next) {
					st.Next = b.Start
				}
			}
		}
	}
	return st
}

// Tidy drops exceptions that have run out: an allowance past, a day off before today.
func (s *Schedule) Tidy(t time.Time) {
	if s.AllowUntil != 0 && s.AllowUntil <= t.Unix() {
		s.AllowUntil, s.AllowBy = 0, ""
	}
	if s.DayOff != "" && s.DayOff < Day(t) {
		s.DayOff, s.DayOffBy = "", ""
	}
	if s.AlsoUntil != 0 && s.AlsoUntil <= t.Unix() {
		s.AlsoUntil, s.AlsoBy = 0, ""
	}
}

// ErrNotBlocked is an allowance asked for outside a blocked time.
var ErrNotBlocked = errors.New("the schedule does not pause it now")
