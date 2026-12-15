package api

import (
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"panel/internal/cards"
	"panel/internal/httpx"
	"panel/internal/outage"
	"panel/internal/store"
)

/* The internet's outages (1.190.0; design/appliances.md, decision 378):
 * the line's rounds read from the net module every minute, the outages in
 * them found (internal/outage), kept for a year, said on Home's activity
 * when each ends, and listed on the Status page with a file to give the
 * provider. */

// outagesEvery is how often the rounds are read: the net module keeps five minutes of them.
const outagesEvery = time.Minute

type outageWatch struct {
	mu      sync.Mutex
	tr      outage.Tracker
	read    bool   // the rounds have been read at least once
	problem string // why they cannot be: the module not answering, echoes not allowed
}

func (s *Server) followOutages(ctx context.Context) {
	w := &s.outages
	w.mu.Lock()
	since := w.tr.Last()
	w.mu.Unlock()
	path := "/line/rounds"
	if !since.IsZero() {
		path += "?since=" + strconv.FormatInt(since.Unix(), 10)
	}
	var reply struct {
		Rounds      []outage.Round `json:"rounds"`
		Unavailable string         `json:"unavailable"`
	}
	if err := s.moduleGetAs(ctx, "net", path, "net.access", &reply); err != nil {
		w.mu.Lock()
		w.problem = "the network module is not answering"
		w.mu.Unlock()
		return
	}
	w.mu.Lock()
	ended := w.tr.Feed(reply.Rounds)
	w.read, w.problem = true, ""
	if reply.Unavailable != "" && len(reply.Rounds) == 0 {
		w.problem = "the line cannot be echoed: " + reply.Unavailable
	}
	w.mu.Unlock()
	for _, o := range ended {
		added, err := s.cfg.Store.AddOutage(ctx, store.Outage{Start: o.Start, End: o.End, Rounds: o.Rounds,
			GatewayAsked: o.GatewayAsked, GatewayUp: o.GatewayUp, Cut: o.Cut})
		if err != nil {
			s.cfg.Logger.Printf("outages: %v", err)
			continue
		}
		if !added {
			continue
		}
		s.cfg.Logger.Printf("outages: the internet was down %s, from %s", lengthWords(o.Length()), o.Start.Local().Format("15:04:05"))
		words, facts := s.outageNotice(ctx, o)
		s.addMoment(ctx, store.Moment{TS: o.End, Source: "core", Kind: "outage", Level: cards.LevelWarn,
			Text: "The internet was down for " + lengthWords(o.Length()), Detail: outageDetail(o), Link: "m/sys",
			Words: words, Facts: facts})
	}
}

/* lengthWords is a length as a person says it: "a minute", "4 minutes",
 * "1 hour 5 minutes". Rounded to the minute: the rounds are ten seconds
 * apart, and seconds would claim more than was measured. */
func lengthWords(d time.Duration) string {
	m := int((d + 30*time.Second) / time.Minute)
	if m < 1 {
		m = 1
	}
	plural := func(n int, one string) string {
		if n == 1 {
			return "1 " + one
		}
		return strconv.Itoa(n) + " " + one + "s"
	}
	if m < 60 {
		if m == 1 {
			return "a minute"
		}
		return plural(m, "minute")
	}
	h, rest := m/60, m%60
	if rest == 0 {
		return plural(h, "hour")
	}
	return plural(h, "hour") + " " + plural(rest, "minute")
}

// outageDetail is its times and its side, for the activity line.
func outageDetail(o outage.Outage) string {
	d := o.Start.Local().Format("15:04") + " to " + o.End.Local().Format("15:04")
	if o.Cut {
		d = "from " + o.Start.Local().Format("15:04") + "; the panel stopped watching at " + o.End.Local().Format("15:04")
	}
	if c := o.Cause(); c != "" {
		d += " · " + c
	}
	return d
}

/* outageNotice is how the notification puts it (1.210.0): the times as
 * facts -- a box in the email -- and the words what was learnt of why. */
