package mikrotik

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"
)

/* The AP as the panel reads it.
 *
 * RouterOS 7 has had three Wi-Fi packages: "wifi" (from 7.13, the one an
 * AP bought now runs), "wifiwave2" (its name before 7.13), and "wireless",
 * the old one, which 802.11ac APs without the newer driver still run. The
 * first two are one and the same to the panel. The old one is read --
 * networks and devices -- and not changed: its settings live elsewhere
 * (security profiles), and nobody here has one to try a change on. */

// State is an AP at one moment.
type State struct {
	Identity string `json:"identity"`
	Board    string `json:"board"`
	Version  string `json:"version"`
	Uptime   int64  `json:"uptime_sec"`
	// Package is the Wi-Fi package: "wifi", "wifiwave2", "wireless" or "" (none).
	Package string `json:"package"`
	// ReadOnly: the old package, whose settings the panel does not change.
	ReadOnly bool      `json:"read_only,omitempty"`
	Radios   []Radio   `json:"radios"`
	Stations []Station `json:"stations"`
}

// Radio is one Wi-Fi interface: a radio's own network, or a second one on it.
type Radio struct {
	ID         string `json:"id"`   // RouterOS's ".id", "*1"
	Name       string `json:"name"` // "wifi1"
	SSID       string `json:"ssid"`
	Passphrase string `json:"passphrase"`
	// Band is "2.4", "5", "6" or "" when the AP does not say.
	Band string `json:"band"`
	/* Frequency is what it is set to, in MHz: "" for the AP's own choice.
	 * InUse is the channel it is on now, 0 when off or not said. */
	Frequency string `json:"frequency"`
	InUse     int    `json:"in_use_mhz"`
	Disabled  bool   `json:"disabled"`
	Running   bool   `json:"running"`
	// Master is the radio a second network shares (its channel is the master's).
	Master string `json:"master,omitempty"`
	MAC    string `json:"mac"`
	// Mode is "ap" for an access point; a radio connecting to another network as a client is "station".
	Mode string `json:"mode"`
	// Profiled: one of its settings comes from a profile shared with others.
	Profiled bool `json:"profiled,omitempty"`
	/* Width is what its channel width is set to ("20/40/80mhz"; "" for
	 * the AP's own choice), WidthInUse the width it runs on now, in MHz
	 * (1.218.0). */
	Width      string `json:"width,omitempty"`
	WidthInUse int    `json:"width_in_use_mhz,omitempty"`
	// Country is the country its configuration names ("Netherlands"), "" when not said.
	Country string `json:"country,omitempty"`
	/* State is why it is not running, in RouterOS's words, when it is on
	 * and not running (1.218.0): "no connection to CAPsMAN", "DFS channel
	 * availability check (10 min)". */
	State string `json:"state,omitempty"`
	// Guest: the panel's Wi-Fi for guests on this radio (1.223.0; networks.go).
	Guest bool `json:"guest,omitempty"`
}

// Station is a device on one of the AP's networks.
type Station struct {
	MAC    string `json:"mac"`
	Radio  string `json:"radio"` // the interface's name
	SSID   string `json:"ssid,omitempty"`
	Signal int    `json:"signal_dbm,omitempty"` // 0: not said
	Uptime int64  `json:"connected_sec"`
	TxRate string `json:"tx_rate,omitempty"`
	RxRate string `json:"rx_rate,omitempty"`
	/* Its connection (1.221.0; linkrate.go): the mode ("5ghz-ax") and
	 * its Wi-Fi generation, the link each way -- Down is the AP's tx-rate,
	 * what the device receives -- and the channel it is on, as its
	 * radio runs it now: the channel's number and width. */
	Mode         string `json:"mode,omitempty"`
	Generation   string `json:"generation,omitempty"`
	Down         Link   `json:"down"`
	Up           Link   `json:"up"`
	Channel      int    `json:"channel,omitempty"`
	ChannelWidth int    `json:"channel_width_mhz,omitempty"`
	// VLAN is the one the AP put it on (1.223.0), 0 for none: Home.
	VLAN int `json:"vlan,omitempty"`
}

