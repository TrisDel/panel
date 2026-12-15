package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

/* Sources are the files a backup is made from.
 *
 * Paths rather than contents, because the collector runs in the root tier
 * and these are root-only files: panel.conf, the WireGuard configuration
 * with its private key, the TLS key. Nothing below root can read them, and
 * nothing below root should have to.
 */
type Sources struct {
	PanelConf     string // /etc/panel/panel.conf
	FirewallModel string // fw_state_dir/model.json
	DHCPModel     string // dhcp_state_dir/model.json
	WireGuardConf string // wg_dir/wg0.conf
	TLSCert       string
	TLSKey        string
	BlocklistDir  string
	/* State is the household's and the devices' settings kept as files
	 * (1.203.0): by the name in StateFiles, its path here. A name with no
	 * path is not collected, nor restored. */
	State map[string]string
}

/* StateFile is one of the files that hold what somebody set up, outside
 * the models a backup always carried (1.203.0, decisions 413, 415): the
 * operator moving his router to new hardware would have lost them. None
 * names a port; each is read again by its owner on every use, so a
 * restored one is in force without anything held in memory overwriting
 * it. Name is its key in a backup; Dir which directory (StateDirs), File
 * its name there; Label what the restore says it replaced; Mode its
 * owner's own. */
type StateFile struct {
	Name, Dir, File, Label string
	Mode                   os.FileMode
}

// StateDirs are the directories StateFiles live in.
type StateDirs struct{ Firewall, DHCP, WG, Split string }

// StateFiles are the ones a backup carries.
var StateFiles = []StateFile{
	{"networks.json", "fw", "networks.json", "the Isolated and Guest networks", 0o600},
	{"networks-allow.json", "fw", "networks-allow.json", "what Isolated devices may reach at home", 0o600},
	{"offline.json", "fw", "offline.json", "devices with no internet", 0o600},
	{"paused.json", "fw", "paused.json", "paused devices", 0o640},
	{"blocked.json", "fw", "blocked.json", "websites blocked for a device", 0o640},
	{"shaping.json", "fw", "shaping.json", "sharing the line, and device priorities", 0o640},
	{"adblock-exempt.json", "dhcp", "adblock-exempt.json", "devices that skip ad blocking", 0o600},
	/* The VPN's own model (1.203.0, decision 415): the VPN page and Add a
	 * device read it, not wg0.conf -- restored without it, the tunnel ran
	 * and the page said there was none. It holds the private key, as
	 * wg0.conf does. And the devices sent over a tunnel dialing out. */
	{"vpn-model.json", "wg", "model.json", "the VPN as its page shows it", 0o600},
	{"split.json", "split", "split.json", "devices sent over the tunnel", 0o600},
}

/* The tunnels after the first (1.211.0): each one's model -- from which
 * its file is written again at start, as the first's is -- and the
 * devices sent over it. wg1 to wg7, as the broker names them. */
func init() {
	for i := 1; i <= 7; i++ {
		iface := fmt.Sprintf("wg%d", i)
		StateFiles = append(StateFiles,
			StateFile{"vpn-" + iface + "-model.json", "wg", filepath.Join("tunnels", iface, "model.json"), "the VPN tunnel " + iface, 0o600},
			StateFile{"split-" + iface + ".json", "split", filepath.Join(iface, "split.json"), "devices sent over the VPN tunnel " + iface, 0o600})
	}
}

// StatePaths is where StateFiles live, for the broker and for panelctl's undo at boot alike.
func StatePaths(d StateDirs) map[string]string {
	dirs := map[string]string{"fw": d.Firewall, "dhcp": d.DHCP, "wg": d.WG, "split": d.Split}
	out := map[string]string{}
	for _, f := range StateFiles {
		if dir := dirs[f.Dir]; dir != "" {
			out[f.Name] = filepath.Join(dir, f.File)
		}
	}
	return out
}

/* Contents is what an archive holds, before sealing.
 *
 * Every part is optional and absence is recorded rather than guessed at.
 * A machine with no VPN configured has no wg0.conf, and a backup that
 * silently omitted it would be indistinguishable from one taken before the
 * file could be read -- which matters at restore, where "this backup has no
 * VPN" and "this backup could not read your VPN" want different answers.
 */
type Contents struct {
	TakenAt time.Time `json:"taken_at"`
	Panel   string    `json:"panel"`
	Host    string    `json:"host"`

	PanelConf     string          `json:"panel_conf,omitempty"`
	FirewallModel json.RawMessage `json:"firewall_model,omitempty"`
	DHCPModel     json.RawMessage `json:"dhcp_model,omitempty"`
	WireGuardConf string          `json:"wireguard_conf,omitempty"`
	TLSCert       string          `json:"tls_cert,omitempty"`
	TLSKey        string          `json:"tls_key,omitempty"`
	Blocklists    []string        `json:"blocklists,omitempty"`

	/* Accounts arrive from panel-api, which owns the database; the broker
	 * has no store. Carried as raw JSON so this package does not need the
	 * user schema -- and so a change to that schema does not have to be
	 * made in two places.
	 *
	 * They ARE included, decided rather than assumed: a restore that
	 * cannot log anybody in is not a restore. The preview names which
	 * accounts it would replace, which is where the danger is handled. */
	Accounts json.RawMessage `json:"accounts,omitempty"`

	/* State is StateFiles' contents by name (1.203.0); a file that wasn't
	 * there isn't here, and a restore leaves this machine's alone. */
	State map[string]json.RawMessage `json:"state,omitempty"`

	/* Modules is which modules were on, by id: each one a person can
	 * switch, and not the parts and hidden modules that follow them
	 * (1.146.0, decision 225; see modules.go). nil in a backup made before
	 * then, which a restore reads as "leave the modules alone". Set by the
	 * broker, which has the gate. */
	Modules map[string]bool `json:"modules,omitempty"`

	/* What could not be read, and why. NOT an error from Collect: a
	 * machine with no VPN should still get a backup of everything else,
	 * and a backup that refuses entirely because one optional file is
	 * missing is a backup nobody has. */
	Missing map[string]string `json:"missing,omitempty"`
}

