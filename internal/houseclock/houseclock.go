/* Package houseclock is the machine's time zone by name (1.195.0;
 * design/appliances.md, decision 388): what pause schedules, daily
 * allowances and every "until 07:00" are read in -- the house's clock.
 *
 * Go knows the zone it loaded (time.Local) but not its name. The name is
 * where the system keeps it: TZ, else what /etc/localtime links to, else
 * /etc/timezone. Read once, when the program starts -- before a sandbox
 * shuts /etc away, and as Go reads time.Local: a zone changed afterwards
 * reaches a program when it starts again, which is why setting one
 * restarts the panel. */
package houseclock

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Paths are where the zone is read from; a test's otherwise.
var (
	LocaltimePath = "/etc/localtime"
	TimezonePath  = "/etc/timezone"
)

var name = Detect()

// Name is the zone the program started in: "Europe/Amsterdam", or "UTC".
func Name() string { return name }

/* Detect reads the zone's name now. "UTC" when nothing says otherwise --
 * as Go itself takes a machine with no /etc/localtime. */
func Detect() string {
	if tz := strings.TrimPrefix(os.Getenv("TZ"), ":"); tz != "" && !strings.HasPrefix(tz, "/") {
		return Normal(tz)
	}
	if target, err := os.Readlink(LocaltimePath); err == nil {
		if i := strings.Index(target, "zoneinfo/"); i >= 0 {
			z := target[i+len("zoneinfo/"):]
			z = strings.TrimPrefix(strings.TrimPrefix(z, "posix/"), "right/")
			return Normal(z)
		}
	}
	if b, err := os.ReadFile(TimezonePath); err == nil {
		if z := strings.TrimSpace(string(b)); z != "" {
			return Normal(z)
		}
	}
	return "UTC"
}

// Normal is a zone's name as the panel says it: the UTC aliases are "UTC".
func Normal(z string) string {
	z = filepath.Clean(strings.TrimSpace(z))
	switch z {
	case "Etc/UTC", "Etc/UCT", "UCT", "Etc/Universal", "Universal", "Etc/Zulu", "Zulu", "Etc/GMT", "GMT", "Etc/GMT0", "GMT0",
		"Etc/GMT+0", "Etc/GMT-0", "Etc/Greenwich", "Greenwich", "UTC":
		return "UTC"
	}
	return z
}

// IsUTC says the zone is UTC, which a house is very seldom in: a machine nobody set.
func IsUTC(z string) bool { return Normal(z) == "UTC" }

/* Valid says a zone's name has the shape of one -- "Area/Place",
 * "Area/Place/Sub", or one word ("UTC") -- and nothing that would leave
 * the zone database ("..", a leading "/"). Whether the machine knows it is
 * the system's to say. */
func Valid(z string) bool {
	if z == "" || len(z) > 64 || strings.HasPrefix(z, "/") || strings.HasSuffix(z, "/") {
		return false
	}
	for _, part := range strings.Split(z, "/") {
		if part == "" || part == "." || part == ".." || strings.HasPrefix(part, "-") {
			return false
		}
		for _, r := range part {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '+') {
				return false
			}
		}
	}
	return true
}

// Offset is the zone's offset from UTC at t, in seconds.
func Offset(t time.Time) int {
	_, off := t.Zone()
	return off
}
