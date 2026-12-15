package api

import (
	"context"
	"strconv"
	"time"

	"panel/internal/cards"
	"panel/internal/store"
)

/* App updates in Activity and notifications (1.212.0; the broker's
 * apps_newer.go). The broker looks once a day for a newer small version
 * of each installed app; this looks at what it found every quarter hour
 * and says it once a version -- in Activity, and to whoever chose "App
 * updates" under their account's Notifications. And the day before an
 * update's way back goes, that it is about to. Once each, by the moment's
 * dedupe key. */

// appUpdatesEvery is how often the broker's findings are looked at.
var appUpdatesEvery = 15 * time.Minute

func (s *Server) appUpdatesLoop(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(2 * time.Minute):
	}
	t := time.NewTicker(appUpdatesEvery)
	defer t.Stop()
	for {
		s.appUpdatesTick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Server) appUpdatesTick(ctx context.Context) {
	var got struct {
		Unavailable string `json:"unavailable"`
		Newer       []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Version string `json:"version"`
			From    string `json:"from"`
		} `json:"newer"`
		Undo []struct {
			ID    string    `json:"id"`
			Name  string    `json:"name"`
			From  string    `json:"from"`
			To    string    `json:"to"`
			Until time.Time `json:"until"`
			Bytes int64     `json:"bytes"`
		} `json:"undo"`
	}
	if err := s.moduleGetAs(ctx, "apps", "/newer", "apps.access", &got); err != nil || got.Unavailable != "" {
		return
	}
	for _, n := range got.Newer {
		s.addMoment(ctx, store.Moment{Source: "apps", Kind: "appupdate", Level: cards.LevelGood, Link: "m/apps",
			Text:   n.Name + " " + n.Version + " is out",
			Detail: "This panel runs " + n.Name + " " + n.From + ". panel hasn't tested " + n.Version + " yet: it checks it on this machine when you update, and you can undo it for 14 days.",
			Dedupe: "apps:newer:" + n.ID + ":" + n.Version})
	}
	for _, u := range got.Undo {
		left := time.Until(u.Until)
		if left <= 0 || left > 24*time.Hour {
			continue
		}
		s.addMoment(ctx, store.Moment{Source: "apps", Kind: "appundo", Level: cards.LevelWarn, Link: "m/apps",
			Text:   n2(u.Name) + " update to " + u.To + " can be undone until " + u.Until.Local().Format("15:04 on 2 Jan 2006"),
			Detail: "Then panel removes " + u.Name + " " + u.From + " and the copy of its data from before (" + humanBytes(u.Bytes) + "). Undo it before then, or press Keep.",
			Dedupe: "apps:undo:" + u.ID + ":" + strconv.FormatInt(u.Until.Unix(), 10)})
	}
}

// n2 is a name with "'s": "Jellyfin's".
func n2(name string) string { return name + "'s" }

// humanBytes is a size in words: "3.2 GB".
func humanBytes(b int64) string {
	const unit = 1000
	if b < unit {
		return strconv.FormatInt(b, 10) + " bytes"
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return strconv.FormatFloat(float64(b)/float64(div), 'f', 1, 64) + " " + string("kMGTPE"[exp]) + "B"
}
