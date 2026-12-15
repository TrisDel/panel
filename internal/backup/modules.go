package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"panel/internal/durable"
)

/* Which modules are on, in a backup and in a restore (1.146.0, decision
 * 225: "a restore should restore modules").
 *
 * # WHAT IS CARRIED
 *
 * The choice, not the state file. A backup records, for each module a
 * person can switch, whether it was on -- not modules_state itself, whose
 * entries also hold the parts that follow their group (DNS and DHCP follow
 * Router), the hidden modules that follow what needs them (Containers
 * follows Apps), and who changed what when on another machine. Those
 * follow from the choices, so restoring the choices restores them.
 *
 * # HOW IT IS APPLIED
 *
 * Not by writing modules_state. A module switched on has work to do --
 * Router installs its firewall and starts dnsmasq, NAS starts Samba, a
 * module can lack its packages -- and a state file that says "on" over a
 * machine that has done none of it is the half-done module the gate exists
 * to prevent. So the restore writes a PLAN beside its snapshot, and after
 * the restart the broker switches each module the way the Modules page
 * does, installing what one lacks first (ModulePlan, and the broker's
 * restore_modules.go). Undoing the restore switches them back the same
 * way.
 */

// ModuleNow is one module as this machine has it, for Compare.
type ModuleNow struct {
	ID        string
	Name      string
	On        bool
	ForcedOff bool
	// Missing are the packages switching it on would install: its own and
	// those of what it requires.
	Missing []string
}

// ModulePlan is the module half of a restore, kept in the snapshot.
type ModulePlan struct {
	// Want is the backup's choices; Before is this machine's when the
	// restore was applied, for an undo to go back to.
	Want   map[string]bool `json:"want"`
	Before map[string]bool `json:"before"`
	/* LanIface and LanAddr are Router's LAN port when the restore switches
	 * it on (decision 225): the backup's port, or the one chosen in the
	 * preview, at the address the backup's DHCP range is in. */
	LanIface string `json:"lan_iface,omitempty"`
	LanAddr  string `json:"lan_addr,omitempty"`
	/* State is where it is: "apply" until the broker starts on it,
	 * "applying", "applied"; an undo makes it "undo", then "undone". */
	State string `json:"state"`
	// Problems are what a module said, by id, when it could not be
	// switched; shown with the restore.
	Problems map[string]string `json:"problems,omitempty"`
	Changed  time.Time         `json:"changed"`
}

// The plan's states.
const (
	PlanApply    = "apply"
	PlanApplying = "applying"
	PlanApplied  = "applied"
	PlanUndo     = "undo"
	PlanUndone   = "undone"
)

func (c RestoreConfig) planPath() string { return filepath.Join(c.snapshotDir(), "modules.json") }

/* NewModulePlan is the plan for restoring c onto a machine whose
 * switchable modules are now as `now` says. Only modules this machine has;
 * nil when the backup carries no choices (one made before 1.146.0), so
 * nothing is switched. */
func NewModulePlan(c *Contents, now map[string]bool, lanIface string) *ModulePlan {
	if c == nil || c.Modules == nil || now == nil {
		return nil
	}
	p := &ModulePlan{Want: map[string]bool{}, Before: map[string]bool{}, State: PlanApply}
	for id, on := range now {
		p.Before[id] = on
		if want, ok := c.Modules[id]; ok {
			p.Want[id] = want
		}
	}
	if p.Want["router"] && !now["router"] {
		p.LanIface = lanIface
		if p.LanIface == "" {
			p.LanIface = lanIfaceOf(c.PanelConf)
		}
		p.LanAddr = LanAddrOf(c)
	}
	return p
}

// SaveModulePlan writes the plan beside the snapshot, durably: an undo
// at the second boot depends on it.
func SaveModulePlan(rc RestoreConfig, p *ModulePlan) error {
	if p == nil {
		return errors.New("there is no plan to keep")
	}
	p.Changed = time.Now().UTC()
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return durable.WriteFile(rc.planPath(), append(b, '\n'), 0o600)
}

// LoadModulePlan is the plan, or nil when the last restore had none.
func LoadModulePlan(rc RestoreConfig) (*ModulePlan, error) {
	b, err := os.ReadFile(rc.planPath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p ModulePlan
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("the restore's module plan could not be read: %w", err)
	}
	return &p, nil
}

/* planUndo marks the plan for undoing, from UndoRestore. One the broker
 * never started on is done with -- nothing was switched; one it started
 * or finished is switched back by the broker, now if it is running or at
 * its next start. */