// Channel is a channel's number from its frequency in MHz, or 0.
func Channel(mhz int) int {
	switch {
	case mhz == 2484:
		return 14
	case mhz >= 2412 && mhz <= 2472:
		return (mhz - 2407) / 5
	case mhz >= 5955 && mhz <= 7115:
		return (mhz - 5950) / 5
	case mhz >= 5160 && mhz <= 5885:
		return (mhz - 5000) / 5
	}
	return 0
}

// BandOf is a frequency's band: "2.4", "5", "6" or "".
func BandOf(mhz int) string {
	switch {
	case mhz >= 2400 && mhz < 2500:
		return "2.4"
	case mhz >= 5925 && mhz <= 7125:
		return "6"
	case mhz >= 4900 && mhz < 5925:
		return "5"
	}
	return ""
}

/* Channels are the channels offered for a band, as frequencies: on 2.4 GHz
 * 1 to 13; on 5 GHz 36 to 48, then those an AP may use only after
 * listening for radar first (52-144, up to ten minutes), then 149-165.
 * Which of them the AP's country allows is the AP's to say: it refuses
 * one it may not use. */
func Channels(band string) []int {
	var out []int
	switch band {
	case "2.4":
		for ch := 1; ch <= 13; ch++ {
			out = append(out, 2407+5*ch)
		}
	case "5":
		for _, r := range [][2]int{{36, 48}, {52, 64}, {100, 144}, {149, 165}} {
			for ch := r[0]; ch <= r[1]; ch += 4 {
				out = append(out, 5000+5*ch)
			}
		}
	}
	return out
}

// Radar says a 5 GHz channel is one the AP listens on for radar before using.
func Radar(mhz int) bool {
	ch := Channel(mhz)
	return BandOf(mhz) == "5" && ch >= 52 && ch <= 144
}

// bandWord reads "5ghz-ax", "2ghz-n", "2ghz-b/g/n" as a band.
func bandWord(s string) string {
	switch {
	case strings.HasPrefix(s, "2ghz"):
		return "2.4"
	case strings.HasPrefix(s, "5ghz"):
		return "5"
	case strings.HasPrefix(s, "6ghz"):
		return "6"
	}
	return ""
}

/* widthOf is the width in MHz a channel in use says: "5640/ax/eeeeeeeC/D"
 * is 160 (eight 20 MHz parts), "2437/ax/Ce" 40, "5180/ax" 20; 0 when not said. */
func widthOf(ch string) int {
	parts := strings.Split(ch, "/")
	if len(parts) < 2 || leadingInt(parts[0]) == 0 {
		return 0
	}
	if len(parts) < 3 {
		return 20
	}
	n := 0
	for _, r := range parts[2] {
		if r != 'e' && r != 'C' {
			return 20
		}
		n++
	}
	if n == 0 {
		return 20
	}
	return 20 * n
}

/* stateWords is RouterOS's reason, as it may be shown: one line, plain,
 * not too long. */
func stateWords(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if r >= 0x20 && r != 0x7f {
			out = append(out, r)
		}
	}
	if len(out) > 120 {
		out = append(out[:117], '…')
	}
	return string(out)
}

// leadingInt is the number a value starts with: "-55" of "-55@HT20", 5180 of "5180/ax/Ceee".
func leadingInt(s string) int {
	s = strings.TrimSpace(s)
	end := 0
	for end < len(s) && (s[end] >= '0' && s[end] <= '9' || end == 0 && s[end] == '-') {
		end++
	}
	n, _ := strconv.Atoi(s[:end])
	return n
}

// notThere is RouterOS saying a path does not exist: the package is not installed.
func notThere(err error) bool {
	var e *Error
	return errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusBadRequest ||
		e.Status == http.StatusInternalServerError && strings.Contains(e.Detail, "no such command"))
}

// Base is the API path of a Wi-Fi package.
func Base(pkg string) string { return "/interface/" + pkg }

