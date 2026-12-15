package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/hostapdconf"
)

/* The Wi-Fi access point (1.145.0; design/appliances.md, decisions
 * 216-219): hostapd's file, written whole from the Wi-Fi page's settings
 * through commit-confirm, with a three-minute window -- everybody on the
 * Wi-Fi, the person saving included, is dropped by a change, and has to
 * join again to keep it. A file hostapd will not start with, or a radio
 * that does not come up as an access point, is put back at once.
 *
 * Set up as a normal Debian machine has it (the operator's answer, which
 * replaced reading the hand-made file in): /etc/hostapd/hostapd.conf,
 * hostapd.service unmasked and enabled, the radio unblocked, and -- when
 * the radio is the home network's port -- its address in the interfaces
 * file. The file there before is the first of the rollbacks kept. */

// WiFiConfig is what the Wi-Fi verbs need.
type WiFiConfig struct {
	ConfPath string // /etc/hostapd/hostapd.conf
	StateDir string
	Logger   *log.Logger
	Auditor  *Auditor
	// Systemctl, Iw and Rfkill are the tools; "" for systemctl, iw and rfkill.
	Systemctl string
	Iw        string
	Rfkill    string
	// SysRoot is /sys: where radios and their kill switches are found.
	SysRoot string
	// BootConfig is a Raspberry Pi's config.txt, read for disable-wifi.
	BootConfig string
	// Lan is the home network's port and address now (NetRoles).
	Lan func() (iface, addr string)
	// Ifaces gives the radio its address when it is the home network's port.
	Ifaces WiFiIfaces
	// InterfacesDir is /etc/network/interfaces.d: a stanza for the radio there is somebody else's.
	InterfacesDir string
	Now           func() time.Time
	// Settle is how long hostapd is given before it is asked whether it is up (3 s).
	Settle time.Duration
	/* Bridge is the home network's bridge when a port is one of its
	 * members, "" otherwise (1.213.0; NetRoles): hostapd puts the radio in
	 * it. */
	Bridge func(iface string) string
	/* Control, when given, is filled in so the ports' roles can write the
	 * file again with the radio in the bridge or out of it (1.213.0). */
	Control *WiFiControl
}

/* WiFiControl writes hostapd's file again from the settings kept, for the
 * ports' roles (1.213.0): the radio put in the home network's bridge, or
 * taken out of it. */
type WiFiControl struct {
	// Hold, when set, says why the Wi-Fi page waits: a change to the ports in play.
	Hold   func() string
	mgr    *CommitManager
	render func(ctx context.Context, args json.RawMessage) (rendered, hostapdconf.Settings)
	conf   string
}

/* Rebridge writes the file again as the settings and the ports' roles say,
 * and restarts hostapd with it -- when the panel's own settings are there
 * and the file comes out otherwise. No window of its own: it is undone
 * with the ports' change it belongs to. */
func (c *WiFiControl) Rebridge(ctx context.Context, actor, note string) error {
	if c == nil || c.mgr == nil {
		return nil
	}
	model := c.mgr.Model()
	if len(model) == 0 {
		return nil
	}
	if c.mgr.Pending() != nil {
		return fmt.Errorf("a Wi-Fi change is waiting to be kept or undone")
	}
	args, _ := json.Marshal(map[string]json.RawMessage{"model": model})
	r, _ := c.render(ctx, args)
	if len(r.Problems) > 0 {
		return fmt.Errorf("the Wi-Fi's file could not be written again: %s", strings.Join(r.Problems, "; "))
	}
	if old, err := os.ReadFile(c.conf); err == nil && withoutFirstLine(string(old)) == withoutFirstLine(r.Body) {
		return nil
	}
	_, err := c.mgr.CommitWith(r.Body, CommitOpts{NoConfirm: true, Actor: actor, Note: note, Scope: "wifi"})
	return err
}

/* Settings is the panel's own Wi-Fi as kept (1.218.0): what a new access
 * point copies. ok is false when the panel has never set one up. */
func (c *WiFiControl) Settings() (hostapdconf.Settings, bool) {
	var st hostapdconf.Settings
	if c == nil || c.mgr == nil {
		return st, false
	}
	model := c.mgr.Model()
	if len(model) == 0 || json.Unmarshal(model, &st) != nil {
		return st, false
	}
	return st, st.SSID != "" && st.Passphrase != ""
}

// Pending says a Wi-Fi change is waiting to be kept or undone.
func (c *WiFiControl) Pending() bool { return c != nil && c.mgr != nil && c.mgr.Pending() != nil }

