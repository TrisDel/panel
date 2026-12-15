package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"panel/internal/homecards"
	"panel/internal/httpx"
	"panel/internal/store"
)

/* Device presence: recorded here, for the same reason traffic history is.
 *
 * The kernel's neighbour table forgets. An entry is evicted once a device
 * stops answering, so /clients shows what is present *now* and has no way to
 * say a device was here ten minutes ago. The net module cannot write that
 * down -- it is deliberately read-only -- and the broker holds no database
 * handle, so panel-api does it, on the same housekeeping loop that already
 * samples traffic counters.
 *
 * Sampled more often than traffic (30s against 60s): the neighbour table is
 * a snapshot of a moving thing rather than a monotonic counter, so a missed
 * sweep loses a sighting outright, where a missed traffic sample only
 * coarsens a rate that the next reading still accounts for.
 */

// netClients is the part of the net module's /clients response this tier
// reads. The real response carries more per address; only what is needed to
// record presence is decoded.
type netClients struct {
	Clients []struct {
		MAC string `json:"mac"`
		/* The name the device gave over DHCP.
		 *
		 * Decoded and stored because the panel's own device record had
		 * everything about a device except what it is called -- so any
		 * page that is not the Clients card could show an address and a
		 * MAC and nothing a person would recognise.
		 *
		 * It comes from the device itself, so it is not unique and not
		 * trustworthy; it is a label, which is all any page uses it for.
		 */
		Name      string `json:"name"`
		Addresses []struct {
			Addr      string `json:"addr"`
			Family    string `json:"family"`
			Interface string `json:"interface"`
			// The address's counters, for data use per month (data_use.go).
			BytesIn  *uint64 `json:"bytes_in"`
			BytesOut *uint64 `json:"bytes_out"`
		} `json:"addresses"`
		// What the device probably is, for the Activity card's line.
		Device *homecards.Device `json:"device"`
	} `json:"clients"`
	// Since when the counters count, Unix seconds; 0 when none do.
	CountedSince int64 `json:"counted_since"`
}

// sampleDevicePresence asks net which devices are on the LAN right now and
// records the sighting. Called from Housekeeping; failures are logged and
// swallowed, and the next tick tries again.
func (s *Server) sampleDevicePresence(ctx context.Context) {
	/* One at a time: the half-minute sweep and one the kernel asked for
	 * (activity.go) must not both decide a device is new. */
	e := s.ev()
	e.presenceMu.Lock()
	defer e.presenceMu.Unlock()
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

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://module/clients", nil)
	if err != nil {
		s.cfg.Logger.Printf("device presence: %v", err)
		return
	}
	req.Header.Set("X-Panel-User", "housekeeping")
	req.Header.Set("X-Panel-User-Id", "0")
	req.Header.Set("X-Panel-Grants", "net.access")

	resp, err := client.Do(req)
	if err != nil {
		s.cfg.Logger.Printf("device presence: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		s.cfg.Logger.Printf("device presence: net clients returned %d", resp.StatusCode)
		return
	}

	var got netClients
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		s.cfg.Logger.Printf("device presence: decode: %v", err)
		return
	}
	// Data use per device per month (1.206.0), from the same reading.
	s.recordDataUse(ctx, got)
	if len(got.Clients) == 0 {
		// Nothing on the LAN, or no LAN at all. Not an error, and nothing
		// to record -- a sweep that saw no devices must not be mistaken
		// for evidence that previously-seen devices are gone, which is
		// exactly what writing something here would imply.
		return
	}

	labels := map[string]string{}
	macs := make([]string, 0, len(got.Clients))
	addrs := make(map[string]string, len(got.Clients))
	ifaces := make(map[string]string, len(got.Clients))
	names := make(map[string]string, len(got.Clients))
	for _, c := range got.Clients {
		if c.MAC == "" {
			continue
		}
		// Lowercased here because RecordDevicesSeen lowercases the MACs it
		// stores, and looks the detail maps up by the lowercased key. Left
		// as-is these maps would miss on any MAC the neighbour table
		// happened to report in upper case, and every address would
		// silently go unrecorded -- the same casing trap the lease join hit
		// at 0.90.0.
		mac := strings.ToLower(c.MAC)
		// After `mac` exists, not before it: the first version of this
		// read the variable a line above its declaration.
		if c.Name != "" {
			names[mac] = c.Name
		}
		macs = append(macs, mac)
		// The first IPv4 address if there is one, else the first address of
		// any family. A v4 address is what somebody reading the page
		// recognises; a link-local v6 address is technically the device but
		// tells a person nothing.
		var pick, pickIface string
		for _, a := range c.Addresses {
			if pick == "" {
				pick, pickIface = a.Addr, a.Interface
			}
			if a.Family == "inet" {
				pick, pickIface = a.Addr, a.Interface
				break
			}
		}
		if pick != "" {
			addrs[mac] = pick
			ifaces[mac] = pickIface
		}
		labels[mac], _ = homecards.DeviceLabel(c.Device)
	}

	added, wasEmpty, err := s.cfg.Store.RecordDevicesSeen(ctx, macs, addrs, ifaces, names)
	if err != nil {
		s.cfg.Logger.Printf("device presence: record: %v", err)
		return
	}
	s.noteNewDevices(ctx, added, wasEmpty, names, labels, addrs, ifaces)
	if len(added) > 0 {
		s.nudgeHome("core/newdevices")
	}
}

