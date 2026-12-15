package modreg

import (
	"encoding/json"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"panel/internal/events"
)

/* The manifests that ship, read the way Discover reads them.
 *
 * Nothing read the shipped manifests (etc/module-*.json) in a test before 1.92.0, so a field
 * the struct did not know -- DisallowUnknownFields refuses the whole
 * module -- would have been found by a machine whose VPN page vanished.
 * And the property step 1 of design/appliances.md depends on: the VPN is
 * optional, and the router's modules are base until step 3 makes a Router
 * module of them.
 */
func TestTheShippedManifestsLoad(t *testing.T) {
	src, err := filepath.Glob("../../etc/module-*.json")
	if err != nil || len(src) == 0 {
		t.Fatalf("no manifests found (%v)", err)
	}
	root := t.TempDir()
	for _, p := range src {
		id := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "module-"), ".json")
		body, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Join(root, id), 0o755)
		os.WriteFile(filepath.Join(root, id, "module.json"), body, 0o644)
	}
	mods, probs := Discover(root)
	for _, p := range probs {
		t.Errorf("rejected: %v", p)
	}
	if len(mods) != len(src) {
		t.Fatalf("loaded %d of %d manifests", len(mods), len(src))
	}
	// Apps is called Self-hosted (1.143.0, decision 210); its id stays apps.
	for _, m := range mods {
		if m.ID == "apps" && m.Name != "Self-hosted" {
			t.Errorf("the apps module is called %q", m.Name)
		}
	}
	/* Step 3 (1.96.0): Firewall, Router and the VPN are optional; DNS
	 * and DHCP are parts of Router, not rows of their own. */
	optional, parts := []string{}, []string{}
	for _, m := range mods {
		switch {
		case m.PartOf != "":
			parts = append(parts, m.ID+"<"+m.PartOf)
		case !m.Base:
			optional = append(optional, m.ID)
		}
	}
	sort.Strings(optional)
	sort.Strings(parts)
	// Containers (1.107.0), Media (1.108.0, now Apps), NAS (1.115.0), Wi-Fi (1.145.0) and Access points (1.194.0) are optional too.
	if strings.Join(optional, ",") != "ap,apps,containers,fw,nas,router,vpn,wifi" || strings.Join(parts, ",") != "dhcp<router,dns<router" {
		t.Errorf("optional modules are %v, parts %v", optional, parts)
	}
	/* Before the broker has said (1.116.1): a module that is off unless
	 * switched on is off, the others on -- not every module on, as an
	 * upgraded Pi showed while its broker was slow to answer. */
	for _, m := range mods {
		if m.Enabled == m.DefaultOff {
			t.Errorf("%s is enabled=%v before the broker has said, with default_off=%v", m.ID, m.Enabled, m.DefaultOff)
		}
	}
	for _, m := range mods {
		if m.ID == "router" && (!m.Group || strings.Join(m.Requires, ",") != "fw" ||
			strings.Join(m.Packages, ",") != "dnsmasq,unbound,dns-root-data") { // unbound since 1.201.0, decision 406; its root key since 1.201.3
			t.Errorf("router: group=%v requires=%v packages=%v", m.Group, m.Requires, m.Packages)
		}
	}
	for _, m := range mods {
		if m.ID == "vpn" && strings.Join(m.Packages, ",") != "wireguard-tools" {
			t.Errorf("vpn declares packages %v, want wireguard-tools", m.Packages)
		}
	}
	/* Each daemon in an account of its own, with only the capability it
	 * uses (1.147.0, decision 226): the network module nft's, the DNS
	 * module the one that signals dnsmasq, and dnsmasq's log to read. */
	for _, m := range mods {
		if m.Group {
			continue
		}
		if m.RunAs != "_panel-"+m.ID {
			t.Errorf("%s runs as %q", m.ID, m.RunAs)
		}
		caps := strings.Join(m.Capabilities, ",")
		// net_raw since 1.156.0: the DNS answers that name connections (decision 265).
		want := map[string]string{"net": "net_admin,net_raw", "dns": "kill"}[m.ID]
		if caps != want {
			t.Errorf("%s is handed %q, want %q", m.ID, caps, want)
		}
		reads := strings.Join(m.Reads, ",")
		if want := map[string]string{"dns": "/var/log/dnsmasq.log,/var/log/unbound/panel-queries.log"}[m.ID]; reads != want {
			t.Errorf("%s reads %q, want %q", m.ID, reads, want)
		}
	}
}