// withoutFirstLine is a file without its first line: hostapd's, without its time.
func withoutFirstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return ""
}

// WiFiIfaces is the interfaces file, as far as the Wi-Fi needs it (InterfacesControl).
type WiFiIfaces interface {
	Method(iface string) string
	SetStatic(iface, addr, actor, note string) error
}

func (c WiFiConfig) bridge(iface string) string {
	if c.Bridge == nil {
		return ""
	}
	return c.Bridge(iface)
}

func (c WiFiConfig) systemctl() string {
	if c.Systemctl == "" {
		return "systemctl"
	}
	return c.Systemctl
}

func (c WiFiConfig) iw() string {
	if c.Iw == "" {
		return "iw"
	}
	return c.Iw
}

// radioPort is the machine's first Wi-Fi port and its radio's name ("", "" for none).
func (c WiFiConfig) radioPort() (iface, phy string) {
	dirs, _ := filepath.Glob(filepath.Join(c.SysRoot, "class", "net", "*", "phy80211"))
	sort.Strings(dirs)
	for _, d := range dirs {
		target, err := os.Readlink(d)
		if err != nil {
			continue
		}
		return filepath.Base(filepath.Dir(d)), filepath.Base(target)
	}
	return "", ""
}

// radio asks iw what the radio can do; nil when it cannot be asked.
func (c WiFiConfig) radio(ctx context.Context, phy string) *hostapdconf.Radio {
	if phy == "" {
		return nil
	}
	out, err := exec.CommandContext(ctx, c.iw(), "phy", phy, "info").Output()
	if err != nil {
		return nil
	}
	for _, r := range hostapdconf.ParsePhys(string(out)) {
		if r.Phy == phy {
			r := r
			return &r
		}
	}
	return nil
}

// blocked is the radio's kill switches: soft (unblocked by the panel) or hard (a switch).
func (c WiFiConfig) blocked() (soft, hard bool) {
	dirs, _ := filepath.Glob(filepath.Join(c.SysRoot, "class", "rfkill", "rfkill*"))
	for _, d := range dirs {
		if t, _ := os.ReadFile(filepath.Join(d, "type")); strings.TrimSpace(string(t)) != "wlan" {
			continue
		}
		if b, _ := os.ReadFile(filepath.Join(d, "soft")); strings.TrimSpace(string(b)) == "1" {
			soft = true
		}
		if b, _ := os.ReadFile(filepath.Join(d, "hard")); strings.TrimSpace(string(b)) == "1" {
			hard = true
		}
	}
	return soft, hard
}

/* unblock switches the radio on where it is switched off in software:
 * `rfkill unblock wlan`, outside the broker's sandbox -- the switch is a
 * device node, and /sys's files for it lead into /sys/devices, neither of
 * which the broker may write. */