/* firstLookGrace is how long after the panel's first look at the network
 * new devices are counted rather than named: at boot the neighbour table
 * holds the few devices that have spoken yet, and the rest arrive over
 * the next minutes -- each of them "new" to a panel that never saw the
 * network before. */
var firstLookGrace = 10 * time.Minute

func (s *Server) noteNewDevices(ctx context.Context, added []string, wasEmpty bool, names, labels, addrs, ifaces map[string]string) {
	e := s.ev()
	e.mu.Lock()
	if wasEmpty && len(added) > 0 {
		e.graceUntil = time.Now().Add(firstLookGrace)
		e.graceCount = 0
		time.AfterFunc(firstLookGrace, func() {
			e.mu.Lock()
			n := e.graceCount
			e.graceCount = 0
			e.mu.Unlock()
			if ctx.Err() == nil && n > 0 {
				s.addMoment(ctx, newDeviceMoments(make([]string, n), true, nil, nil, nil, nil)[0])
			}
		})
	}
	if time.Now().Before(e.graceUntil) {
		e.graceCount += len(added)
		e.mu.Unlock()
		return
	}
	e.mu.Unlock()
	for _, m := range newDeviceMoments(added, false, names, labels, addrs, ifaces) {
		s.addMoment(ctx, m)
	}
}

/* newDeviceMoments is the Activity card's line for each device seen for
 * the first time (decision 41) -- except on the very first sweep, when
 * every device is new and one line says it: "Found 14 devices". */
func newDeviceMoments(added []string, wasEmpty bool, names, labels, addrs, ifaces map[string]string) []store.Moment {
	if len(added) == 0 {
		return nil
	}
	if wasEmpty {
		n := len(added)
		text := "Found " + strconv.Itoa(n) + " devices on the network"
		if n == 1 {
			text = "Found 1 device on the network"
		}
		return []store.Moment{{Source: "core", Kind: "device", Level: "good", Text: text,
			Detail: "The panel's first minutes on this network: from here on, each new device is named."}}
	}
	var out []store.Moment
	for _, mac := range added {
		who := names[mac]
		if who == "" {
			who = labels[mac]
		}
		if who == "" {
			who = mac
		}
		var detail []string
		if who != labels[mac] && labels[mac] != "" {
			detail = append(detail, labels[mac])
		}
		if a := addrs[mac]; a != "" {
			where := a
			if ifaces[mac] != "" {
				where += " on " + ifaces[mac]
			}
			detail = append(detail, where)
		}
		if who != mac {
			detail = append(detail, mac)
		}
		out = append(out, store.Moment{Source: "core", Kind: "device", Level: "good",
			Text: "New device: " + who, Detail: strings.Join(detail, " · ")})
	}
	return out
}

// handleNetDevices serves every device the panel has ever recorded seeing,
// most recently seen first.
//
// Deliberately not merged with the net module's /clients here. /clients
// answers "what is on the network right now" from the kernel; this answers
// "what has this panel ever seen, and when" from the database. A caller
// wanting both -- a page showing present devices first and absent ones
// below -- joins them on the MAC, which is the same key both already use.
// Merging them server-side would mean picking one of those two questions
// to answer badly.
func (s *Server) handleNetDevices(w http.ResponseWriter, r *http.Request) {
	devices, err := s.cfg.Store.DevicesSeen(r.Context())
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "devices_failed",
			"Could not read the device history.")
		return
	}
	if devices == nil {
		// A list, not null: a page mapping over this should get an empty
		// list on a fresh install, not a type error.
		devices = []store.DeviceSeen{}
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"devices": devices})
}