// What a module is handed, and what it is let read, are checked (1.147.0).
func TestCapabilitiesAndReadsAreChecked(t *testing.T) {
	base := Manifest{ID: "net", Name: "Network", APIVersion: APIVersion, Socket: "/run/x.sock"}
	for caps, ok := range map[string]bool{"net_admin": true, "kill": true, "net_admin,kill": true, "net_raw": true,
		"sys_admin": false, "dac_override": false, "": false, "NET_ADMIN": false} {
		m := base
		m.Capabilities = strings.Split(caps, ",")
		if err := m.Validate("net"); (err == nil) != ok {
			t.Errorf("capabilities %q: %v", caps, err)
		}
	}
	for path, ok := range map[string]bool{"/var/log/dnsmasq.log": true, "/var/log/x/y.log": true,
		"/etc/shadow": false, "var/log/a": false, "/var/log/../../etc/shadow": false, "/var/logx": false} {
		m := base
		m.Reads = []string{path}
		if err := m.Validate("net"); (err == nil) != ok {
			t.Errorf("reads %q: %v", path, err)
		}
	}
	g := Manifest{ID: "router", Name: "Router", APIVersion: APIVersion, Group: true, Capabilities: []string{"kill"}}
	if err := g.Validate("router"); err == nil {
		t.Error("a group was handed a capability")
	}
}

func TestManifestPackagesAreValidated(t *testing.T) {
	base := Manifest{ID: "vpn", Name: "VPN", APIVersion: APIVersion, Socket: "/run/x.sock"}
	for _, bad := range []string{"", "Wireguard", "wg tools", "-x", "a;rm"} {
		m := base
		m.Packages = []string{bad}
		if err := m.Validate("vpn"); err == nil {
			t.Errorf("package %q was accepted", bad)
		}
	}
	m := base
	m.Packages = []string{"wireguard-tools", "libc6", "g++"}
	if err := m.Validate("vpn"); err != nil {
		t.Errorf("good package names refused: %v", err)
	}
	m.Base = true
	if err := m.Validate("vpn"); err == nil {
		t.Error("a base module declaring packages was accepted")
	}
}

// Every port a module declares says who may reach it (1.95.0).
func TestAServiceMustSayWhoMayReachIt(t *testing.T) {
	base := Manifest{ID: "dns", Name: "DNS", APIVersion: APIVersion, Socket: "/run/x.sock"}
	for scope, ok := range map[string]bool{"local": true, "anywhere": true, "": false, "lan": false} {
		m := base
		m.Provides = []Service{{Name: "DNS", Proto: "udp", Port: "53", Scope: scope}}
		if err := m.Validate("dns"); (err == nil) != ok {
			t.Errorf("scope %q: %v", scope, err)
		}
	}
}

