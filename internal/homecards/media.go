package homecards

import (
	"fmt"
	"strings"

	"panel/internal/cards"
	"panel/internal/jellyfin"
)

/* NowPlaying is Media's Home card (1.108.0; design/appliances.md,
 * "Containers and Media"): what Jellyfin's clients are playing, one row
 * each, with Pause or Resume and Stop for a client that takes them from
 * elsewhere. The buttons carry the permission they need, apps.control;
 * Home shows them only to accounts that hold it, and the module checks it
 * again.
 *
 * Only what is playing: a client that is open and idle is on the Media
 * page, not here. connected is whether the panel has a key; problem is
 * why the sessions could not be read. */
func NowPlaying(sessions []jellyfin.Session, connected bool, problem string) cards.Card {
	c := cards.Card{Type: cards.TypeList, Level: cards.LevelGood, List: &cards.List{Rows: []cards.Row{}}}
	switch {
	case !connected:
		c.List.Empty = "Connect Jellyfin on the Media page to see what is playing."
		return c
	case problem != "":
		c.Level, c.Msg = cards.LevelWarn, problem
		c.List.Empty = problem
		return c
	}
	for _, s := range sessions {
		if !s.Playing {
			continue
		}
		row := cards.Row{Key: s.ID, Name: s.Title}
		var detail []string
		if s.Subtitle != "" {
			detail = append(detail, s.Subtitle)
		}
		where := s.Device
		if where == "" {
			where = s.Client
		}
		if s.User != "" {
			where += " (" + s.User + ")"
		}
		if where != "" {
			detail = append(detail, "on "+where)
		}
		row.Detail = strings.Join(detail, " · ")
		if s.Length > 0 {
			row.Cols = append(row.Cols, cards.Col{Text: clock(s.Position) + " / " + clock(s.Length)})
		}
		if s.Paused {
			row.Cols = append(row.Cols, cards.Col{Text: "Paused", Idle: true})
		}
		if s.Control {
			act := func(label, command string) cards.Action {
				return cards.Action{Label: label, Post: "/command", Perm: "apps.control",
					Args: map[string]string{"session": s.ID, "command": command}}
			}
			if s.Paused {
				row.Actions = append(row.Actions, act("Resume", "resume"))
			} else {
				row.Actions = append(row.Actions, act("Pause", "pause"))
			}
			row.Actions = append(row.Actions, act("Stop", "stop"))
		}
		c.List.Rows = append(c.List.Rows, row)
	}
	c.List.Empty = "Nothing is playing."
	if n := len(c.List.Rows); n > 0 {
		c.Note = fmt.Sprintf("%d playing", n)
	}
	return c
}

// clock is seconds as 1:02:03, or 12:04 under an hour.
func clock(s int64) string {
	if s < 0 {
		s = 0
	}
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}