func planUndo(rc RestoreConfig) error {
	p, err := LoadModulePlan(rc)
	if err != nil || p == nil {
		return err
	}
	switch p.State {
	case PlanApply:
		p.State = PlanUndone
	case PlanApplying, PlanApplied:
		p.State = PlanUndo
	default:
		return nil
	}
	return SaveModulePlan(rc, p)
}

/* LanAddrOf is the address the backup's router had on its LAN: what its
 * DHCP handed out as the gateway, or the first address of the range's
 * network when that was left to default. "" when the backup has no DHCP
 * settings to tell by. */
func LanAddrOf(c *Contents) string {
	if c == nil || len(c.DHCPModel) == 0 {
		return ""
	}
	var m struct {
		Router   string `json:"router"`
		DHCPFrom string `json:"dhcp_from"`
	}
	if json.Unmarshal(c.DHCPModel, &m) != nil {
		return ""
	}
	if ip := net.ParseIP(m.Router).To4(); ip != nil {
		return ip.String()
	}
	if ip := net.ParseIP(m.DHCPFrom).To4(); ip != nil {
		return net.IPv4(ip[0], ip[1], ip[2], 1).String()
	}
	return ""
}

/* compareModules says which modules the restore would switch, and what it
 * would install. Named, as the accounts are: "NAS and VPN would be
 * switched on" is a sentence somebody checks. */
func compareModules(c *Contents, m Machine) []Difference {
	if len(m.Modules) == 0 {
		return nil
	}
	if c.Modules == nil {
		return []Difference{{
			Kind: "modules", What: "which modules are on is not in the backup",
			Detail: "it was made before the panel kept that (1.146.0), so the " +
				"modules stay as they are on this machine.",
		}}
	}
	here := map[string]ModuleNow{}
	for _, x := range m.Modules {
		here[x.ID] = x
	}
	var on, off, forced, absent, pkgs []string
	router := false
	for _, id := range sortedKeys(c.Modules) {
		want := c.Modules[id]
		now, ok := here[id]
		switch {
		case !ok:
			if want {
				absent = append(absent, id)
			}
		case want == now.On:
		case want && now.ForcedOff:
			forced = append(forced, now.Name)
		case want:
			on = append(on, now.Name)
			pkgs = appendNew(pkgs, now.Missing...)
			router = router || id == "router"
		default:
			off = append(off, now.Name)
		}
	}
	var out []Difference
	if len(on) > 0 {
		d := Difference{Kind: "modules", What: "modules would be switched on",
			Detail: names(on) + " " + isAre(on) + " on in the backup and off here. They are " +
				"switched on after the restart, before you keep the restore, so you can see them work."}
		if router {
			lan := lanIfaceOf(c.PanelConf)
			if m.LanChoice != "" {
				lan = m.LanChoice
			}
			if addr := LanAddrOf(c); lan != "" && addr != "" {
				d.Detail += fmt.Sprintf(" Router's LAN port is %s, at %s, as in the backup.", lan, addr)
			}
		}
		out = append(out, d)
	}
	if len(pkgs) > 0 {
		out = append(out, Difference{Kind: "modules", What: "packages would be installed",
			Detail: strings.Join(pkgs, ", ") + ", from the internet, for the modules switched on. " +
				"Undoing the restore switches those modules off and leaves the packages; the " +
				"Modules page can remove them."})
	}
	if len(off) > 0 {
		out = append(out, Difference{Kind: "modules", What: "modules would be switched off",
			Detail: names(off) + " " + isAre(off) + " off in the backup and on here. Their " +
				"settings and data stay, as switching off on the Modules page leaves them."})
	}
	if len(forced) > 0 {
		out = append(out, Difference{Kind: "modules", What: "modules stay off",
			Detail: names(forced) + " " + isAre(forced) + " on in the backup and turned off by " +
				"modules_disabled in this machine's panel.conf, which wins."})
	}
	if len(absent) > 0 {
		out = append(out, Difference{Kind: "modules", What: "modules this panel does not have",
			Detail: strings.Join(absent, ", ") + " " + isAre(absent) + " on in the backup and not " +
				"part of this panel, so nothing is done for " + map[bool]string{true: "it", false: "them"}[len(absent) == 1] + "."})
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func appendNew(to []string, xs ...string) []string {
	for _, x := range xs {
		if !contains(to, x) {
			to = append(to, x)
		}
	}
	return to
}

func names(xs []string) string {
	if len(xs) == 1 {
		return xs[0]
	}
	return strings.Join(xs[:len(xs)-1], ", ") + " and " + xs[len(xs)-1]
}

func isAre(xs []string) string {
	if len(xs) == 1 {
		return "is"
	}
	return "are"
}
