package homecards

import (
	"testing"

	"panel/internal/cards"
)

/* The apps on Home (1.167.0): one switched on and not answering first,
 * else how many run; the figures for the Apps tile. */
func TestTheAppsCard(t *testing.T) {
	jf := App{Name: "Jellyfin", On: true, Answering: true, Update: true}
	st := App{Name: "Syncthing", On: true, Answering: true}
	off := App{Name: "Plex"}
	c := Apps([]App{jf, st, off})
	f := c.Facts
	if c.Level != cards.LevelGood || c.Status.Text != "2 of 3 apps running" || c.Status.Detail != "1 with an update" ||
		f["installed"] != 3 || f["running"] != 2 || f["stopped"] != 1 || f["failing"] != 0 || f["updates"] != 1 {
		t.Errorf("all well: %+v %v", c.Status, f)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("the card's shape: %v", err)
	}
	if c := Apps([]App{st}); c.Status.Text != "1 of 1 app running" || c.Status.Detail != "" {
		t.Errorf("one: %+v", c.Status)
	}
	down := st
	down.Answering = false
	c = Apps([]App{jf, down})
	if c.Level != cards.LevelWarn || c.Msg != "Syncthing is not answering" || c.Status.Text != "Not answering: Syncthing" || c.Facts["failing"] != 1 {
		t.Errorf("not answering: %+v %+v", c, c.Status)
	}
	jdown := jf
	jdown.Answering = false
	if c := Apps([]App{jdown, down}); c.Msg != "Jellyfin and 1 more are not answering" {
		t.Errorf("two: %q", c.Msg)
	}
	if c := Apps(nil); c.Status.Text != "No app is installed yet" || c.Facts["installed"] != 0 || c.Level != cards.LevelGood {
		t.Errorf("none: %+v", c)
	}
}

// A row an app, for the Fleet page's look (1.185.0).
func TestTheAppsCardHasARowAnApp(t *testing.T) {
	c := Apps([]App{{Name: "Jellyfin", On: true, Answering: true, Update: true}, {Name: "Immich", On: true}, {Name: "Syncthing"}})
	want := []string{"Jellyfin|running · an update is ready|", "Immich|not answering|warn", "Syncthing|stopped|"}
	if len(c.Status.Rows) != 3 {
		t.Fatalf("rows: %+v", c.Status.Rows)
	}
	for i, r := range c.Status.Rows {
		if got := r.Name + "|" + r.Detail + "|" + r.Level; got != want[i] {
			t.Errorf("%s, not %s", got, want[i])
		}
	}
	var many []App
	for i := 0; i < 13; i++ {
		many = append(many, App{Name: "a", On: true, Answering: true})
	}
	if c := Apps(many); len(c.Status.Rows) != 12 || c.Validate() != nil || c.Facts["running"] != 13 {
		t.Errorf("thirteen: %d %v", len(c.Status.Rows), c.Facts)
	}
}
