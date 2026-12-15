package nas

import (
	"strings"
	"testing"
	"time"
)

func TestOtherPanelsBackupsAreKeptAMonthBack(t *testing.T) {
	now := time.Date(2026, 10, 11, 3, 0, 0, 0, time.UTC)
	var list []KeptBackup
	// One each night for 60 nights, and two on the last.
	for d := 0; d < 60; d++ {
		list = append(list, KeptBackup{Name: "n" + itoa(d) + ".panelbackup", At: now.Add(-time.Duration(d)*24*time.Hour - time.Minute)})
	}
	list = append(list, KeptBackup{Name: "now.panelbackup", At: now})
	gone := map[string]bool{}
	for _, n := range ToRemove(list, now) {
		gone[n] = true
	}
	var kept []string
	for _, b := range list {
		if !gone[b.Name] {
			kept = append(kept, b.Name)
		}
	}
	// The newest; the newest of each of the last 7 days (now is day 0's); one in each of 4 weeks.
	want := "n1 n2 n3 n4 n5 n6 n7 n14 n21 n28 now"
	got := strings.ReplaceAll(strings.Join(sortedNames(kept), " "), ".panelbackup", "")
	if got != want {
		t.Errorf("kept %s, not %s", got, want)
	}
	// The newest stays, however old.
	if r := ToRemove([]KeptBackup{{Name: "old", At: now.Add(-400 * 24 * time.Hour)}}, now); len(r) != 0 {
		t.Errorf("the only one removed: %v", r)
	}
	// One from the future (a clock set wrong) counts as today's.
	if r := ToRemove([]KeptBackup{{Name: "a", At: now.Add(time.Hour)}, {Name: "b", At: now}}, now); strings.Join(r, ",") != "b" {
		t.Errorf("from the future: %v", r)
	}
	// Days ahead, too: not each a day of its own.
	if r := ToRemove([]KeptBackup{{Name: "a", At: now.Add(72 * time.Hour)}, {Name: "b", At: now.Add(48 * time.Hour)}, {Name: "c", At: now}}, now); strings.Join(r, ",") != "b,c" {
		t.Errorf("days ahead: %v", r)
	}
	// The fourth week runs to its 34th day: the only one in it stays.
	if r := ToRemove([]KeptBackup{{Name: "a", At: now}, {Name: "b", At: now.Add(-34*24*time.Hour - time.Hour)}}, now); len(r) != 0 {
		t.Errorf("the 34th day: %v", r)
	}
}

func TestABackupFolderIsOnlyOneThePanelMakes(t *testing.T) {
	ats := []string{"/srv/disk1"}
	key := "0123456789ABCDEF"
	ok := BackupFolder("/srv/disk1", key)
	if ok != "/srv/disk1/panel-backups/0123456789abcdef" || !CheckBackupFolder(ok, ats) {
		t.Fatalf("%s", ok)
	}
	for _, bad := range []string{"/srv/disk2/panel-backups/0123456789abcdef", "/srv/disk1/other/0123456789abcdef",
		"/srv/disk1/panel-backups/0123456789abcdeg", "/srv/disk1/panel-backups/../etc", "/srv/disk1/x/panel-backups/0123456789abcdef",
		"/srv/disk1/panel-backups/0123456789abcdef/", "/srv/disk1/./panel-backups/0123456789abcdef"} {
		if CheckBackupFolder(bad, ats) {
			t.Errorf("%s taken", bad)
		}
	}
	for n, want := range map[string]bool{"media-2026-10-11-0300.panelbackup": true, "../x.panelbackup": false, "a/b.panelbackup": false,
		"x.tar": false, ".panelbackup": false, "a..b.panelbackup": false} {
		if ValidBackupName(n) != want {
			t.Errorf("%s: %v", n, !want)
		}
	}
}

func itoa(n int) string {
	if n < 10 {
		return string(rune('0' + n))
	}
	return itoa(n/10) + string(rune('0'+n%10))
}

func sortedNames(l []string) []string {
	out := append([]string(nil), l...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if less(out[j], out[i]) {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func less(a, b string) bool {
	na, nb := strings.HasPrefix(a, "n"), strings.HasPrefix(b, "n")
	if na && nb {
		x, y := strings.TrimSuffix(a[1:], ".panelbackup"), strings.TrimSuffix(b[1:], ".panelbackup")
		if len(x) != len(y) {
			return len(x) < len(y)
		}
		return x < y
	}
	return na && !nb
}