// Read reads the AP.
func (c *Client) Read(ctx context.Context) (*State, error) {
	st := &State{Radios: []Radio{}, Stations: []Station{}}
	id, err := c.One(ctx, "/system/identity")
	if err != nil {
		return nil, err
	}
	st.Identity = id["name"]
	if res, err := c.One(ctx, "/system/resource"); err == nil {
		st.Board, st.Version, st.Uptime = res["board-name"], res["version"], Duration(res["uptime"])
	}
	var ifs []Item
	for _, pkg := range []string{"wifi", "wifiwave2", "wireless"} {
		got, err := c.Items(ctx, Base(pkg))
		if err == nil {
			st.Package, ifs = pkg, got
			break
		}
		if !notThere(err) {
			return nil, err
		}
	}
	switch st.Package {
	case "":
		return st, nil
	case "wireless":
		st.ReadOnly = true
		c.readWireless(ctx, st, ifs)
		return st, nil
	}
	base := Base(st.Package)
	profiles := map[string]map[string]Item{}
	table := func(kind string) map[string]Item {
		if t, ok := profiles[kind]; ok {
			return t
		}
		t := map[string]Item{}
		if items, err := c.Items(ctx, base+"/"+kind); err == nil {
			for _, it := range items {
				t[it["name"]] = it
			}
		}
		profiles[kind] = t
		return t
	}
	var radioTable []Item
	radiosRead := false
	radios := func() []Item {
		if !radiosRead {
			radiosRead = true
			radioTable, _ = c.Items(ctx, base+"/radio")
		}
		return radioTable
	}
	for _, it := range ifs {
		r := Radio{ID: it[".id"], Name: it["name"], Disabled: it.Bool("disabled"), Running: it.Bool("running"),
			Master: it["master-interface"], MAC: it["mac-address"], Guest: it["comment"] == CommentGuest}
		if r.MAC == "" {
			r.MAC = it["radio-mac"]
		}
		/* A setting is the interface's own, or its profile's: the profile
		 * the interface names for that kind, or the one its configuration
		 * profile names. */
		get := func(kind, key string) string {
			if v, ok := it[kind+"."+key]; ok {
				return v
			}
			if kind != "configuration" {
				if v, ok := it["configuration."+kind+"."+key]; ok { // configuration.security.passphrase, as some versions print it
					return v
				}
			}
			name := it[kind]
			if name == "" && kind != "configuration" {
				if conf := table("configuration")[it["configuration"]]; conf != nil {
					if v, ok := conf[kind+"."+key]; ok {
						r.Profiled = true
						return v
					}
					name = conf[kind]
				}
			}
			if name == "" {
				return ""
			}
			if p := table(kind)[name]; p != nil {
				if v, ok := p[key]; ok {
					r.Profiled = true
					return v
				}
			}
			return ""
		}
		r.SSID = get("configuration", "ssid")
		r.Mode = get("configuration", "mode")
		if r.Mode == "" {
			r.Mode = "ap"
		}
		r.Passphrase = get("security", "passphrase")
		r.Frequency = get("channel", "frequency")
		r.Band = bandWord(get("channel", "band"))
		r.Width = get("channel", "width")
		r.Country = get("configuration", "country")
		/* On and not running: its monitor says why, as does the note
		 * RouterOS prints above it (1.218.0) -- waiting for a controller,
		 * a radar check. */
		if !r.Disabled {
			var mon []Item
			if err := c.Do(ctx, http.MethodPost, base+"/monitor", map[string]string{"numbers": r.ID, "once": ""}, &mon); err == nil && len(mon) > 0 {
				if r.Running {
					r.InUse = leadingInt(mon[0]["channel"])
					r.WidthInUse = widthOf(mon[0]["channel"])
				} else if st := mon[0]["state"]; st != "" && !strings.HasPrefix(st, "running") {
					r.State = stateWords(st)
				}
			}
			if !r.Running && it[".about"] != "" {
				r.State = stateWords(it[".about"])
			}
		}
		if r.Band == "" {
			r.Band = BandOf(r.InUse)
		}
		if r.Band == "" {
			r.Band = BandOf(leadingInt(r.Frequency))
		}
		if r.Band == "" {
			/* Off or not started, with nothing set: the radio's own bands
			 * (its table, from RouterOS 7.13), by its radio's address. */
			mac := it["radio-mac"]
			if mac == "" {
				mac = r.MAC
			}
			for _, rd := range radios() {
				if mac != "" && strings.EqualFold(rd["radio-mac"], mac) {
					r.Band = bandWord(rd["bands"])
				}
			}
		}
		st.Radios = append(st.Radios, r)
	}
	// A second network's band is its master's.
	for i, r := range st.Radios {
		if r.Master != "" && r.Band == "" {
			for _, m := range st.Radios {
				if m.Name == r.Master {
					st.Radios[i].Band = m.Band
				}
			}
		}
	}
	if regs, err := c.Items(ctx, base+"/registration-table"); err == nil {
		for _, g := range regs {
			s := Station{MAC: g["mac-address"], Radio: g["interface"], SSID: g["ssid"],
				Signal: leadingInt(g["signal"]), Uptime: Duration(g["uptime"]), TxRate: g["tx-rate"], RxRate: g["rx-rate"],
				Mode: g["band"], Generation: Generation(g["band"]), VLAN: leadingInt(g["vlan-id"])}
			st.Stations = append(st.Stations, s)
		}
	}
	placeStations(st)
	return st, nil
}

