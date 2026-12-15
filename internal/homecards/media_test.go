package homecards

import (
	"strings"
	"testing"

	"panel/internal/jellyfin"
)

func TestNowPlayingShowsWhatPlaysWithItsControls(t *testing.T) {
	c := NowPlaying([]jellyfin.Session{
		{ID: "s1", Title: "The Sound", Subtitle: "Night Trains, S1 E4", Device: "Living room", User: "anna",
			Position: 604, Length: 2700, Playing: true, Control: true},
		{ID: "s2", Title: "Heat", Device: "Phone", Position: 3725, Length: 10200, Playing: true, Paused: true, Control: true},
		{ID: "s3", Title: "Blue", Device: "Kitchen", Playing: true}, // takes no commands
		{ID: "s4", Device: "Firefox"}, // open, playing nothing
	}, true, "")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	rows := c.List.Rows
	if len(rows) != 3 || c.Note != "3 playing" {
		t.Fatalf("rows %d, note %q", len(rows), c.Note)
	}
	if rows[0].Detail != "Night Trains, S1 E4 · on Living room (anna)" || rows[0].Cols[0].Text != "10:04 / 45:00" {
		t.Errorf("row 1: %+v", rows[0])
	}
	labels := func(i int) string {
		var s []string
		for _, a := range rows[i].Actions {
			s = append(s, a.Label+":"+a.Args["command"]+":"+a.Perm)
		}
		return strings.Join(s, " ")
	}
	if labels(0) != "Pause:pause:apps.control Stop:stop:apps.control" {
		t.Errorf("playing: %s", labels(0))
	}
	if labels(1) != "Resume:resume:apps.control Stop:stop:apps.control" || rows[1].Cols[0].Text != "1:02:05 / 2:50:00" ||
		rows[1].Cols[1].Text != "Paused" {
		t.Errorf("paused: %s %+v", labels(1), rows[1].Cols)
	}
	if len(rows[2].Actions) != 0 {
		t.Error("buttons for a client that takes no commands")
	}
	if c := NowPlaying(nil, false, ""); c.Validate() != nil || !strings.Contains(c.List.Empty, "Connect") {
		t.Errorf("not connected: %+v", c.List)
	}
	if c := NowPlaying(nil, true, "Jellyfin is not answering"); c.Level != "warn" || c.Msg == "" {
		t.Errorf("a problem: %+v", c)
	}
}
