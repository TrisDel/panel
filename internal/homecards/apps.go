package homecards

import (
	"fmt"

	"panel/internal/cards"
)

// App is one installed app, as Home's Apps tile needs it (1.167.0).
type App struct {
	Name      string
	On        bool // switched on: it should be running
	Answering bool // its web page answers
	Update    bool // a newer one is offered
}

/* Apps is the Self-hosted apps on Home (1.167.0, decision 286): one that
 * is on and does not answer first, then how many run. Facts for the Apps
 * tile: installed, running, stopped, failing, updates. */
func Apps(as []App) cards.Card {
	c := cards.Card{Type: cards.TypeStatus, Level: cards.LevelGood, Status: &cards.Status{}}
	f := map[string]float64{"installed": float64(len(as))}
	var failing []string
	for _, a := range as {
		switch {
		case a.On && a.Answering:
			f["running"]++
		case a.On:
			f["failing"]++
			failing = append(failing, a.Name)
		default:
			f["stopped"]++
		}
		if a.Update {
			f["updates"]++
		}
	}
	c.Facts = f
	for _, a := range as {
		if len(c.Status.Rows) == 12 {
			break
		}
		r := cards.Row{Name: a.Name, Detail: "running"}
		switch {
		case a.On && !a.Answering:
			r.Detail, r.Level = "not answering", cards.LevelWarn
		case !a.On:
			r.Detail = "stopped"
		}
		if a.Update {
			r.Detail += " \u00b7 an update is ready"
		}
		c.Status.Rows = append(c.Status.Rows, r)
	}
	switch {
	case len(as) == 0:
		c.Status.Text = "No app is installed yet"
	case len(failing) > 0:
		c.Level, c.Msg = cards.LevelWarn, failing[0]+" is not answering"
		if len(failing) > 1 {
			c.Msg = fmt.Sprintf("%s and %d more are not answering", failing[0], len(failing)-1)
		}
		c.Status.Text = "Not answering: " + failing[0]
		c.Status.Detail = "The Self-hosted page says more."
	default:
		c.Status.Text = fmt.Sprintf("%d of %d %s running", int(f["running"]), len(as), plural(int64(len(as)), "app", "apps"))
		if f["updates"] > 0 {
			c.Status.Detail = fmt.Sprintf("%d with an update", int(f["updates"]))
		}
	}
	return c
}