/* placeStations gives each device its radio's channel now -- a second
 * network's is its master's -- and reads its link each way, no wider
 * than that channel. */
func placeStations(st *State) {
	byName := map[string]Radio{}
	for _, r := range st.Radios {
		byName[r.Name] = r
	}
	for i, s := range st.Stations {
		r, ok := byName[s.Radio]
		if ok && r.Master != "" {
			if m, ok := byName[r.Master]; ok {
				r = m
			}
		}
		if ok && r.InUse != 0 {
			st.Stations[i].Channel, st.Stations[i].ChannelWidth = Channel(r.InUse), r.WidthInUse
		}
		st.Stations[i].Down = LinkOf(s.TxRate, s.Mode, st.Stations[i].ChannelWidth)
		st.Stations[i].Up = LinkOf(s.RxRate, s.Mode, st.Stations[i].ChannelWidth)
	}
}

// readWireless is the old package: its interfaces, their security profiles, the devices.
func (c *Client) readWireless(ctx context.Context, st *State, ifs []Item) {
	sec := map[string]Item{}
	if items, err := c.Items(ctx, Base("wireless")+"/security-profiles"); err == nil {
		for _, it := range items {
			sec[it["name"]] = it
		}
	}
	for _, it := range ifs {
		r := Radio{ID: it[".id"], Name: it["name"], SSID: it["ssid"], Disabled: it.Bool("disabled"), Running: it.Bool("running"),
			Master: it["master-interface"], MAC: it["mac-address"], Band: bandWord(it["band"]), Mode: "ap"}
		if m := it["mode"]; m != "" && !strings.HasPrefix(m, "ap") {
			r.Mode = "station"
		}
		if f := it["frequency"]; f != "auto" {
			r.Frequency = f
		}
		if p := sec[it["security-profile"]]; p != nil {
			r.Passphrase = p["wpa2-pre-shared-key"]
			if r.Passphrase == "" {
				r.Passphrase = p["wpa-pre-shared-key"]
			}
		}
		if r.Running {
			r.InUse = leadingInt(r.Frequency)
		}
		st.Radios = append(st.Radios, r)
	}
	if regs, err := c.Items(ctx, Base("wireless")+"/registration-table"); err == nil {
		for _, g := range regs {
			s := Station{MAC: g["mac-address"], Radio: g["interface"],
				Signal: leadingInt(g["signal-strength"]), Uptime: Duration(g["uptime"]), TxRate: g["tx-rate"], RxRate: g["rx-rate"]}
			st.Stations = append(st.Stations, s)
		}
	}
	placeStations(st)
}

/* The settings of a Wi-Fi interface the panel changes, by their RouterOS
 * names: set on the interface itself, so a profile shared with other
 * interfaces is left as it is. */
const (
	KeySSID       = "configuration.ssid"
	KeyPassphrase = "security.passphrase"
	KeyFrequency  = "channel.frequency"
	KeyDisabled   = "disabled"
	// KeyWidth is the channel's width (1.218.0): one of Widths.
	KeyWidth = "channel.width"
)

/* Widths are the channel widths the panel sets, widest last: RouterOS's
 * names, which let the AP use any width up to the last one named. */
var Widths = []string{"20mhz", "20/40mhz", "20/40/80mhz", "20/40/80/160mhz"}

// MaxWidth80 is what a new AP's 5 GHz is set to (1.218.0: the operator's "max 80MHz instead of 160").
const MaxWidth80 = "20/40/80mhz"