func (s *Server) outageNotice(ctx context.Context, o outage.Outage) (string, []store.Fact) {
	start, end := o.Start.Local(), o.End.Local()
	facts := []store.Fact{{Name: "Down at", Value: start.Format("15:04")}}
	words := "It's back now."
	if o.Cut {
		facts = append(facts, store.Fact{Name: "Stopped watching", Value: end.Format("15:04")})
		words = "panel stopped watching before it came back, so it may have been longer."
	} else {
		facts = append(facts, store.Fact{Name: "Back at", Value: end.Format("15:04")})
	}
	if c := o.Cause(); c != "" {
		words += " " + upFirst(c) + "."
	}
	day := time.Date(end.Year(), end.Month(), end.Day(), 0, 0, 0, 0, end.Location())
	if list, err := s.cfg.Store.ListOutages(ctx, day); err == nil && len(list) > 0 {
		facts = append(facts, store.Fact{Name: "Today", Value: timesWords(len(list))})
	}
	return words, facts
}

// timesWords is "the first time", "the 2nd time", "the 11th time".
func timesWords(n int) string {
	if n == 1 {
		return "the first time"
	}
	end := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			end = "st"
		case 2:
			end = "nd"
		case 3:
			end = "rd"
		}
	}
	return "the " + strconv.Itoa(n) + end + " time"
}

func asOutage(o store.Outage) outage.Outage {
	return outage.Outage{Start: o.Start, End: o.End, Rounds: o.Rounds, GatewayAsked: o.GatewayAsked, GatewayUp: o.GatewayUp, Cut: o.Cut}
}

// outageDays is how far back the page asks, 30 days unless it says, a year at most.
func outageDays(r *http.Request, def int) int {
	n, err := strconv.Atoi(r.URL.Query().Get("days"))
	if err != nil || n < 1 {
		return def
	}
	return min(n, 365)
}

// handleOutages is GET /api/outages: the page's list, and the one going on.
func (s *Server) handleOutages(w http.ResponseWriter, r *http.Request) {
	days := outageDays(r, 30)
	now := time.Now()
	kept, err := s.cfg.Store.ListOutages(r.Context(), now.Add(-time.Duration(days)*24*time.Hour))
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "The outages could not be read.")
		return
	}
	list := make([]map[string]any, 0, len(kept))
	for _, k := range kept {
		o := asOutage(k)
		list = append(list, map[string]any{"start": o.Start.Unix(), "end": o.End.Unix(),
			"seconds": int(o.Length().Seconds()), "length": lengthWords(o.Length()), "cause": o.Cause(), "cut": o.Cut})
	}
	ow := &s.outages
	ow.mu.Lock()
	ongoing, read, problem := ow.tr.Ongoing(now), ow.read, ow.problem
	ow.mu.Unlock()
	out := map[string]any{"days": days, "outages": list, "watching": read && problem == "", "problem": problem}
	if ongoing != nil {
		out["ongoing"] = map[string]any{"start": ongoing.Start.Unix(), "length": lengthWords(ongoing.Length()), "cause": ongoing.Cause()}
	}
	httpx.JSON(w, http.StatusOK, out)
}

/* handleOutagesCSV is GET /api/outages.csv: a year of them, or the days
 * asked, as a file to send the provider -- local times, the minutes, the
 * side of the modem. */
func (s *Server) handleOutagesCSV(w http.ResponseWriter, r *http.Request) {
	days := outageDays(r, 365)
	kept, err := s.cfg.Store.ListOutages(r.Context(), time.Now().Add(-time.Duration(days)*24*time.Hour))
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "The outages could not be read.")
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="internet-outages.csv"`)
	cw := csv.NewWriter(w)
	cw.Write([]string{"started", "ended", "minutes", "where", "note"})
	for _, k := range kept {
		o := asOutage(k)
		note := ""
		if o.Cut {
			note = "the panel stopped watching before the internet came back"
		}
		cw.Write([]string{o.Start.Local().Format(csvTime), o.End.Local().Format(csvTime),
			fmt.Sprintf("%.0f", o.Length().Minutes()), o.Cause(), note})
	}
	cw.Flush()
}

/* csvTime is a time in the outages' file: ISO, for a spreadsheet and a
 * provider, not a page -- which reads "2 Jan 2006" (ui-language-check). */
const csvTime = "2006-01-02 15:04"
