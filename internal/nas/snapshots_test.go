package nas_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	. "panel/internal/nas"
)

func TestSnapshotsAreNamedAsSambaReadsThem(t *testing.T) {
	at := time.Date(2026, 10, 17, 14, 0, 3, 0, time.FixedZone("CEST", 2*3600))
	if n := SnapName(at); n != "@GMT-2026.10.17-12.00.03" {
		t.Errorf("name: %s", n)
	}
	if got, ok := SnapTime("@GMT-2026.10.17-12.00.03"); !ok || !got.Equal(at) {
		t.Errorf("read back: %v %v", got, ok)
	}
	for _, bad := range []string{"", "@GMT-2026.10.17-12.00", "x@GMT-2026.10.17-12.00.03", "@GMT-2026.13.17-12.00.03", "../@GMT-2026.10.17-12.00.03"} {
		if ValidSnap(bad) {
			t.Errorf("%q taken", bad)
		}
	}
	dir := t.TempDir()
	for _, n := range []string{"@GMT-2026.10.17-12.00.03", "@GMT-2026.10.16-12.00.00", "notes"} {
		os.MkdirAll(filepath.Join(dir, SnapDir, n), 0o755)
	}
	os.WriteFile(filepath.Join(dir, SnapDir, "@GMT-2026.10.15-12.00.00"), nil, 0o644) // a file, not one
	if got := SnapsAt(dir); len(got) != 2 || got[0].Day() != 16 {
		t.Errorf("listed: %v", got)
	}
	if got := SnapsAt(filepath.Join(dir, "none")); len(got) != 0 {
		t.Errorf("none: %v", got)
	}
}

func TestOneSnapshotAnHour(t *testing.T) {
	now := time.Date(2026, 10, 17, 14, 20, 0, 0, time.UTC)
	if !SnapDue(nil, now) {
		t.Error("none yet, and not due")
	}
	if SnapDue([]time.Time{now.Add(-15 * time.Minute)}, now) {
		t.Error("taken this hour, and due again")
	}
	if !SnapDue([]time.Time{now.Add(-25 * time.Minute)}, now) {
		t.Error("taken last hour, and not due")
	}
	// The clock put back: one "from the future" does not stop this hour's.
	if !SnapDue([]time.Time{now.Add(2 * time.Hour)}, now) {
		t.Error("one ahead of the clock stopped this hour's")
	}
}

func TestHourlyForADayDailyForAMonth(t *testing.T) {
	loc := time.FixedZone("CET", 3600)
	now := time.Date(2026, 10, 17, 14, 5, 0, 0, loc)
	var snaps []time.Time
	// Every hour for forty days.
	for h := 0; h < 40*24; h++ {
		snaps = append(snaps, time.Date(2026, 10, 17, 14, 0, 0, 0, loc).Add(-time.Duration(h)*time.Hour))
	}
	gone := map[time.Time]bool{}
	for _, s := range SnapExpired(snaps, now, loc) {
		gone[s] = true
	}
	kept := 0
	days := map[string]int{}
	for _, s := range snaps {
		if gone[s] {
			continue
		}
		kept++
		if now.Sub(s) >= KeepHourly {
			days[s.In(loc).Format("2006-01-02")]++
			if s.In(loc).Hour() != 0 {
				t.Errorf("kept for its day, not its day's first: %v", s)
			}
		}
		if now.Sub(s) >= KeepDaily {
			t.Errorf("kept past a month: %v", s)
		}
	}
	// 24 of the last day and one each for the days before, back to a month.
	if kept < 24+28 || kept > 24+30 {
		t.Errorf("kept %d", kept)
	}
	for d, n := range days {
		if n != 1 {
			t.Errorf("%s kept %d", d, n)
		}
	}
	// Taken again an hour on: what was kept for its day stays kept.
	again := SnapExpired(snaps, now.Add(time.Hour), loc)
	for _, s := range again {
		if !gone[s] && now.Sub(s) >= KeepHourly && now.Sub(s) < KeepDaily-2*time.Hour {
			t.Errorf("a day's own let go an hour later: %v", s)
		}
	}
	// A disk off for two months: its newest stays.
	old := []time.Time{now.Add(-60 * 24 * time.Hour), now.Add(-61 * 24 * time.Hour)}
	if g := SnapExpired(old, now, loc); len(g) != 1 || !g[0].Equal(old[1]) {
		t.Errorf("the newest let go: %v", g)
	}
	if SnapExpired(nil, now, loc) != nil {
		t.Error("none, and some to go")
	}
}

func TestSnapshotPathsAndNames(t *testing.T) {
	for _, ok := range []string{"", "Films", "Films/2024/a b.mkv", ".hidden"} {
		if err := SnapPath(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"/Films", "../etc", "Films/../../etc", "Films/", "./Films", ".", "..", ".snapshots",
		".snapshots/@GMT-2026.10.17-12.00.03", "a\x00b", `a\b`} {
		if SnapPath(bad) == nil {
			t.Errorf("%q taken", bad)
		}
	}
	at := time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)
	loc := time.FixedZone("CEST", 2*3600)
	taken := map[string]bool{"report.docx": true, "report (17 Oct 2026 14.00).docx": true, "Photos": true}
	is := func(n string) bool { return taken[n] }
	if n := RestoredName("new.txt", false, at, loc, is); n != "new.txt" {
		t.Errorf("free: %s", n)
	}
	if n := RestoredName("report.docx", false, at, loc, is); n != "report (17 Oct 2026 14.00, 2).docx" {
		t.Errorf("file: %s", n)
	}
	if n := RestoredName("Photos", true, at, loc, is); n != "Photos (17 Oct 2026 14.00)" {
		t.Errorf("folder: %s", n)
	}
	if !SnapPressed(1000, 49) || SnapPressed(1000, 50) || SnapPressed(0, 0) {
		t.Error("nearly full")
	}
}