/* Collect gathers the privileged parts of a backup.
 *
 * What is deliberately NOT here:
 *
 *   The audit trail. It is an append-only record of what happened on ONE
 *   machine. Restoring it onto another would be a lie in the one file
 *   whose whole value is that it is not.
 *
 *   The logs, for the same reason and because they are large.
 *
 *   Lease files and other derived state. dnsmasq rebuilds them, and a
 *   restored lease database describing devices that are not on this
 *   network is worse than none.
 *
 *   Sessions. Restoring somebody else's live session is not a feature.
 */
func Collect(src Sources, panelVersion, host string, accounts json.RawMessage) (*Contents, error) {
	c := &Contents{
		TakenAt:  time.Now(),
		Panel:    panelVersion,
		Host:     host,
		Accounts: accounts,
		Missing:  map[string]string{},
	}

	text := func(name, path string, into *string) {
		if path == "" {
			c.Missing[name] = "no path is configured for it"
			return
		}
		b, err := os.ReadFile(path)
		if err != nil {
			c.Missing[name] = err.Error()
			return
		}
		*into = string(b)
	}
	raw := func(name, path string, into *json.RawMessage) {
		if path == "" {
			c.Missing[name] = "no path is configured for it"
			return
		}
		b, err := os.ReadFile(path)
		if err != nil {
			c.Missing[name] = err.Error()
			return
		}
		if !json.Valid(b) {
			/* Recorded rather than carried. A model that will not parse
			 * cannot be restored, and putting it in the archive anyway
			 * moves the failure to the restore -- onto a machine that is
			 * probably already in trouble. */
			c.Missing[name] = "the stored model is not valid JSON"
			return
		}
		*into = json.RawMessage(b)
	}

	text("panel.conf", src.PanelConf, &c.PanelConf)
	raw("firewall model", src.FirewallModel, &c.FirewallModel)
	raw("DHCP and DNS model", src.DHCPModel, &c.DHCPModel)
	text("WireGuard configuration", src.WireGuardConf, &c.WireGuardConf)
	text("TLS certificate", src.TLSCert, &c.TLSCert)
	text("TLS key", src.TLSKey, &c.TLSKey)

	for _, f := range StateFiles {
		path := src.State[f.Name]
		if path == "" {
			continue
		}
		b, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue // never set up here: nothing to carry, and nothing missing
		}
		if err != nil {
			c.Missing[f.Label] = err.Error()
			continue
		}
		if !json.Valid(b) {
			c.Missing[f.Label] = "the stored file is not valid JSON"
			continue
		}
		if c.State == nil {
			c.State = map[string]json.RawMessage{}
		}
		c.State[f.Name] = json.RawMessage(b)
	}

	if src.BlocklistDir != "" {
		entries, err := os.ReadDir(src.BlocklistDir)
		if err != nil {
			c.Missing["blocklists"] = err.Error()
		} else {
			for _, e := range entries {
				if !e.IsDir() {
					/* The NAMES of the enabled lists, not their contents.
					 * A blocklist is megabytes of hostnames fetched from
					 * somewhere else; what is worth preserving is which
					 * ones somebody chose. The restore re-fetches. */
					c.Blocklists = append(c.Blocklists, e.Name())
				}
			}
		}
	}

	/* A backup with nothing in it is a failure, not an empty backup.
	 * Everything optional can be absent on a legitimate machine, but if
	 * NOTHING could be read then the paths are wrong or the collector is
	 * running somewhere it cannot see -- and handing somebody an archive
	 * of nothing, which restores nothing, is the worst outcome available.
	 */
	if c.PanelConf == "" && c.FirewallModel == nil && c.DHCPModel == nil &&
		c.WireGuardConf == "" && len(c.Accounts) == 0 {
		return nil, fmt.Errorf("nothing could be read for the backup: %v", c.Missing)
	}
	if len(c.Missing) == 0 {
		c.Missing = nil
	}
	return c, nil
}

// Payload renders the contents for sealing.
func (c *Contents) Payload() ([]byte, error) {
	if c == nil {
		return nil, errors.New("there is nothing to write")
	}
	return json.Marshal(c)
}

/* Digest is what the contents hold, the time they were taken left out
 * (1.183.0): the same digest the next night is nothing new to send. */
func (c *Contents) Digest() string {
	x := *c
	x.TakenAt = time.Time{}
	b, _ := json.Marshal(&x)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Parse reads the contents back out of an opened payload.
func Parse(payload []byte) (*Contents, error) {
	var c Contents
	if err := json.Unmarshal(payload, &c); err != nil {
		return nil, fmt.Errorf("the backup's contents could not be read: %w", err)
	}
	return &c, nil
}

/* Filename is what the download is called.
 *
 * The hostname and the date, because somebody with four of these in a
 * folder needs to tell them apart, and "backup.panel" four times does not.
 * Sanitised, since the hostname comes from the machine and ends up as a
 * filename on somebody else's computer.
 */
func Filename(host string, at time.Time) string {
	safe := make([]rune, 0, len(host))
	for _, r := range host {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9', r == '-', r == '_':
			safe = append(safe, r)
		default:
			safe = append(safe, '-')
		}
	}
	name := string(safe)
	if name == "" {
		name = "panel"
	}
	return filepath.Base(name + "-" + at.Format("2006-01-02-1504") + ".panelbackup")
}
