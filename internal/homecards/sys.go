// Package homecards builds the Home cards the panel's own modules offer
// (1.99.0), from what those modules already read. Pure functions of their
// inputs, so each card is tested without a machine under it; the module
// daemons call them from GET /cards, and the core calls its own.
//
// Everything a card says was said by Home's own code until 1.99.0, and the
// reasons it says it that way are kept with it here.
package homecards

import (
	"net/http"
	"strings"

	"panel/internal/cards"
	"panel/internal/sysinfo"
)

// Status is the sys module's card: processor load, memory, the fullest
// disk, the uptime.
func Status(s sysinfo.Report) cards.Card {
	c := cards.Card{Type: cards.TypeNumber, Level: cards.LevelGood}
	n := &cards.Number{Unit: "%", Decimals: 1, Caption: "processor load"}
	c.Number = n
	if s.CPU != nil {
		n.Value = cards.F(s.CPU.Busy)
		n.Bar = cards.F(s.CPU.Busy)
	}
	if s.Host.NCPU > 0 {
		cores := " cores"
		if s.Host.NCPU == 1 {
			cores = " core"
		}
		n.Caption += " · " + itoa(s.Host.NCPU) + cores
	}

	/* Which filesystem, not just how full: an appliance has several -- a
	 * read-only root, /boot, the data partition -- and they fill for
	 * different reasons. The label carries the mount point, so the figure
	 * names the thing it is about. */
	var busiest *sysinfo.Disk
	for i := range s.Disks {
		if busiest == nil || s.Disks[i].UsedPct > busiest.UsedPct {
			busiest = &s.Disks[i]
		}
	}
	mem := "-"
	if s.Memory != nil {
		mem = cards.Pct(s.Memory.UsedPct)
	}
	diskLabel, disk := "Busiest disk", "-"
	if busiest != nil {
		disk = cards.Pct(busiest.UsedPct)
		if busiest.MountPoint != "" {
			diskLabel = "Busiest · " + busiest.MountPoint
		}
	}
	n.Figures = []cards.Figure{{Label: "Memory", Value: mem}, {Label: diskLabel, Value: disk}}

	/* Facts for Home's tiles on a machine that is not a router (1.167.0,
	 * decision 286): Memory and processor, and Storage from the disk the
	 * system is on when there is no NAS. */
	c.Facts = map[string]float64{}
	if s.CPU != nil {
		c.Facts["cpu_pct"] = s.CPU.Busy
	}
	if s.Memory != nil {
		c.Facts["mem_pct"] = s.Memory.UsedPct
		c.Facts["mem_bytes"] = float64(s.Memory.TotalBytes)
	}
	for _, d := range s.Disks {
		if d.MountPoint == "/" {
			c.Facts["root_free"], c.Facts["root_bytes"] = float64(d.AvailBytes), float64(d.TotalBytes)
		}
	}
	if s.Host.UptimeSec > 0 {
		c.Pill = &cards.Pill{Text: cards.Duration(float64(s.Host.UptimeSec)) + " uptime"}
		// For the status line's "online for 19 days", the evidence beside
		// "everything is working".
		c.Facts["uptime_sec"] = float64(s.Host.UptimeSec)
	}
	/* A full disk stops the panel writing its own database: a real problem
	 * rather than a number to display. 90% is "enough warning to act". */
	if busiest != nil && busiest.UsedPct >= 90 {
		c.Level, c.Msg = cards.LevelBad, "a disk is nearly full"
	}
	return c
}

func itoa(n int) string { return cards.Count(int64(n)) }

// Wants says GET /cards asked for this card: ?ids=a,b, or every card when
// none are named.
func Wants(r *http.Request, id string) bool {
	ids := r.URL.Query().Get("ids")
	if ids == "" {
		return true
	}
	for _, x := range strings.Split(ids, ",") {
		if x == id {
			return true
		}
	}
	return false
}
