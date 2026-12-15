package houseclock

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTheZoneIsReadWhereTheSystemKeepsIt(t *testing.T) {
	dir := t.TempDir()
	lt, tz := filepath.Join(dir, "localtime"), filepath.Join(dir, "timezone")
	LocaltimePath, TimezonePath = lt, tz
	t.Cleanup(func() { LocaltimePath, TimezonePath = "/etc/localtime", "/etc/timezone" })
	t.Setenv("TZ", "")
	if z := Detect(); z != "UTC" {
		t.Errorf("nothing set: %q", z)
	}
	os.WriteFile(tz, []byte("Europe/Amsterdam\n"), 0o644)
	if z := Detect(); z != "Europe/Amsterdam" {
		t.Errorf("/etc/timezone: %q", z)
	}
	os.Symlink("/usr/share/zoneinfo/America/New_York", lt)
	if z := Detect(); z != "America/New_York" {
		t.Errorf("the link wins: %q", z)
	}
	os.Remove(lt)
	os.Symlink("../usr/share/zoneinfo/Etc/UTC", lt)
	if z := Detect(); z != "UTC" {
		t.Errorf("Etc/UTC: %q", z)
	}
	t.Setenv("TZ", ":Asia/Tokyo")
	if z := Detect(); z != "Asia/Tokyo" {
		t.Errorf("TZ: %q", z)
	}
}

func TestOnlyAZonesShapeIsTaken(t *testing.T) {
	for z, ok := range map[string]bool{"Europe/Amsterdam": true, "America/Argentina/Buenos_Aires": true, "UTC": true, "Etc/GMT+2": true,
		"America/Port-au-Prince": true, "": false, "../etc/passwd": false, "Europe/../../x": false, "/Europe/Amsterdam": false,
		"Europe/": false, "Europe Amsterdam": false, "Europe/Amsterdam;reboot": false, "-x": false} {
		if Valid(z) != ok {
			t.Errorf("%q: %v", z, !ok)
		}
	}
}
