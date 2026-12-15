package api

/* Data use per device per month (1.206.0): "Data use per device per
 * month", the operator asked; on the Devices list and a device's page, by
 * calendar month.
 *
 * The net module counts each LAN address's bytes in nftables
 * (internal/nftacct) -- since the table was put in, which is again each
 * time the set of addresses changes, and at every boot. So the panel reads
 * the counters on the presence sweep, every half minute, and adds what
 * each address moved since the last reading to its device's day, by
 * hardware address. A counter that started again (counted_since moved)
 * has counted only since then, all of it new; what a device moved between
 * the last reading and that restart is lost -- half a minute's worth, at
 * most. After the panel itself starts, the first reading is only a
 * starting point.
 *
 * Only what goes through the router is counted: a copy from a PC to the
 * NAS at home isn't; whatever is behind another router is one device. */

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"panel/internal/httpx"
	"panel/internal/store"
)

// addrCount is one address's counters at a reading, and whose it is.
type addrCount struct {
	mac     string
	in, out uint64
}

// dataUseState is the last reading, in memory.
type dataUseState struct {
	mu     sync.Mutex
	since  int64 // the counters' start at the last reading; 0 before the first
	prev   map[string]addrCount
	pruned string // the day last pruned on
}

/* dataUseDeltas is each device's bytes, down and up, between two readings:
 * against the address's last count while the counters count from the
 * same start; all of it when they started again since the last reading;
 * nothing for the first reading. */
func dataUseDeltas(prev map[string]addrCount, prevSince int64, cur map[string]addrCount, since int64) map[string][2]int64 {
	out := map[string][2]int64{}
	if prevSince == 0 || since == 0 {
		return out
	}
	for addr, c := range cur {
		var down, up uint64
		if since != prevSince {
			down, up = c.in, c.out
		} else if p, ok := prev[addr]; ok {
			if c.in >= p.in {
				down = c.in - p.in
			}
			if c.out >= p.out {
				up = c.out - p.out
			}
		}
		if down == 0 && up == 0 {
			continue
		}
		b := out[c.mac]
		b[0] += int64(down)
		b[1] += int64(up)
		out[c.mac] = b
	}
	return out
}

// recordDataUse adds a reading of the net module's /clients to the days.
func (s *Server) recordDataUse(ctx context.Context, got netClients) {
	cur := map[string]addrCount{}
	for _, c := range got.Clients {
		if c.MAC == "" {
			continue
		}
		mac := strings.ToLower(c.MAC)
		for _, a := range c.Addresses {
			if a.BytesIn == nil || a.BytesOut == nil {
				continue
			}
			cur[a.Addr] = addrCount{mac: mac, in: *a.BytesIn, out: *a.BytesOut}
		}
	}
	d := &s.dataUse
	d.mu.Lock()
	use := dataUseDeltas(d.prev, d.since, cur, got.CountedSince)
	d.prev, d.since = cur, got.CountedSince
	now := s.now()
	day := now.Format("2006-01-02")
	prune := d.pruned != day
	d.pruned = day
	d.mu.Unlock()
	if err := s.cfg.Store.AddDataUse(ctx, day, use); err != nil {
		s.cfg.Logger.Printf("data use: %v", err)
	}
	if prune {
		// Thirteen months: this one and the twelve before it.
		first := time.Date(now.Year(), now.Month()-12, 1, 0, 0, 0, 0, now.Location()).Format("2006-01-02")
		if err := s.cfg.Store.PruneDataUse(ctx, first); err != nil {
			s.cfg.Logger.Printf("data use: %v", err)
		}
	}
}

/* handleDeviceData is GET /api/device-data: each device's this month; with
 * a hardware address, that device's last twelve months, oldest first, the empty ones
 * too. counting_since is the first day there is. GET
 * /api/device-data/{mac} is one device's. */
func (s *Server) handleDeviceData(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := s.now()
	month := now.Format("2006-01")
	firstDay, _ := s.cfg.Store.DataUseFirstDay(ctx)
	out := map[string]any{"month": month, "counting_since": firstDay}
	if mac := strings.ToLower(strings.TrimSpace(r.PathValue("mac"))); mac != "" {
		if !pauseMACRE.MatchString(mac) {
			httpx.Fail(w, http.StatusBadRequest, "bad_mac", "That isn't a hardware address.")
			return
		}
		from := time.Date(now.Year(), now.Month()-11, 1, 0, 0, 0, 0, now.Location())
		rows, err := s.cfg.Store.DataUseMonths(ctx, from.Format("2006-01-02"), mac)
		if err != nil {
			httpx.Fail(w, http.StatusInternalServerError, "store", err.Error())
			return
		}
		by := map[string]store.DataUse{}
		for _, x := range rows {
			by[x.Span] = x
		}
		months := make([]map[string]any, 0, 12)
		for i := 0; i < 12; i++ {
			m := from.AddDate(0, i, 0).Format("2006-01")
			x := by[m]
			months = append(months, map[string]any{"month": m, "down": x.Down, "up": x.Up})
		}
		out["mac"], out["months"] = mac, months
		httpx.JSON(w, http.StatusOK, out)
		return
	}
	rows, err := s.cfg.Store.DataUseMonths(ctx, month+"-01", "")
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "store", err.Error())
		return
	}
	devices := map[string]map[string]int64{}
	for _, x := range rows {
		if x.Span == month {
			devices[x.MAC] = map[string]int64{"down": x.Down, "up": x.Up}
		}
	}
	out["devices"] = devices
	httpx.JSON(w, http.StatusOK, out)
}
