package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"time"

	"panel/internal/httpx"
	"panel/internal/store"
)

/* Traffic history: recorded here, not by net's own daemon.
 *
 * net is deliberately read-only -- see internal/broker/server/net_verbs.go --
 * and the broker itself holds no database handle at all today. This tier
 * already owns the database and already polls a module on its own schedule
 * (Housekeeping's modules ticker rechecks availability every 30s), so it is
 * also the tier that samples net's counters and writes them: one more chore
 * beside the ones it already runs, not a new process getting write access to
 * anything.
 */

// netInterfacesOverview is the handful of fields this tier needs from net's
// own /overview response. net's real response has more; only these are read.
type netInterfacesOverview struct {
	Interfaces []struct {
		Name     string `json:"name"`
		BytesIn  int64  `json:"bytes_in"`
		BytesOut int64  `json:"bytes_out"`
	} `json:"interfaces"`
}

// sampleNetTraffic asks net for its current counters and records one row per
// interface. Called from Housekeeping on its own ticker; failures are logged
// and swallowed; the next tick tries again.
//
// Dials the module's socket directly rather than going through
// modreg.Registry's own ReverseProxy: a proxy is for forwarding a browser's
// request and its response as-is, header rewriting included, and pulls in
// more machinery than a single internal GET this tier makes of its own
// accord needs. A plain client on the same socket, mirroring newUnixProxy's
// own DialContext, is the more direct tool for the same trust boundary.
func (s *Server) sampleNetTraffic(ctx context.Context) {
	mod, ok := s.cfg.Modules.Get("net")
	if !ok || !mod.Available {
		return
	}

	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", mod.Socket)
			},
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://module/overview", nil)
	if err != nil {
		s.cfg.Logger.Printf("traffic sample: %v", err)
		return
	}
	/* The same trust every module socket already runs on: net's daemon
	 * accepts whatever X-Panel-* headers arrive because nothing but this
	 * process can reach its socket. "housekeeping" is a synthetic actor, the
	 * same idea as handleHealth's proto.Actor{User: "health"} for the
	 * broker's own internal ping -- a name that says plainly this was not a
	 * person clicking anything. */
	req.Header.Set("X-Panel-User", "housekeeping")
	req.Header.Set("X-Panel-User-Id", "0")
	req.Header.Set("X-Panel-Grants", "net.access")

	resp, err := client.Do(req)
	if err != nil {
		s.cfg.Logger.Printf("traffic sample: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		s.cfg.Logger.Printf("traffic sample: net overview returned %d", resp.StatusCode)
		return
	}

	var got netInterfacesOverview
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		s.cfg.Logger.Printf("traffic sample: decode: %v", err)
		return
	}
	for _, i := range got.Interfaces {
		if err := s.cfg.Store.RecordTraffic(ctx, i.Name, i.BytesIn, i.BytesOut); err != nil {
			s.cfg.Logger.Printf("traffic sample: record %s: %v", i.Name, err)
		}
	}
}

// tracePoint is one rate reading a chart draws directly.
type tracePoint struct {
	At  int64 `json:"at"`
	In  int64 `json:"in"`
	Out int64 `json:"out"`
}

// ratesFromHistory turns cumulative counter readings into the rate between
// each consecutive pair -- pure, so it can be tested without an HTTP harness
// or a database, which the handler that calls it needs both of.
//
// A counter that went backwards means the interface reset (a flap, a reboot)
// between readings, not that traffic was negative. Skipped rather than
// clamped to zero, which would draw a real gap as a flat line and claim to
// know something that did not happen.
func ratesFromHistory(samples []store.TrafficSample) []tracePoint {
	rates := make([]tracePoint, 0, len(samples))
	for i := 1; i < len(samples); i++ {
		prev, cur := samples[i-1], samples[i]
		dt := cur.At.Sub(prev.At).Seconds()
		if dt <= 0 || cur.BytesIn < prev.BytesIn || cur.BytesOut < prev.BytesOut {
			continue
		}
		rates = append(rates, tracePoint{
			At:  cur.At.Unix(),
			In:  int64(float64(cur.BytesIn-prev.BytesIn) / dt),
			Out: int64(float64(cur.BytesOut-prev.BytesOut) / dt),
		})
	}
	return rates
}

// handleNetHistory serves the rate history a dashboard chart draws directly,
// computed once here rather than in the browser: every caller gets the same
// answer to "what does a counter reset look like", rather than each one
// re-deciding it.
func (s *Server) handleNetHistory(w http.ResponseWriter, r *http.Request) {
	iface := strings.TrimSpace(r.URL.Query().Get("interface"))
	if iface == "" {
		httpx.Fail(w, http.StatusBadRequest, "missing_interface", "The interface query parameter is required.")
		return
	}

	samples, err := s.cfg.Store.TrafficHistory(r.Context(), iface)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "history_failed", "Could not read traffic history.")
		return
	}

	/* The persisted history AND the last couple of minutes at one-second
	 * resolution.
	 *
	 * The stored rows are sampled once a minute, which is right for 24
	 * hours in 1,440 rows and gives the chart's sixty-second window
	 * exactly one point. So a freshly opened page drew an empty chart and
	 * filled it in from the right over the following minute -- the page
	 * assembling rather than opening.
	 *
	 * Sent as a separate key rather than merged: they are different
	 * resolutions, and the chart already keeps them apart for its gap
	 * detection. Merging two spacings into one series is what broke that
	 * once before.
	 */
	/* A month view asks for the coarse tier by name.
	 *
	 * Not merged into `samples`: the two are different resolutions AND
	 * different things -- one is cumulative counters the caller
	 * differences, the other is already a rate. Handing back a single
	 * list would make the caller guess which, and guessing wrong gives a
	 * chart that looks plausible and is nonsense.
	 */
	if r.URL.Query().Get("span") == "month" {
		coarse, cerr := s.cfg.Store.TrafficCoarse(r.Context(), iface, store.TrafficCoarseRetention)
		if cerr != nil {
			httpx.Fail(w, http.StatusInternalServerError, "history_failed", "Could not read traffic history.")
			return
		}
		httpx.JSON(w, http.StatusOK, map[string]any{
			"interface":      iface,
			"span":           "month",
			"retention_days": int(store.TrafficCoarseRetention / (24 * time.Hour)),
			"buckets":        coarse,
		})
		return
	}

	httpx.JSON(w, http.StatusOK, map[string]any{
		"interface":       iface,
		"retention_hours": int(store.TrafficRetention / time.Hour),
		"samples":         ratesFromHistory(samples),
		"recent":          s.traffic.Recent(iface),
	})
}
