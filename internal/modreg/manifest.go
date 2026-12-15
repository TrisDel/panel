// Package modreg discovers installed panel modules, validates their manifests
// and wires them into the API tier.
//
// A module is a directory that a package can drop in. Nothing about it is
// compiled into panel-api: the core reads the manifest, proxies the module's
// API namespace to its unix socket, registers its event channels, and serves
// its UI bundle. A module that is packaged but not running is reported as
// unavailable rather than breaking the panel.
package modreg

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"panel/internal/cards"
	"panel/internal/events"
	"panel/internal/rbac"
)

// APIVersion is the module contract this build of the core implements.
const APIVersion = 1

var idRE = regexp.MustCompile(`^[a-z][a-z0-9_]{1,15}$`)

// ValidID says whether id could be a module's.
func ValidID(id string) bool { return idRE.MatchString(id) }

// Service is a port a module answers on.
type Service struct {
	Name  string `json:"name"`
	Proto string `json:"proto"`
	Port  string `json:"port"`
	/* Scope is who may reach it (1.95.0, decided with the operator):
	 * "local" -- the machine's own networks -- or "anywhere". Read by the
	 * base firewall of a device that is not a router (step 3's second
	 * stage); today it names ports for "Open to the network". */
	Scope string `json:"scope"`
	Note  string `json:"note,omitempty"`
}

/* Capabilities are the ones a manifest may ask for, by the number Linux
 * gives them: the ones the master keeps to hand on (1.147.0; net_raw since
 * 1.156.0, for the network module's reading of DNS answers, decision 265).
 * Anything else a module daemon needs, it asks the broker for. */
var Capabilities = map[string]uintptr{"net_admin": 12, "net_raw": 13, "kill": 5}

// Manifest is the on-disk module.json.
type Manifest struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Summary    string `json:"summary"`
	Version    string `json:"version"`
	APIVersion int    `json:"api_version"`
	Socket     string `json:"socket"`
	RunAs      string `json:"run_as"`
	/* Capabilities are what the master hands the daemon across to its own
	 * account (1.147.0, decision 226), as ambient capabilities: "net_admin"
	 * or "kill", the two the master keeps to pass on. */
	Capabilities []string `json:"capabilities,omitempty"`
	/* Reads are log files the daemon reads that another program writes
	 * (1.147.0): the master gives the daemon's group read on each. Under
	 * /var/log only. */
	Reads []string `json:"reads,omitempty"`
	// Exec is the daemon the master starts. Empty means the conventional
	// path, <libexec>/panel-mod-<id>.
	Exec string `json:"exec,omitempty"`
	// Args are appended to the arguments the master always supplies, so a
	// module can carry its own settings without the master knowing anything
	// about them.
	Args []string `json:"args,omitempty"`
	// Provides are the services this module runs, so that something else can
	// notice they are not reachable. Declaring is all a module does: it never
	// reaches into another's configuration, and the firewall never learns what
	// a resolver is. The person is shown the gap and decides.
	Provides []Service `json:"provides,omitempty"`
	// WantsState asks the supervisor for a directory this module may write to,
	// created with the module's own ownership and passed as -state. A module
	// cannot make one for itself: everything above it is root-owned, which is
	// the point.
	WantsState bool `json:"wants_state,omitempty"`
	/* WantsMemory asks the master for the memory's kind as the firmware
	 * says it, which only root reads (1.148.0): passed as -memory. */
	WantsMemory bool `json:"wants_memory,omitempty"`
	// WantsPanelPort asks the supervisor to pass -panel-port. Only a module
	// that has to reason about the panel's own reachability needs it, and
	// asking is better than every module being handed it regardless.
	WantsPanelPort bool `json:"wants_panel_port,omitempty"`
	/* Base is a module this device cannot run without, so it cannot be
	 * disabled from the Modules page (1.92.0). panel.conf's
	 * modules_disabled still can, as it always could. */
	Base bool `json:"base,omitempty"`
	/* Packages are the Debian packages the module needs. Exact names,
	 * never taken from a request: enabling a module whose packages are
	 * not installed is refused, and says which (1.92.0). Installing them
	 * is the install job's, which is step 2 of design/appliances.md. */
	Packages []string `json:"packages,omitempty"`
	/* Group is a module with no daemon of its own (1.96.0): it switches
	 * the modules that are PartOf it, as one row on the Modules page.
	 * Router is one -- DNS and DHCP are its parts (design/appliances.md,
	 * decision 13). It has no socket, page, permissions or verbs. */
	Group bool `json:"group,omitempty"`
	// PartOf names the group this module belongs to. It is on exactly
	// when the group is, and has no row of its own.
	PartOf string `json:"part_of,omitempty"`
	// Requires names modules that must be on while this one is: enabling
	// this one enables them, and they cannot be disabled while it is on
	// (Router requires Firewall, decision 4).
	Requires []string `json:"requires,omitempty"`
	/* Hidden is a module nobody switches by hand (1.112.0, decision 80):
	 * it has no row on the Modules page and no menu entry, and is switched
	 * on with the modules that require it and off when the last of them
	 * goes off. Containers is one: Podman, which Apps needs and which has
	 * nothing to do on its own. Its packages are shown, and installed,
	 * as the requiring module's. */
	Hidden bool `json:"hidden,omitempty"`
	/* DefaultOff: off until somebody switches it on (1.107.0). A module
	 * the state file does not mention is otherwise on -- right for the
	 * modules every machine had before there was a choice, wrong for one
	 * an upgrade adds. Read the same way by the master and the broker
	 * (modstate.Resolve), so neither starts it for a moment. */
	DefaultOff  bool         `json:"default_off,omitempty"`
	UI          string       `json:"ui"`
	Nav         Nav          `json:"nav"`
	Permissions []Permission `json:"permissions"`
	Channels    []ChannelDef `json:"channels"`
	Verbs       []string     `json:"verbs"`
	// Cards are what the module offers Home (1.99.0; package cards).
	Cards []cards.Decl `json:"cards,omitempty"`
	/* Events says the module answers GET /events: what happens, as it
	 * happens (1.100.0; package modevents). The web tier keeps it open. */
	Events bool `json:"events,omitempty"`
}

