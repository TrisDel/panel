package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"panel/internal/linuxnetinfo"
	"panel/internal/netprobe"
)

/* The line, measured (1.144.0; design/appliances.md, decisions 211-215):
 * an echo to the gateway, 1.1.1.1 and 9.9.9.9 every ten seconds, kept for
 * five minutes, and the cables that matter -- the uplink and the home's
 * network, with their speeds. panel-api reads GET /line and decides
 * what is a problem; this only measures. Not GET /health, which is
 * every module's "I am up". */

var line = &netprobe.Prober{Pinger: netprobe.ICMP{}}

// lineEvery is how often the line is echoed.
const lineEvery = 10 * time.Second

func runLine(ctx context.Context) {
	t := time.NewTicker(lineEvery)
	defer t.Stop()
	for {
		gw := ""
		if out, err := runIP(ctx, "-j", "route", "show", "default"); err == nil {
			gw = linuxnetinfo.DefaultGateway(out)
		}
		line.Round(ctx, netprobe.Targets(gw), time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// portSpeed is a port's speed in Mb/s as the kernel says it, 0 when it does not.
func portSpeed(name string) int {
	if strings.ContainsAny(name, "/.") {
		return 0
	}
	b, err := os.ReadFile(filepath.Join("/sys/class/net", name, "speed"))
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func lineHandler(home *homeCards) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		out := map[string]any{"line": line.Report(), "every_seconds": int(lineEvery / time.Second)}
		list, facts, err := overview(r.Context())
		if err != nil {
			out["links_unavailable"] = err.Error()
			writeJSON(w, http.StatusOK, out)
			return
		}
		links := netprobe.Links(list, facts, home.lastWAN(r.Context()), portSpeed)
		if links == nil {
			links = []netprobe.Link{}
		}
		out["links"] = links
		writeJSON(w, http.StatusOK, out)
	}
}

/* roundsHandler is GET /line/rounds?since=<unix seconds> (1.190.0): each
 * round of the line's echoes kept, at or after since -- whether the
 * internet answered and whether the gateway did. panel-api reads it every
 * minute and keeps the outage log; this only says what each round found. */
func roundsHandler(w http.ResponseWriter, r *http.Request) {
	if !allowed(r, permRead) {
		deny(w, permRead)
		return
	}
	var since time.Time
	if n, err := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64); err == nil && n > 0 {
		since = time.Unix(n, 0)
	}
	writeJSON(w, http.StatusOK, map[string]any{"rounds": line.Rounds(since),
		"every_seconds": int(lineEvery / time.Second), "unavailable": line.Report().Unavailable})
}
