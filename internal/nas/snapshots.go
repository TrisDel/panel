package nas

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

/* Snapshots (1.191.0; design/appliances.md, decisions 379-380): every
 * btrfs disk the panel mounts is snapshotted every hour -- read-only, the
 * whole disk at once, in <disk>/.snapshots -- and the snapshots are kept
 * hourly for a day and daily for a month. A file deleted or changed by
 * mistake comes back from one: in Windows' "Restore previous versions",
 * through Samba's shadow_copy2, or from the NAS page, which browses a
 * snapshot and copies a file or a folder back.
 *
 * Named the way Samba reads them unchanged: @GMT-2026.10.17-14.00.00, in
 * UTC. A snapshot costs nothing at first; it holds on to what was changed
 * or deleted since, until it goes. A disk nearly full takes none, and
 * lets go of its oldest, one each hour, so snapshots never fill it. */

// SnapDir is where a disk's snapshots are, under its mount point.
const SnapDir = ".snapshots"

// SnapLayout is a snapshot's name, as Go writes a time: Samba's @GMT format.
const SnapLayout = "@GMT-2006.01.02-15.04.05"

// SambaSnapFormat is the same, as Samba's shadow:format takes it.
const SambaSnapFormat = "@GMT-%Y.%m.%d-%H.%M.%S"

// The kept: every one for a day, then one a day for a month (decision 379).
const (
	KeepHourly = 24 * time.Hour
	KeepDaily  = 30 * 24 * time.Hour
)

var snapRE = regexp.MustCompile(`^@GMT-\d{4}\.\d{2}\.\d{2}-\d{2}\.\d{2}\.\d{2}$`)

// SnapName is the snapshot taken at t.
func SnapName(t time.Time) string { return t.UTC().Format(SnapLayout) }

// SnapTime reads a snapshot's name; false for anything else.
func SnapTime(name string) (time.Time, bool) {
	if !snapRE.MatchString(name) {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation(SnapLayout, name, time.UTC)
	return t, err == nil
}

// ValidSnap says whether a name is a snapshot's.
func ValidSnap(name string) bool { _, ok := SnapTime(name); return ok }

// SnapsAt are a disk's snapshots, mounted at at, oldest first.
func SnapsAt(at string) []time.Time {
	entries, _ := os.ReadDir(filepath.Join(at, SnapDir))
	out := []time.Time{}
	for _, e := range entries {
		if t, ok := SnapTime(e.Name()); ok && e.IsDir() {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

/* SnapDue says whether a snapshot is to be taken now: none yet in this
 * hour of the clock, here. */
func SnapDue(snaps []time.Time, now time.Time) bool {
	hour := time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), 0, 0, 0, now.Location())
	for _, s := range snaps {
		if !s.Before(hour) && !s.After(now) {
			return false
		}
	}
	return true
}

/* SnapExpired are the snapshots to let go of now: older than a day and not
 * the first of their day (here, in loc), or older than a month. The newest
 * is always kept, so a disk off for a month comes back with something. */
func SnapExpired(snaps []time.Time, now time.Time, loc *time.Location) []time.Time {
	if len(snaps) == 0 {
		return nil
	}
	sorted := append([]time.Time{}, snaps...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Before(sorted[j]) })
	newest := sorted[len(sorted)-1]
	seenDay := map[string]bool{}
	var out []time.Time
	for _, s := range sorted {
		age := now.Sub(s)
		day := s.In(loc).Format("2006-01-02")
		first := !seenDay[day]
		seenDay[day] = true
		switch {
		case s.Equal(newest), age < KeepHourly:
		case age < KeepDaily && first:
		default:
			out = append(out, s)
		}
	}
	return out
}

/* SnapPressed says whether a disk is too full for snapshots: less than a
 * twentieth free (Fits' margin). */
func SnapPressed(bytes, free int64) bool { return bytes > 0 && free < bytes/20 }

/* SnapPath checks a path within a disk, as the page sends it: relative,
 * clean, slash-separated, not up and out, not into the snapshots
 * themselves. "" is the disk's top. */
func SnapPath(p string) error {
	if p == "" {
		return nil
	}
	switch {
	case len(p) > 4096 || strings.ContainsAny(p, "\x00\\"):
		return fmt.Errorf("%q is not a path on a disk", p)
	case strings.HasPrefix(p, "/") || path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../"):
		return fmt.Errorf("%q is not a path within a disk", p)
	case p == SnapDir || strings.HasPrefix(p, SnapDir+"/"):
		return fmt.Errorf("the snapshots are not themselves restored")
	}
	return nil
}

// RestoringPrefix starts the folder a restore is copied into before it takes its name.
const RestoringPrefix = ".panel-restore-"

/* RestoredName is the name a file or folder is restored as when its own
 * is taken: "report (17 Oct 14.00).docx" -- the snapshot's time, here --
 * then with 2, 3... after it. taken says whether a name is. */
func RestoredName(name string, isDir bool, at time.Time, loc *time.Location, taken func(string) bool) string {
	if !taken(name) {
		return name
	}
	stem, ext := name, ""
	if !isDir {
		if e := filepath.Ext(name); e != "" && e != name && len(e) <= 8 {
			stem, ext = strings.TrimSuffix(name, e), e
		}
	}
	when := at.In(loc).Format("2 Jan 2006 15.04")
	for i := 1; ; i++ {
		n := stem + " (" + when + ")" + ext
		if i > 1 {
			n = fmt.Sprintf("%s (%s, %d)%s", stem, when, i, ext)
		}
		if !taken(n) {
			return n
		}
	}
}

// SnapEntry is a file or folder in a snapshot, as the page lists it.
type SnapEntry struct {
	Name  string    `json:"name"`
	Dir   bool      `json:"dir,omitempty"`
	Link  bool      `json:"link,omitempty"`
	Bytes int64     `json:"bytes"`
	MTime time.Time `json:"mtime"`
	// Now says what is at the same place on the disk today: "same", "changed", "gone".
	Now string `json:"now"`
}

// MaxSnapEntries is the most a folder lists; the rest are said to be there.
const MaxSnapEntries = 2000
