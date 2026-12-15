package homecards

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"panel/internal/cards"
	"panel/internal/nas"
)

// NASDisk is one of the panel's disks, as Home's Disks card needs it (1.119.0).
type NASDisk struct {
	Name    string
	Mounted bool
	Mirror  bool
	Missing int
	Op      string
	Copied  int
	Errors  int64
	// Damaged is what the last monthly check found and could not repair.
	Damaged     int64
	Bytes, Free int64
}

/* Disks is the NAS's disks on Home (decision 113): a mirror with a disk
 * missing, a disk not plugged in, damage the check could not repair and
 * disk errors before anything else; then a copy under way; then all well. */
func Disks(ds []NASDisk) cards.Card {
	c := cards.Card{Type: cards.TypeStatus, Level: cards.LevelGood, Status: &cards.Status{}}
	/* Facts for Home's Storage and Disks tiles (1.167.0, decision 288):
	 * free and size over the disks mounted, how many disks, how many
	 * mirrored. */
	c.Facts = map[string]float64{"disks": float64(len(ds))}
	for _, d := range ds {
		if d.Mounted {
			c.Facts["free"] += float64(d.Free)
			c.Facts["bytes"] += float64(d.Bytes)
		}
		if d.Mirror {
			c.Facts["mirrors"]++
		}
	}
	if len(ds) == 0 {
		c.Status.Text = "No disk is in use yet"
		return c
	}
	for _, d := range ds {
		c.Status.Rows = append(c.Status.Rows, diskRow(d))
	}
	if len(c.Status.Rows) > 12 {
		c.Status.Rows = c.Status.Rows[:12]
	}
	bad := func(level, msg, detail string) {
		if c.Level == cards.LevelBad || (c.Level == cards.LevelWarn && level == cards.LevelWarn) {
			return
		}
		c.Level, c.Msg = level, msg
		c.Status.Text = strings.ToUpper(msg[:1]) + msg[1:]
		c.Status.Detail = detail
	}
	var copying []string
	for _, d := range ds {
		switch {
		case !d.Mounted:
			bad(cards.LevelBad, d.Name+" is not plugged in", "It is mounted again when it is plugged in.")
		case d.Missing > 0:
			bad(cards.LevelBad, "a disk of the mirror "+d.Name+" is missing",
				"Its files are there from the other disk. Plug it back in, or put another in its place on the NAS page.")
		case d.Damaged > 0:
			bad(cards.LevelBad, fmt.Sprintf("the check of %s found %d damaged %s it could not repair", d.Name, d.Damaged,
				plural(d.Damaged, "copy", "copies")), "The NAS page says more.")
		case d.Errors > 0:
			bad(cards.LevelWarn, fmt.Sprintf("%s's %s had %d read or write %s", d.Name,
				map[bool]string{true: "disks have", false: "disk has"}[d.Mirror], d.Errors, plural(d.Errors, "error", "errors")),
				"A disk with errors may be failing.")
		case d.Bytes > 0 && d.Free*10 < d.Bytes:
			bad(cards.LevelWarn, d.Name+" is nearly full", "")
		}
		if d.Mounted && d.Op != "" {
			copying = append(copying, d.Name)
		}
	}
	if c.Level != cards.LevelGood {
		return c
	}
	mirrors := int(c.Facts["mirrors"])
	c.Status.Text = fmt.Sprintf("%d %s, all well", len(ds), plural(int64(len(ds)), "disk", "disks"))
	if mirrors > 0 {
		c.Status.Detail = fmt.Sprintf("%d mirrored", mirrors)
	}
	if len(copying) > 0 {
		c.Status.Detail = strings.Join(copying, " and ") + ": copying onto both disks"
	}
	return c
}

func plural(n int64, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

/* Shares is who is using the shares now (1.167.0, decision 288): a row a
 * person on a machine, with the shares open there and since when. Facts
 * for Home's Shares tile: how many shares, how many people now. */
func Shares(shares int, sessions []nas.Session) cards.Card {
	c := cards.Card{Type: cards.TypeList, Level: cards.LevelGood, List: &cards.List{Rows: []cards.Row{}}}
	people := map[string]bool{}
	for _, s := range sessions {
		people[s.User] = true
		r := cards.Row{Name: s.User, Detail: "on " + s.Machine + ", nothing open"}
		if len(s.Shares) > 0 {
			r.Detail = "on " + s.Machine + " · " + strings.Join(s.Shares, ", ")
			r.When = s.Since.UTC().Format(time.RFC3339)
		}
		c.List.Rows = append(c.List.Rows, r)
	}
	c.Facts = map[string]float64{"shares": float64(shares), "people": float64(len(people))}
	c.List.Empty = "Nobody is using the shares now"
	if shares == 0 {
		c.List.Empty = "No folder is shared yet"
	}
	return c
}

/* diskRow is one disk, for the Fleet page's look (1.185.0, decision 374):
 * what is wrong with it, else mirrored or not and how much is free. */
func diskRow(d NASDisk) cards.Row {
	r := cards.Row{Name: d.Name}
	switch {
	case !d.Mounted:
		r.Detail, r.Level = "not plugged in", cards.LevelBad
	case d.Missing > 0:
		r.Detail, r.Level = "a disk of the mirror is missing", cards.LevelBad
	case d.Damaged > 0:
		r.Detail, r.Level = fmt.Sprintf("%d damaged %s the check could not repair", d.Damaged, plural(d.Damaged, "copy", "copies")), cards.LevelBad
	case d.Errors > 0:
		r.Detail, r.Level = fmt.Sprintf("%d read or write %s", d.Errors, plural(d.Errors, "error", "errors")), cards.LevelWarn
	default:
		kind := "One disk"
		if d.Mirror {
			kind = "Mirrored"
		}
		r.Detail = kind + " \u00b7 " + Size(d.Free) + " free of " + Size(d.Bytes)
		if d.Free*10 < d.Bytes {
			r.Level = cards.LevelWarn
		}
	}
	return r
}

/* Size is a number of bytes as the pages write it: "1.2T", "64G", "512B".
 * Under ten, one decimal, none when it is nought; a whole number of bytes
 * has none to show. Never asked of less than nothing. */
func Size(n int64) string {
	units := []string{"B", "K", "M", "G", "T"}
	v := float64(n)
	i := 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if v < 10 {
		s := strconv.FormatFloat(v, 'f', 1, 64)
		return strings.TrimSuffix(s, ".0") + units[i]
	}
	return strconv.FormatFloat(v, 'f', 0, 64) + units[i]
}