func (c WiFiConfig) unblock(ctx context.Context) error {
	if soft, _ := c.blocked(); !soft {
		return nil
	}
	tool := c.Rfkill
	if tool == "" {
		tool = "rfkill"
	}
	argv := outside([]string{tool, "unblock", "wlan"})
	if out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput(); err != nil {
		return fmt.Errorf("the radio is switched off (rfkill) and could not be switched on: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

// disabledAtBoot says config.txt switches the radio off.
func (c WiFiConfig) disabledAtBoot() bool {
	b, err := os.ReadFile(c.BootConfig)
	if err != nil {
		return false
	}
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "#") && strings.Contains(l, "dtoverlay=disable-wifi") {
			return true
		}
	}
	return false
}

func (c WiFiConfig) active(ctx context.Context, unit string) bool {
	out, _ := exec.CommandContext(ctx, c.systemctl(), "is-active", unit).Output()
	return strings.TrimSpace(string(out)) == "active"
}

// otherStanza names a file in interfaces.d that sets the port up, or "".
func (c WiFiConfig) otherStanza(iface string) string {
	if c.InterfacesDir == "" {
		return ""
	}
	files, _ := filepath.Glob(filepath.Join(c.InterfacesDir, "*"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, l := range strings.Split(string(b), "\n") {
			fs := strings.Fields(l)
			if len(fs) >= 2 && (fs[0] == "iface" || fs[0] == "auto" || fs[0] == "allow-hotplug") && fs[1] == iface {
				return f
			}
		}
	}
	return ""
}

/* prepare is what a Wi-Fi change needs before hostapd is restarted with
 * it: hostapd unmasked and enabled (Debian ships it masked), the radio
 * unblocked, and -- the radio being the home network's port -- its
 * address in the interfaces file, unless somebody else's file has it. */
func (c WiFiConfig) prepare(ctx context.Context, s hostapdconf.Settings, actor string) error {
	for _, args := range [][]string{{"unmask", "hostapd"}, {"enable", "hostapd"}} {
		if out, err := exec.CommandContext(ctx, c.systemctl(), args...).CombinedOutput(); err != nil {
			return fmt.Errorf("hostapd could not be %sed: %s", args[0], strings.TrimSpace(string(out)))
		}
	}
	if err := c.unblock(ctx); err != nil {
		return err
	}
	if c.Lan == nil || c.Ifaces == nil {
		return nil
	}
	lan, addr := c.Lan()
	if lan != s.Iface || addr == "" || c.Ifaces.Method(s.Iface) == "static" {
		return nil
	}
	if f := c.otherStanza(s.Iface); f != "" {
		return fmt.Errorf("%s sets %s up as well; take its lines for %s out, and the panel writes them", f, s.Iface, s.Iface)
	}
	return c.Ifaces.SetStatic(s.Iface, addr, actor, "the Wi-Fi port, with the home network's address")
}

// WiFiState is the Wi-Fi as the page reads it.
type WiFiState struct {
	Iface    string                `json:"iface"`
	Radio    *hostapdconf.Radio    `json:"radio"`
	Channels map[string][]int      `json:"channels"`
	Settings *hostapdconf.Settings `json:"settings"`
	// HandWritten: a hostapd.conf the panel did not write is there; the first change replaces it.
	HandWritten bool                  `json:"hand_written,omitempty"`
	Running     bool                  `json:"running"`
	Lan         bool                  `json:"lan"`
	Problems    []string              `json:"problems"`
	Stations    []hostapdconf.Station `json:"stations"`
}

// RegisterWiFiVerbs adds wifi.state and the wifi.conf commit verbs.
func RegisterWiFiVerbs(reg *Registry, cfg WiFiConfig) (*CommitManager, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Settle == 0 {
		cfg.Settle = 3 * time.Second
	}
	sys, iw := cfg.systemctl(), cfg.iw()
	mgr, err := NewCommitManager(CommitConfig{
		Name: "wifi", ConfPath: cfg.ConfPath, StateDir: cfg.StateDir, Logger: cfg.Logger, Auditor: cfg.Auditor,
		NoValidator: true, // hostapd has no way to check a file but to start with it: the verify and the window are the check
		ApplyCmd:    []string{sys, "restart", "hostapd"},
		/* Up, and an access point: hostapd that starts on a channel the
		 * radio refuses can exit a moment after the restart said yes. */
		VerifyCmd: []string{"sh", "-c", fmt.Sprintf("sleep %d; %s is-active --quiet hostapd && %s dev | grep -q 'type AP'",
			int(cfg.Settle/time.Second), shellQuote(sys), shellQuote(iw))},
		RecoverCmd: []string{sys, "restart", "hostapd"},
		MaxMode:    0o600, // the password is in it
	})
	if err != nil {
		return nil, err
	}

	reg.Add(&Verb{
		Name: "wifi.state", Module: "wifi",
		Summary:  "The Wi-Fi: the radio and what it can do, the settings, whether hostapd runs, and the devices on it.",
		Validate: osNoArgs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			st := WiFiState{Problems: []string{}, Stations: []hostapdconf.Station{}, Channels: map[string][]int{}}
			iface, phy := cfg.radioPort()
			st.Iface = iface
			if iface == "" {
				if cfg.disabledAtBoot() {
					st.Problems = append(st.Problems, "The radio is switched off in "+cfg.BootConfig+" (dtoverlay=disable-wifi): take that line out and restart.")
				} else {
					st.Problems = append(st.Problems, "This machine has no Wi-Fi radio.")
				}
			} else {
				st.Radio = cfg.radio(ctx, phy)
				if st.Radio != nil && !st.Radio.AP {
					st.Problems = append(st.Problems, "This radio cannot be an access point.")
				}
				for _, b := range []string{"2.4", "5"} {
					if ch := st.Radio.Channels(b); len(ch) > 0 {
						st.Channels[b] = ch
					}
				}
				if _, hard := cfg.blocked(); hard {
					st.Problems = append(st.Problems, "The radio is switched off by a switch on the machine.")
				}
			}
			if cfg.active(ctx, "NetworkManager") {
				st.Problems = append(st.Problems, "NetworkManager is running and may take the Wi-Fi port over: switch it off for the panel to manage the Wi-Fi.")
			}
			if b := mgr.Model(); len(b) > 0 {
				var s hostapdconf.Settings
				if json.Unmarshal(b, &s) == nil {
					st.Settings = &s
				}
			}
			if body, err := os.ReadFile(cfg.ConfPath); err == nil && !strings.HasPrefix(string(body), hostapdconf.Marker) {
				st.HandWritten = true
			}
			st.Running = cfg.active(ctx, "hostapd")
			if cfg.Lan != nil {
				lan, _ := cfg.Lan()
				st.Lan = lan != "" && (lan == iface || cfg.bridge(iface) != "")
			}
			if st.Running && iface != "" {
				if out, err := exec.CommandContext(ctx, iw, "dev", iface, "station", "dump").Output(); err == nil {
					st.Stations = append(st.Stations, hostapdconf.ParseStations(string(out))...)
				}
			}
			return st, nil
		},
	})

	settingsOf := func(args json.RawMessage) (hostapdconf.Settings, error) {
		var a struct {
			Model json.RawMessage `json:"model"`
		}
		json.Unmarshal(args, &a)
		var s hostapdconf.Settings
		if err := json.Unmarshal(a.Model, &s); err != nil {
			return s, fmt.Errorf("the Wi-Fi's settings could not be read: %w", err)
		}
		return s, nil
	}
	// render is the file for a commit's settings, with the settings as they will be kept.
	render := func(ctx context.Context, args json.RawMessage) (rendered, hostapdconf.Settings) {
		s, err := settingsOf(args)
		if err != nil {
			return rendered{Problems: []string{err.Error()}}, s
		}
		iface, phy := cfg.radioPort()
		if s.Iface == "" {
			s.Iface = iface
		}
		if iface == "" || s.Iface != iface {
			return rendered{Problems: []string{"this machine has no Wi-Fi port called " + s.Iface}}, s
		}
		radio := cfg.radio(ctx, phy)
		if radio != nil && !radio.AP {
			return rendered{Problems: []string{"this radio cannot be an access point"}}, s
		}
		if p := s.Check(radio); len(p) > 0 {
			return rendered{Problems: p}, s
		}
		s.Bridge = cfg.bridge(s.Iface)
		body, err := hostapdconf.Render(s, radio, cfg.Now())
		if err != nil {
			return rendered{Problems: []string{err.Error()}}, s
		}
		model, _ := json.Marshal(s)
		return rendered{Body: body, Model: model}, s
	}
	if cfg.Control != nil {
		cfg.Control.mgr, cfg.Control.render, cfg.Control.conf = mgr, render, cfg.ConfPath
	}
	registerCommitVerbs(reg, commitVerbs{
		Module:  "wifi",
		Prefix:  "wifi.conf",
		Subject: "the Wi-Fi",
		Manager: mgr,
		Needs:   []UnveilPath{{Path: filepath.Dir(cfg.ConfPath), Perms: "rwc"}},
		Render: func(ctx context.Context, req proto.Request) (rendered, error) {
			r, _ := render(ctx, req.Args)
			return r, nil
		},
		Hold: func() string {
			if cfg.Control != nil && cfg.Control.Hold != nil {
				return cfg.Control.Hold()
			}
			return ""
		},
		/* Before hostapd is restarted with it: see prepare -- for
		 * settings that render, so a refused change touches nothing. */
		BeforeCommit: func(args json.RawMessage) (string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			r, s := render(ctx, args)
			if len(r.Problems) > 0 {
				return "", proto.Errorf(proto.CodeBadArgs, "%s", strings.Join(r.Problems, "; "))
			}
			if mgr.Pending() != nil {
				return "", proto.Errorf(proto.CodeFailed, "a Wi-Fi change is waiting to be kept or undone")
			}
			return "", cfg.prepare(ctx, s, "panel")
		},
	})
	return mgr, nil
}

/* PanelAccessPoint says the panel's own hostapd.conf (confPath, which
 * the Wi-Fi page writes) is for a port: for Router, which gives such a
 * port the LAN's address as it does a cable (1.145.0). */
func PanelAccessPoint(confPath string) func(iface string) bool {
	return func(iface string) bool {
		b, err := os.ReadFile(confPath)
		if err != nil || !strings.HasPrefix(string(b), hostapdconf.Marker) {
			return false
		}
		for _, l := range strings.Split(string(b), "\n") {
			if strings.TrimSpace(l) == "interface="+iface {
				return true
			}
		}
		return false
	}
}

// shellQuote quotes a path for sh -c.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
