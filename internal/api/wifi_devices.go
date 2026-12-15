package api

import (
	"context"
	"net/http"
	"strings"
	"sync"

	"panel/internal/httpx"
)

/* Which Wi-Fi each device is on (1.196.0; design/appliances.md, decision
 * 389): for the Network page's devices, the access point (a MikroTik the
 * Access points module looks after) or this panel's own Wi-Fi, the
 * network's name and band, the signal and how long it has been on.
 *
 * Read from the two modules' own pages, as the household page reads the
 * Wi-Fi to join: with their access grant, which the person asking need not
 * hold -- what is said here is where a device is, never a password. A
 * module that is off says nothing; a device on a cable is not listed. */

// wifiPlace is where one device is on the Wi-Fi.
type wifiPlace struct {
	// Via is the access point's name, or "" for this panel's own Wi-Fi.
	Via     string `json:"via,omitempty"`
	Own     bool   `json:"own,omitempty"`
	Network string `json:"network,omitempty"`
	Band    string `json:"band,omitempty"`
	Signal  int    `json:"signal_dbm,omitempty"`
	Since   int64  `json:"connected_sec,omitempty"`
}

func (s *Server) wifiPlaces(ctx context.Context) map[string]wifiPlace {
	out := map[string]wifiPlace{}
	var mu sync.Mutex
	put := func(mac string, p wifiPlace) {
		mac = strings.ToLower(strings.TrimSpace(mac))
		if mac == "" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		// Seen on two (roaming, a moment ago on the other): the stronger.
		if cur, ok := out[mac]; ok && (p.Signal == 0 || cur.Signal != 0 && cur.Signal >= p.Signal) {
			return
		}
		out[mac] = p
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		var ov struct {
			APs []struct {
				Name   string `json:"name"`
				Addr   string `json:"addr"`
				Online bool   `json:"online"`
				Radios []struct {
					Name string `json:"name"`
					SSID string `json:"ssid"`
					Band string `json:"band"`
				} `json:"radios"`
				Stations []struct {
					MAC    string `json:"mac"`
					Radio  string `json:"radio"`
					SSID   string `json:"ssid"`
					Signal int    `json:"signal_dbm"`
					Since  int64  `json:"connected_sec"`
				} `json:"stations"`
			} `json:"aps"`
		}
		if s.moduleGetAs(ctx, "ap", "/overview", "ap.access", &ov) != nil {
			return
		}
		for _, a := range ov.APs {
			name := a.Name
			if name == "" {
				name = a.Addr
			}
			for _, st := range a.Stations {
				p := wifiPlace{Via: name, Network: st.SSID, Signal: st.Signal, Since: st.Since}
				for _, r := range a.Radios {
					if r.Name == st.Radio {
						p.Band = r.Band
						if p.Network == "" {
							p.Network = r.SSID
						}
					}
				}
				put(st.MAC, p)
			}
		}
	}()
	go func() {
		defer wg.Done()
		var ov struct {
			Settings *struct {
				SSID string `json:"ssid"`
				Band string `json:"band"`
			} `json:"settings"`
			Stations []struct {
				MAC    string `json:"mac"`
				Signal int    `json:"signal_dbm"`
				Since  int64  `json:"connected_sec"`
			} `json:"stations"`
		}
		if s.moduleGetAs(ctx, "wifi", "/overview", "wifi.access", &ov) != nil {
			return
		}
		for _, st := range ov.Stations {
			p := wifiPlace{Own: true, Signal: st.Signal, Since: st.Since}
			if ov.Settings != nil {
				p.Network, p.Band = ov.Settings.SSID, ov.Settings.Band
			}
			if p.Signal > 0 { // a radio that does not say (1.145.3)
				p.Signal = 0
			}
			put(st.MAC, p)
		}
	}()
	wg.Wait()
	return out
}

// handleWiFiDevices is GET /api/wifi-devices: {devices: {mac: place}}.
func (s *Server) handleWiFiDevices(w http.ResponseWriter, r *http.Request) {
	httpx.JSON(w, http.StatusOK, map[string]any{"devices": s.wifiPlaces(r.Context())})
}
