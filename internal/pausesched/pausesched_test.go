package pausesched

import (
	"testing"
	"time"
)

func amsterdam(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Amsterdam")
	if err != nil {
		t.Skip("no time zone data")
	}
	return loc
}

/* The school-night rule (decision 201): a time belongs to the day it ends
 * on. Bedtime from Sunday to Thursday night follows the school times, from
 * Friday and Saturday night the weekend's; the school day's times only on
 * Monday to Friday; joined times run on; a day off lifts what ends that
 * day only; an allowance lifts it until then; the next start is said. */
func TestASchoolNightIsTheNightBeforeASchoolDay(t *testing.T) {
	loc := amsterdam(t)
	at := func(day, hh, mm int) time.Time { return time.Date(2026, 10, day, hh, mm, 0, 0, loc) } // 5 October 2026 is a Monday
	s := Schedule{School: []Window{{"21:00", "07:00"}, {"08:30", "15:00"}}, Weekend: []Window{{"22:30", "09:00"}}}
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		t     time.Time
		until time.Time // zero: not paused
	}{
		{"Tuesday night", at(6, 22, 0), at(7, 7, 0)},
		{"Wednesday 06:59", at(7, 6, 59), at(7, 7, 0)},
		{"Wednesday 07:00", at(7, 7, 0), time.Time{}},
		{"Wednesday school", at(7, 10, 0), at(7, 15, 0)},
		{"Wednesday 15:00", at(7, 15, 0), time.Time{}},
		{"Friday 21:30, a weekend night", at(9, 21, 30), time.Time{}},
		{"Friday 22:30", at(9, 22, 30), at(10, 9, 0)},
		{"Saturday 08:30, no school", at(10, 8, 30), at(10, 9, 0)},
		{"Saturday 10:00", at(10, 10, 0), time.Time{}},
		{"Sunday 21:30, a school night", at(11, 21, 30), at(12, 7, 0)},
		{"Sunday 08:00", at(11, 8, 0), at(11, 9, 0)},
	} {
		st := s.InForce(c.t)
		if st.Paused != !c.until.IsZero() || (st.Paused && !st.Block.End.Equal(c.until)) {
			t.Errorf("%s: paused %v until %v, want until %v", c.name, st.Paused, st.Block.End, c.until)
		}
	}
	// The next start.
	if st := s.InForce(at(7, 16, 0)); !st.Next.Equal(at(7, 21, 0)) {
		t.Errorf("next after Wednesday school: %v", st.Next)
	}
	if st := s.InForce(at(9, 16, 0)); !st.Next.Equal(at(9, 22, 30)) {
		t.Errorf("next on Friday: %v", st.Next)
	}
	if st := s.InForce(at(6, 22, 0)); !st.Next.Equal(at(7, 8, 30)) {
		t.Errorf("next after Tuesday's bedtime: %v", st.Next)
	}

	// No schedule today, on Wednesday: what ends on Wednesday is lifted; tonight's bedtime is not.
	off := s
	off.DayOff = "2026-10-07"
	for _, c := range []struct {
		t      time.Time
		paused bool
	}{{at(7, 6, 0), false}, {at(7, 10, 0), false}, {at(7, 22, 0), true}, {at(8, 10, 0), true}} {
		if st := off.InForce(c.t); st.Paused != c.paused {
			t.Errorf("day off, at %v: paused %v", c.t, st.Paused)
		}
	}
	if st := off.InForce(at(7, 10, 0)); !st.DayOff {
		t.Error("the day off is not said")
	}

	// Allowed until 23:00 on Tuesday night.
	al := s
	al.AllowUntil = at(6, 23, 0).Unix()
	if st := al.InForce(at(6, 22, 0)); st.Paused || !st.Blocked || !st.AllowedUntil.Equal(at(6, 23, 0)) {
		t.Errorf("allowed: %+v", st)
	}
	if st := al.InForce(at(6, 23, 30)); !st.Paused {
		t.Error("paused again after the allowance")
	}

	// Times that meet are one.
	j := Schedule{School: []Window{{"08:30", "15:00"}, {"15:00", "16:00"}, {"15:30", "17:00"}}}
	if st := j.InForce(at(7, 10, 0)); !st.Block.End.Equal(at(7, 17, 0)) {
		t.Errorf("joined: until %v", st.Block.End)
	}
}

// The clock going back an hour (25 October 2026) does not move a time.
func TestATimeIsTheHousesThroughTheClockChange(t *testing.T) {
	loc := amsterdam(t)
	s := Schedule{Weekend: []Window{{"22:30", "09:00"}}}
	st := s.InForce(time.Date(2026, 10, 25, 3, 0, 0, 0, loc))
	if !st.Paused || st.Block.End.Hour() != 9 || st.Block.End.Day() != 25 {
		t.Errorf("Sunday 25 October 03:00: %+v", st)
	}
}

func TestTimesThatAreNotTimesAreRefused(t *testing.T) {
	for _, bad := range []Schedule{
		{School: []Window{{"25:00", "07:00"}}},
		{School: []Window{{"9:00", "10:00"}}},
		{Weekend: []Window{{"21:00", "21:00"}}},
		{Weekend: []Window{{"21:00", "7"}}},
		{School: make([]Window, MaxWindows+1)},
	} {
		if bad.Check() == nil {
			t.Errorf("%+v taken", bad)
		}
	}
}

func TestExceptionsThatRanOutAreTidied(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	s := Schedule{AllowUntil: now.Add(-time.Minute).Unix(), AllowBy: "mom", DayOff: "2026-10-06", DayOffBy: "mom"}
	s.Tidy(now)
	if s.AllowUntil != 0 || s.AllowBy != "" || s.DayOff != "" || s.DayOffBy != "" {
		t.Errorf("kept: %+v", s)
	}
	s = Schedule{AllowUntil: now.Add(time.Minute).Unix(), DayOff: "2026-10-07"}
	s.Tidy(now)
	if s.AllowUntil == 0 || s.DayOff == "" {
		t.Errorf("tidied too soon: %+v", s)
	}
}