func TestTheShippedModulesNameTheirPorts(t *testing.T) {
	want := map[string]string{"dns": "DNS udp/53 local, DNS tcp/53 local", "dhcp": "DHCP udp/67 local"}
	for id, w := range want {
		b, err := os.ReadFile("../../etc/module-" + id + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var m Manifest
		json.Unmarshal(b, &m)
		var got []string
		for _, p := range m.Provides {
			got = append(got, p.Name+" "+p.Proto+"/"+p.Port+" "+p.Scope)
		}
		if strings.Join(got, ", ") != w {
			t.Errorf("%s provides %v", id, got)
		}
	}
}

/* Only the network module asks for a directory of its own (1.226.0): the
 * names behind addresses, kept for a day across a restart. */
func TestOnlyTheNetworkModuleKeepsAnything(t *testing.T) {
	src, _ := filepath.Glob("../../etc/module-*.json")
	var keep []string
	for _, f := range src {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var m Manifest
		json.Unmarshal(b, &m)
		if m.WantsState {
			keep = append(keep, m.ID)
		}
	}
	if strings.Join(keep, ",") != "net" {
		t.Errorf("modules with a directory of their own: %v", keep)
	}
}

func TestAGroupHasNothingOfItsOwn(t *testing.T) {
	group := Manifest{ID: "router", Name: "Router", APIVersion: APIVersion, Group: true}
	if err := group.Validate("router"); err != nil {
		t.Fatalf("a bare group: %v", err)
	}
	for name, bad := range map[string]func(*Manifest){
		"a socket": func(m *Manifest) { m.Socket = "/run/x.sock" },
		"a page":   func(m *Manifest) { m.UI = "index.js" },
		"verbs":    func(m *Manifest) { m.Verbs = []string{"router.x"} },
		"base":     func(m *Manifest) { m.Base = true },
		"a port":   func(m *Manifest) { m.Provides = []Service{{Name: "x", Proto: "tcp", Port: "1", Scope: "local"}} },
	} {
		m := group
		bad(&m)
		if m.Validate("router") == nil {
			t.Errorf("a group with %s was accepted", name)
		}
	}
	part := Manifest{ID: "dns", Name: "DNS", APIVersion: APIVersion, Socket: "/run/x.sock", PartOf: "router"}
	if err := part.Validate("dns"); err != nil {
		t.Errorf("a part: %v", err)
	}
	part.Base = true
	if part.Validate("dns") == nil {
		t.Error("a base part was accepted: the group decides whether it is on")
	}
}

// A part whose group is missing, or a module whose requirement is, is left
// out -- and so is whatever required it, in turn.
func TestReferencesBetweenModulesMustResolve(t *testing.T) {
	root := t.TempDir()
	write := func(id, body string) {
		os.MkdirAll(filepath.Join(root, id), 0o755)
		os.WriteFile(filepath.Join(root, id, "module.json"), []byte(body), 0o644)
	}
	write("dns", `{"id":"dns","name":"DNS","api_version":1,"socket":"/run/d.sock","part_of":"router","ui":"","nav":{},"permissions":[],"channels":[],"verbs":[]}`)
	write("vpn", `{"id":"vpn","name":"VPN","api_version":1,"socket":"/run/v.sock","requires":["fw"],"ui":"","nav":{},"permissions":[],"channels":[],"verbs":[]}`)
	write("extra", `{"id":"extra","name":"X","api_version":1,"socket":"/run/e.sock","requires":["vpn"],"ui":"","nav":{},"permissions":[],"channels":[],"verbs":[]}`)
	mods, probs := Discover(root)
	if len(mods) != 0 || len(probs) != 3 {
		t.Errorf("kept %d, problems %v", len(mods), probs)
	}
	write("router", `{"id":"router","name":"Router","api_version":1,"group":true,"ui":"","nav":{},"permissions":[],"channels":[],"verbs":[]}`)
	write("fw", `{"id":"fw","name":"FW","api_version":1,"socket":"/run/f.sock","ui":"","nav":{},"permissions":[],"channels":[],"verbs":[]}`)
	if mods, probs := Discover(root); len(mods) != 5 || len(probs) != 0 {
		t.Errorf("with the references there: kept %d, problems %v", len(mods), probs)
	}
}

// A group is running when its parts are: it has no socket to dial (1.96.0).
func TestAGroupIsUpWhenItsPartsAre(t *testing.T) {
	root := t.TempDir()
	sock := filepath.Join(root, "dns.sock")
	os.MkdirAll(filepath.Join(root, "router"), 0o755)
	os.WriteFile(filepath.Join(root, "router", "module.json"),
		[]byte(`{"id":"router","name":"Router","api_version":1,"group":true,"ui":"","nav":{},"permissions":[],"channels":[],"verbs":[]}`), 0o644)
	os.MkdirAll(filepath.Join(root, "dns"), 0o755)
	os.WriteFile(filepath.Join(root, "dns", "module.json"),
		[]byte(`{"id":"dns","name":"DNS","api_version":1,"socket":"`+sock+`","part_of":"router","ui":"","nav":{},"permissions":[],"channels":[],"verbs":[]}`), 0o644)
	r := New(events.NewHub(), log.New(io.Discard, "", 0))
	if probs := r.Load(root); len(probs) > 0 {
		t.Fatal(probs)
	}
	r.Recheck()
	if g, _ := r.Get("router"); !g.Available {
		t.Error("a group reads as not running")
	}
	if r.RecheckOne("router") {
		t.Error("the group is up with its part down")
	}
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if !r.RecheckOne("router") {
		t.Error("the group is down with its part up")
	}
}

// Review L3/L4 (1.96.0): a requirement cycle, or a requirement on a part,
// leaves the modules out; a port's name is short and one line.
func TestRequirementsAndPortNamesAreChecked(t *testing.T) {
	root := t.TempDir()
	write := func(id, body string) {
		os.MkdirAll(filepath.Join(root, id), 0o755)
		os.WriteFile(filepath.Join(root, id, "module.json"), []byte(body), 0o644)
	}
	write("a", `{"id":"a","name":"A","api_version":1,"socket":"/run/a.sock","requires":["b"],"ui":"","nav":{},"permissions":[],"channels":[],"verbs":[]}`)
	write("b", `{"id":"b","name":"B","api_version":1,"socket":"/run/b.sock","requires":["a"],"ui":"","nav":{},"permissions":[],"channels":[],"verbs":[]}`)
	write("router", `{"id":"router","name":"Router","api_version":1,"group":true,"ui":"","nav":{},"permissions":[],"channels":[],"verbs":[]}`)
	write("dns", `{"id":"dns","name":"DNS","api_version":1,"socket":"/run/d.sock","part_of":"router","ui":"","nav":{},"permissions":[],"channels":[],"verbs":[]}`)
	write("c", `{"id":"c","name":"C","api_version":1,"socket":"/run/c.sock","requires":["dns"],"ui":"","nav":{},"permissions":[],"channels":[],"verbs":[]}`)
	mods, _ := Discover(root)
	var ids []string
	for _, m := range mods {
		ids = append(ids, m.ID)
	}
	sort.Strings(ids)
	if strings.Join(ids, ",") != "dns,router" {
		t.Errorf("kept %v", ids)
	}
	m := Manifest{ID: "x", Name: "X", APIVersion: APIVersion, Socket: "/run/x.sock"}
	for _, name := range []string{"", "two\nlines", strings.Repeat("n", 41)} {
		m.Provides = []Service{{Name: name, Proto: "tcp", Port: "1", Scope: "anywhere"}}
		if m.Validate("x") == nil {
			t.Errorf("port name %q was accepted", name)
		}
	}
}

/* Hidden (1.112.0, decision 80): switched by what requires it, so never
 * base, a group or a part; and its missing packages are shown, and so
 * installed, as the requiring module's. */
func TestAHiddenModulesPackagesAreTheRequiringModules(t *testing.T) {
	h := Manifest{ID: "containers", Name: "Containers", APIVersion: APIVersion, Socket: "/run/x.sock", Hidden: true}
	if err := h.Validate("containers"); err != nil {
		t.Fatalf("a hidden module: %v", err)
	}
	for name, bad := range map[string]func(*Manifest){
		"base":    func(m *Manifest) { m.Base = true },
		"a part":  func(m *Manifest) { m.PartOf = "router" },
		"a group": func(m *Manifest) { m.Group = true; m.Socket = "" },
	} {
		m := h
		bad(&m)
		if m.Validate("containers") == nil {
			t.Errorf("a hidden module that is %s was accepted", name)
		}
	}
	r := New(events.NewHub(), log.New(io.Discard, "", 0))
	r.mods = map[string]*Module{
		"containers": {Manifest: Manifest{ID: "containers", Hidden: true}},
		"apps":       {Manifest: Manifest{ID: "apps", Requires: []string{"containers"}}},
		"router":     {Manifest: Manifest{ID: "router", Requires: []string{"fw"}}},
		"fw":         {Manifest: Manifest{ID: "fw"}},
	}
	var states []State
	for _, s := range []struct {
		id, pkg string
		size    int64
	}{{"containers", "podman", 30}, {"apps", "", 0}, {"router", "", 0}, {"fw", "nftables", 5}} {
		st := State{ID: s.id, Enabled: true}
		if s.pkg != "" {
			st.Packages = append(st.Packages, struct {
				Name      string `json:"name"`
				Installed bool   `json:"installed"`
				Size      int64  `json:"size"`
			}{s.pkg, false, s.size})
		}
		states = append(states, st)
	}
	r.SetStates(states)
	r.SetStates(states) // twice: nothing is counted again
	if a := r.mods["apps"]; strings.Join(a.Missing, ",") != "podman" || a.DownloadSize != 30 {
		t.Errorf("Apps: missing %v, %d bytes", a.Missing, a.DownloadSize)
	}
	if rt := r.mods["router"]; len(rt.Missing) != 0 {
		t.Errorf("a module shown on its own lent its packages: %v", rt.Missing)
	}
}

/* Search words (1.154.0, decision 262): a page's own, a few short ones.
 * And every shipped module with a page brings some, or the search finds
 * it by its name only. */
func TestSearchWordsAreChecked(t *testing.T) {
	ok := Manifest{ID: "fw", Name: "Firewall", APIVersion: APIVersion, Socket: "/run/x.sock",
		Nav: Nav{Find: []string{"Port forwards", "Rules"}}}
	if err := ok.Validate("fw"); err != nil {
		t.Fatalf("two short words refused: %v", err)
	}
	for name, find := range map[string][]string{
		"empty":    {""},
		"spaced":   {" Rules"},
		"too long": {strings.Repeat("a", 41)},
		"too many": strings.Split("a b c d e f g h i j k l m", " "),
	} {
		m := ok
		m.Nav.Find = find
		if err := m.Validate("fw"); err == nil {
			t.Errorf("%s: accepted %q", name, find)
		}
	}
	g := Manifest{ID: "router", Name: "Router", APIVersion: APIVersion, Group: true, Nav: Nav{Find: []string{"Routing"}}}
	if err := g.Validate("router"); err == nil {
		t.Error("a group, which has no page, brought search words")
	}
	h := Manifest{ID: "containers", Name: "Containers", APIVersion: APIVersion, Socket: "/run/x.sock",
		Hidden: true, Nav: Nav{Find: []string{"Images"}}}
	if err := h.Validate("containers"); err == nil {
		t.Error("a hidden module, which has no page, brought search words")
	}

	src, _ := filepath.Glob("../../etc/module-*.json")
	for _, p := range src {
		body, _ := os.ReadFile(p)
		var m Manifest
		if err := json.Unmarshal(body, &m); err != nil {
			t.Fatal(err)
		}
		if m.UI != "" && !m.Hidden && len(m.Nav.Find) == 0 {
			t.Errorf("%s has a page and no search words (nav.find)", filepath.Base(p))
		}
	}
}