type Nav struct {
	Section string `json:"section"`
	Label   string `json:"label"`
	Order   int    `json:"order"`
	/* Find is what the panel's search finds on this module's page besides
	 * its name (1.154.0, decision 262): "Port forwards" opens the
	 * Firewall. Words a person would type, as the page says them. */
	Find []string `json:"find,omitempty"`
}

// The most search words a page may bring, and the longest one.
const (
	maxFind    = 12
	maxFindLen = 40
)

type Permission struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
}

type ChannelDef struct {
	Name     string `json:"name"`
	Perm     string `json:"perm"`
	Desc     string `json:"desc"`
	Delivery string `json:"delivery"` // "lossy" or "lossless"
	Replay   int    `json:"replay"`
}

func (c ChannelDef) delivery() events.Delivery {
	if strings.EqualFold(c.Delivery, "lossless") {
		return events.Lossless
	}
	return events.Lossy
}

// Validate enforces every rule that keeps one module from reaching into
// another's namespace. It runs before anything from the module is trusted.
// A declared service names one port, so a module cannot smuggle a rule in as
// a port list.
var portRE = regexp.MustCompile(`^[0-9]{1,5}$`)

// pkgRE is Debian policy's package name: lower case, digits, + - and .,
// at least two characters, starting alphanumeric.
var pkgRE = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]*[a-z0-9+]$`) // not ending in "-", which apt reads as "remove"

func (m *Manifest) Validate(dirName string) error {
	if !idRE.MatchString(m.ID) {
		return fmt.Errorf("id %q must match %s", m.ID, idRE)
	}
	if m.ID == "core" {
		return fmt.Errorf(`id "core" is reserved`)
	}
	if m.ID != dirName {
		return fmt.Errorf("id %q does not match its directory %q", m.ID, dirName)
	}
	if m.APIVersion != APIVersion {
		return fmt.Errorf("api_version %d, core implements %d", m.APIVersion, APIVersion)
	}
	if m.Name == "" {
		return fmt.Errorf("name is required")
	}
	if m.Group {
		if m.Socket != "" || m.Exec != "" || m.RunAs != "" || m.UI != "" ||
			len(m.Permissions) > 0 || len(m.Channels) > 0 || len(m.Verbs) > 0 || len(m.Provides) > 0 {
			return fmt.Errorf("a group has no daemon, page, permissions, channels, verbs or ports of its own")
		}
		if m.Base || m.PartOf != "" {
			return fmt.Errorf("a group cannot be base or part of another group")
		}
	} else if !filepath.IsAbs(m.Socket) {
		return fmt.Errorf("socket %q must be an absolute path", m.Socket)
	}
	if m.Hidden && (m.Base || m.Group || m.PartOf != "") {
		return fmt.Errorf("a hidden module is switched by what requires it: it cannot be base, a group or part of one")
	}
	if m.PartOf != "" {
		if !idRE.MatchString(m.PartOf) || m.PartOf == m.ID {
			return fmt.Errorf("part_of %q is not another module", m.PartOf)
		}
		if m.Base {
			return fmt.Errorf("a module that is part of a group cannot be base; the group decides")
		}
	}
	for _, r := range m.Requires {
		if !idRE.MatchString(r) || r == m.ID {
			return fmt.Errorf("requires %q is not another module", r)
		}
	}

	/* Search words (1.154.0): a page's own, so a group, which has none,
	 * brings none; a few short ones, each something to type. */
	if len(m.Nav.Find) > 0 && (m.Group || m.Hidden) {
		return fmt.Errorf("nav.find: a group or a hidden module has no page to find")
	}
	if len(m.Nav.Find) > maxFind {
		return fmt.Errorf("nav.find: %d words, at most %d", len(m.Nav.Find), maxFind)
	}
	for _, f := range m.Nav.Find {
		if t := strings.TrimSpace(f); t == "" || t != f || len(f) > maxFindLen {
			return fmt.Errorf("nav.find: %q must be 1 to %d characters, without spaces around it", f, maxFindLen)
		}
	}

	prefix := m.ID + "."
	for _, p := range m.Permissions {
		if !strings.HasPrefix(p.Name, prefix) {
			return fmt.Errorf("permission %q is not namespaced under %q", p.Name, m.ID)
		}
		if !rbac.Valid(p.Name) {
			return fmt.Errorf("permission %q is not a valid pattern", p.Name)
		}
	}
	for _, c := range m.Channels {
		if !strings.HasPrefix(c.Name, prefix) {
			return fmt.Errorf("channel %q is not namespaced under %q", c.Name, m.ID)
		}
		if !strings.HasPrefix(c.Perm, prefix) {
			return fmt.Errorf("channel %q requires permission %q outside its namespace", c.Name, c.Perm)
		}
	}
	for _, v := range m.Verbs {
		if !strings.HasPrefix(v, prefix) {
			return fmt.Errorf("verb %q is not namespaced under %q", v, m.ID)
		}
	}
	seenCard := map[string]bool{}
	for _, c := range m.Cards {
		if m.Group {
			return fmt.Errorf("a group has no cards of its own")
		}
		if err := c.Validate(); err != nil {
			return err
		}
		// Its own module's permission, as a page's: a module cannot hand
		// its card to whoever holds another's.
		if !strings.HasPrefix(c.Perm, prefix) {
			return fmt.Errorf("card %q needs permission %q outside its namespace", c.ID, c.Perm)
		}
		declared := false
		for _, p := range m.Permissions {
			declared = declared || p.Name == c.Perm
		}
		/* One the module declares: a card asking for a permission nobody
		 * can hold would be fetched with a grant the module refuses, and
		 * never fill -- with the reason nowhere. */
		if !declared {
			return fmt.Errorf("card %q needs permission %q, which the module does not declare", c.ID, c.Perm)
		}
		if seenCard[c.ID] {
			return fmt.Errorf("card %q is declared twice", c.ID)
		}
		seenCard[c.ID] = true
	}
	if m.UI != "" {
		if filepath.IsAbs(m.UI) || strings.Contains(m.UI, "..") {
			return fmt.Errorf("ui %q must be a relative path inside the module directory", m.UI)
		}
	}
	if m.Exec != "" && !filepath.IsAbs(m.Exec) {
		return fmt.Errorf("exec %q must be an absolute path", m.Exec)
	}
	for _, p := range m.Provides {
		switch p.Proto {
		case "tcp", "udp":
		default:
			return fmt.Errorf("provides %q: protocol must be tcp or udp", p.Name)
		}
		if !portRE.MatchString(p.Port) {
			return fmt.Errorf("provides %q: %q is not a port", p.Name, p.Port)
		}
		/* A name a person reads, short (review L3): it becomes a rule's
		 * label in the base firewall. */
		if p.Name == "" || len(p.Name) > 40 || strings.ContainsAny(p.Name, "\r\n\t\"\\") {
			return fmt.Errorf("provides: %q is not a short name", p.Name)
		}
		switch p.Scope {
		case "local", "anywhere":
		default:
			return fmt.Errorf("provides %q: scope must be local or anywhere, not %q", p.Name, p.Scope)
		}
	}
	for _, p := range m.Packages {
		if !pkgRE.MatchString(p) {
			return fmt.Errorf("packages: %q is not a Debian package name", p)
		}
	}
	if m.Base && len(m.Packages) > 0 {
		/* A base module is always on, so nothing would ever check that
		 * its packages are there -- the list would be a promise with no
		 * one keeping it. The base's packages are the install's. */
		return fmt.Errorf("a base module cannot declare packages; the install provides them")
	}
	for _, c := range m.Capabilities {
		if _, ok := Capabilities[c]; !ok {
			return fmt.Errorf("capabilities: %q is not one the master can hand on (net_admin, net_raw, kill)", c)
		}
	}
	for _, r := range m.Reads {
		if !filepath.IsAbs(r) || filepath.Clean(r) != r || !strings.HasPrefix(r, "/var/log/") {
			return fmt.Errorf("reads: %q is not a file under /var/log", r)
		}
	}
	if m.Group && (len(m.Capabilities) > 0 || len(m.Reads) > 0) {
		return fmt.Errorf("a group has no daemon to give capabilities or files to")
	}
	for _, a := range m.Args {
		// The master passes these to exec as an argument vector, never through
		// a shell, but a newline in one would still make a mess of the logs.
		if strings.ContainsAny(a, "\r\n") {
			return fmt.Errorf("args may not span lines")
		}
	}
	return nil
}

// Module is a validated manifest plus its runtime state.
type Module struct {
	Manifest
	Dir string `json:"-"`
	// Available is false when the module is packaged but its socket is absent,
	// which is what a stopped module daemon looks like.
	Available bool   `json:"available"`
	Problem   string `json:"problem,omitempty"`

	/* Whether this device has it switched on, and why (1.92.0), as the
	 * broker reports it -- the broker owns the state; see SetStates.
	 * Until the broker has said, what its manifest says: on, unless it is
	 * default_off (1.116.1). */
	Enabled   bool     `json:"enabled"`
	Why       string   `json:"why,omitempty"`
	ForcedOff bool     `json:"forced_off,omitempty"`
	Missing   []string `json:"missing,omitempty"`
	// DownloadSize is what installing the missing packages would download,
	// as far as this machine's package lists say (1.94.0); 0 when unknown.
	DownloadSize int64     `json:"download_size,omitempty"`
	Changed      time.Time `json:"changed,omitzero"`
	By           string    `json:"by,omitempty"`
	// Effect is what disabling would do right now, in a sentence.
	Effect string `json:"effect,omitempty"`
	// Notice is what the module asks of the Modules page (1.97.0).
	Notice map[string]any `json:"notice,omitempty"`
	// Apps is the applications installed, for the Apps module (1.109.0).
	Apps []string `json:"apps,omitempty"`
}

// Discover reads every subdirectory of root that contains a module.json.
//
// A broken module is reported, not fatal: one bad package must not stop the
// panel from booting, because the panel is how you would fix it.
func Discover(root string) ([]*Module, []error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, []error{err}
	}

	var (
		mods  []*Module
		probs []error
		seen  = map[string]bool{}
	)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		path := filepath.Join(dir, "module.json")

		body, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			probs = append(probs, fmt.Errorf("%s: %w", path, err))
			continue
		}

		var m Manifest
		dec := json.NewDecoder(strings.NewReader(string(body)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&m); err != nil {
			probs = append(probs, fmt.Errorf("%s: %w", path, err))
			continue
		}
		if err := m.Validate(e.Name()); err != nil {
			probs = append(probs, fmt.Errorf("%s: %w", path, err))
			continue
		}
		if seen[m.ID] {
			probs = append(probs, fmt.Errorf("%s: duplicate module id %q", path, m.ID))
			continue
		}
		seen[m.ID] = true

		/* Until the broker has answered, as its manifest has it: a module
		 * that is off unless switched on is off (1.116.1) -- not a menu of
		 * every module, none of them loading, while the broker is slow or
		 * down (the operator's upgraded Pi). */
		mod := &Module{Manifest: m, Dir: dir, Enabled: !m.DefaultOff}
		if m.Group {
			// Nothing of its own to be running: it is as available as its
			// parts, which have rows (and problems) of their own.
			mod.Available = true
		} else if st, err := os.Stat(m.Socket); err != nil {
			mod.Problem = "module daemon is not running"
		} else if st.Mode()&os.ModeSocket == 0 {
			mod.Problem = "socket path is not a socket"
		} else {
			mod.Available = true
		}
		mods = append(mods, mod)
	}

	/* References between modules (1.96.0): a part of a group that is not
	 * installed, or a requirement that is not, leaves the module out --
	 * a Router that could not switch its DNS, or a Router without the
	 * Firewall it needs, is not a module anybody should be offered. */
	byID := map[string]*Module{}
	for _, m := range mods {
		byID[m.ID] = m
	}
	for changed := true; changed; {
		changed = false
		kept := mods[:0]
		for _, m := range mods {
			bad := ""
			if m.PartOf != "" {
				if g, ok := byID[m.PartOf]; !ok || !g.Group {
					bad = fmt.Sprintf("part_of %q is not an installed group", m.PartOf)
				}
			}
			for _, r := range m.Requires {
				if rm, ok := byID[r]; !ok {
					bad = fmt.Sprintf("requires %q, which is not installed", r)
				} else if rm.PartOf != "" {
					bad = fmt.Sprintf("requires %q, which is part of %s; require that instead", r, rm.PartOf)
				}
			}
			if bad == "" && requiresCycle(byID, m.ID, m.ID, 0) {
				bad = "its requirements lead back to it"
			}
			if bad != "" {
				probs = append(probs, fmt.Errorf("%s: %s", filepath.Join(m.Dir, "module.json"), bad))
				delete(byID, m.ID)
				changed = true
				continue
			}
			kept = append(kept, m)
		}
		mods = kept
	}

	sort.Slice(mods, func(i, j int) bool {
		if mods[i].Nav.Order != mods[j].Nav.Order {
			return mods[i].Nav.Order < mods[j].Nav.Order
		}
		return mods[i].ID < mods[j].ID
	})
	return mods, probs
}

// requiresCycle says whether id's requirements lead back to target.
func requiresCycle(byID map[string]*Module, id, target string, depth int) bool {
	if depth > len(byID) {
		return true
	}
	m, ok := byID[id]
	if !ok {
		return false
	}
	for _, r := range m.Requires {
		if r == target || requiresCycle(byID, r, target, depth+1) {
			return true
		}
	}
	return false
}