// Setting is one value to set on an interface, or to take off it (Unset): then its profile's applies again.
type Setting struct {
	Key   string `json:"key"`
	Value string `json:"value,omitempty"`
	Unset bool   `json:"unset,omitempty"`
}

// Keys are the settings the panel changes.
var Keys = []string{KeySSID, KeyPassphrase, KeyFrequency, KeyDisabled, KeyWidth}

func known(k string) bool {
	for _, x := range Keys {
		if x == k {
			return true
		}
	}
	return false
}

/* Check refuses a setting the panel would not send: an unknown key, a
 * name RouterOS or a device would choke on, a password WPA refuses, a
 * frequency not offered. */
func (s Setting) Check() error {
	if !known(s.Key) {
		return fmt.Errorf("the panel does not change %q", s.Key)
	}
	if s.Unset {
		if s.Key == KeyDisabled {
			return errors.New("on or off is always said")
		}
		return nil
	}
	switch s.Key {
	case KeySSID:
		if s.Value == "" || len(s.Value) > 32 || !utf8.ValidString(s.Value) {
			return errors.New("a network's name is 1 to 32 bytes")
		}
		for _, r := range s.Value {
			if r < 0x20 || r == 0x7f {
				return errors.New("a network's name cannot have control characters in it")
			}
		}
	case KeyPassphrase:
		if len(s.Value) < 8 || len(s.Value) > 63 {
			return errors.New("a Wi-Fi password is 8 to 63 characters")
		}
		for _, r := range s.Value {
			if r < 0x20 || r > 0x7e {
				return errors.New("a Wi-Fi password is letters, digits, spaces and punctuation, without accents")
			}
		}
	case KeyFrequency:
		mhz, err := strconv.Atoi(s.Value)
		if err != nil || !offered(mhz) {
			return fmt.Errorf("%q is not a channel the panel offers", s.Value)
		}
	case KeyDisabled:
		if s.Value != "true" && s.Value != "false" {
			return errors.New("on or off")
		}
	case KeyWidth:
		for _, w := range Widths {
			if s.Value == w {
				return nil
			}
		}
		return fmt.Errorf("%q is not a width the panel offers", s.Value)
	}
	return nil
}

func offered(mhz int) bool {
	for _, b := range []string{"2.4", "5"} {
		for _, f := range Channels(b) {
			if f == mhz {
				return true
			}
		}
	}
	return false
}

/* Current is an interface's own values of keys, as the settings that
 * would put them back: a key it does not set itself is Unset. */
func (c *Client) Current(ctx context.Context, pkg, id string, keys []string) ([]Setting, error) {
	if pkg != "wifi" && pkg != "wifiwave2" {
		return nil, errors.New("the panel does not change this access point's Wi-Fi: it runs RouterOS's older wireless package")
	}
	it, err := c.One(ctx, Base(pkg)+"/"+itemID(id))
	if err != nil {
		return nil, err
	}
	out := make([]Setting, 0, len(keys))
	for _, k := range keys {
		if v, ok := it[k]; ok {
			out = append(out, Setting{Key: k, Value: v})
		} else if k == KeyDisabled {
			out = append(out, Setting{Key: k, Value: "false"})
		} else {
			out = append(out, Setting{Key: k, Unset: true})
		}
	}
	return out, nil
}

// Apply sets the settings on interface id: those with values in one call, then each taken off.
func (c *Client) Apply(ctx context.Context, pkg, id string, set []Setting) error {
	if pkg != "wifi" && pkg != "wifiwave2" {
		return errors.New("the panel does not change this access point's Wi-Fi: it runs RouterOS's older wireless package")
	}
	vals := map[string]string{}
	for _, s := range set {
		if !known(s.Key) {
			return fmt.Errorf("the panel does not change %q", s.Key)
		}
		if !s.Unset {
			vals[s.Key] = s.Value
		}
	}
	base := Base(pkg)
	if len(vals) > 0 {
		if err := c.Do(ctx, http.MethodPatch, base+"/"+itemID(id), vals, nil); err != nil {
			return err
		}
	}
	for _, s := range set {
		if s.Unset {
			if err := c.Do(ctx, http.MethodPost, base+"/unset", map[string]string{"numbers": id, "value-name": s.Key}, nil); err != nil {
				return err
			}
		}
	}
	return nil
}
