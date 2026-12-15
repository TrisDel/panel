package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/dnsmasqconf"
)

func dhcpRegistry(t *testing.T, lanIface string) (*Registry, DHCPConfig) {
	t.Helper()
	quietAtEnd(t) // 1.138.1: its windows stopped and its background work waited for at its end
	stubStartup(t, nil)
	dir := t.TempDir()
	cfg := DHCPConfig{BlocklistDir: filepath.Join(t.TempDir(), "blocklists"),
		ConfPath: filepath.Join(dir, "dnsmasq.conf"),
		StateDir: filepath.Join(dir, "state"),
		LanIface: lanIface,
		LanAddr:  "192.168.50.1",
		// Nothing is restarted in a test; /bin/true stands in for the
		// service command so the commit path can run end to end without
		// touching the machine.
		ServiceCmd: []string{"true"},
	}
	reg := NewRegistry()
	if err := RegisterDHCPVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	return reg, cfg
}

func TestDHCPVerbsAreRegistered(t *testing.T) {
	reg, _ := dhcpRegistry(t, "eth1")
	for _, name := range []string{
		"dns.conf.check", "dns.conf.commit", "dns.conf.confirm",
		"dns.conf.rollback", "dns.conf.pending",
		"dns.conf.render", "dns.conf.model", "dns.conf.default",
	} {
		if _, ok := reg.Lookup(name); !ok {
			t.Errorf("%s is not registered", name)
		}
	}
}

func TestAFreshApplianceGetsADnsmasqConfiguration(t *testing.T) {
	_, cfg := dhcpRegistry(t, "eth1")
	body, err := os.ReadFile(cfg.ConfPath)
	if err != nil {
		t.Fatalf("no configuration was written: %v", err)
	}
	if !strings.Contains(string(body), "interface=eth1") {
		t.Fatalf("the LAN interface is not served:\n%s", body)
	}
	/* no-resolv, which is the whole reason dnsmasqconf exists -- without
	 * it dnsmasq uses the configured servers *and* /etc/resolv.conf. */
	if !strings.Contains(string(body), "no-resolv") {
		t.Fatalf("the configuration inherits the uplink's resolvers:\n%s", body)
	}
}

func TestAHandWrittenConfigurationIsReplacedAndKept(t *testing.T) {
	/* REVERSED AT 1.91.3. This test used to assert the opposite -- that a
	 * hand-written config survives the broker starting -- and that rule is
	 * what left every Debian install running dnsmasq with no configuration
	 * at all (see ensureDnsmasqConf). The panel's word is final: the file is
	 * replaced, and the one that was there is kept beside it, once.
	 */
	sc := stubStartup(t, nil)
	dir := t.TempDir()
	confPath := filepath.Join(dir, "dnsmasq.conf")
	const mine = "# mine\nport=0\ninterface=eth9\n"
	if err := os.WriteFile(confPath, []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry()
	if err := RegisterDHCPVerbs(reg, DHCPConfig{BlocklistDir: filepath.Join(t.TempDir(), "blocklists"),
		ConfPath: confPath, StateDir: filepath.Join(dir, "state"),
		LanIface: "eth1", LanAddr: "192.168.50.1", ServiceCmd: []string{"restart-dnsmasq"},
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(confPath)
	if !strings.Contains(string(got), panelRenderMark) || !strings.Contains(string(got), "interface=eth1") {
		t.Fatalf("the hand-written configuration was not replaced:\n%s", got)
	}
	kept, err := os.ReadFile(confPath + ".before-panel")
	if err != nil || string(kept) != mine {
		t.Fatalf("the previous configuration was not kept as it was: %v\n%s", err, kept)
	}
	if sc.restarts() != 1 {
		t.Fatalf("dnsmasq was restarted %d times, want once: %v", sc.restarts(), sc.cmds)
	}
}

func TestNothingIsWrittenWithoutALanInterface(t *testing.T) {
	/* The default would otherwise serve DHCP on whichever interface
	 * dnsmasq picks, which on an appliance means the uplink -- a DHCP
	 * server handing addresses to the internet. Same reasoning as the
	 * firewall's DHCP rules at 1.2.2.
	 */
	dir := t.TempDir()
	confPath := filepath.Join(dir, "dnsmasq.conf")
	reg := NewRegistry()
	if err := RegisterDHCPVerbs(reg, DHCPConfig{BlocklistDir: filepath.Join(t.TempDir(), "blocklists"),
		ConfPath: confPath, StateDir: filepath.Join(dir, "state"),
		LanIface: "", ServiceCmd: []string{"true"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(confPath); !os.IsNotExist(err) {
		t.Fatal("a configuration was written with no LAN interface to serve")
	}
}

func runDHCP(t *testing.T, reg *Registry, name string, args any) map[string]any {
	t.Helper()
	v, ok := reg.Lookup(name)
	if !ok {
		t.Fatalf("%s is not registered", name)
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	got, err := v.Run(context.Background(), proto.Request{Verb: name, Args: raw})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	m, _ := got.(map[string]any)
	return m
}

func TestRenderProducesAConfigurationDnsmasqAccepts(t *testing.T) {
	if _, err := exec.LookPath("dnsmasq"); err != nil {
		t.Skip("dnsmasq not on PATH")
	}
	reg, _ := dhcpRegistry(t, "eth1")
	def := runDHCP(t, reg, "dns.conf.default", map[string]any{})
	got := runDHCP(t, reg, "dns.conf.render", def["model"])
	if got["ok"] != true {
		t.Fatalf("the default model did not render: %v", got["problems"])
	}

	path := filepath.Join(t.TempDir(), "candidate.conf")
	if err := os.WriteFile(path, []byte(got["body"].(string)), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("dnsmasq", "--test", "-C", path).CombinedOutput(); err != nil {
		t.Fatalf("dnsmasq rejected what render produced:\n%s", out)
	}
}

func TestRenderReportsProblemsRatherThanFailing(t *testing.T) {
	// A half-filled form is an ordinary state; an error would make the
	// page treat "not finished" and "the broker is broken" alike.
	reg, _ := dhcpRegistry(t, "eth1")
	got := runDHCP(t, reg, "dns.conf.render", dnsmasqconf.Config{
		Interface: "eth1", DHCPFrom: "not-an-address",
	})
	if got["ok"] != false {
		t.Fatal("an invalid model was rendered anyway")
	}
	if len(got["problems"].([]string)) == 0 {
		t.Fatal("refused without saying why")
	}
}

func TestTheStoredModelComesBack(t *testing.T) {
	// What a page edits. Written by ensureDnsmasqConf on a fresh machine.
	reg, _ := dhcpRegistry(t, "eth1")
	got := runDHCP(t, reg, "dns.conf.model", map[string]any{})
	raw, _ := json.Marshal(got["model"])
	var c dnsmasqconf.Config
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if c.Interface != "eth1" || c.DHCPFrom == "" {
		t.Fatalf("the stored model is not the default: %+v", c)
	}
}

func TestCheckRefusesAConfigurationDnsmasqWouldNot(t *testing.T) {
	/* The check that makes commit-confirm possible for this daemon. A
	 * configuration dnsmasq cannot parse must be caught before anything
	 * is installed -- installing it means a restart, and a restart into a
	 * broken config is a LAN with no DHCP.
	 */
	if _, err := exec.LookPath("dnsmasq"); err != nil {
		t.Skip("dnsmasq not on PATH")
	}
	reg, _ := dhcpRegistry(t, "eth1")
	got := runDHCP(t, reg, "dns.conf.check", map[string]string{
		"body": "this-is-not-a-dnsmasq-directive\n",
	})
	if got["ok"] != false {
		t.Fatal("nonsense passed the check")
	}
	if out, _ := got["output"].(string); out == "" {
		t.Error("refused without dnsmasq's own message, which is the useful part")
	}
}

func TestCheckAcceptsTheDefault(t *testing.T) {
	if _, err := exec.LookPath("dnsmasq"); err != nil {
		t.Skip("dnsmasq not on PATH")
	}
	reg, _ := dhcpRegistry(t, "eth1")
	def := runDHCP(t, reg, "dns.conf.default", map[string]any{})
	rendered := runDHCP(t, reg, "dns.conf.render", def["model"])
	got := runDHCP(t, reg, "dns.conf.check", map[string]any{
		"body": rendered["body"].(string), "model": def["model"],
	})
	if got["ok"] != true {
		t.Fatalf("the default configuration failed its own check: %v", got["output"])
	}
}

func TestNothingIsPendingBeforeACommit(t *testing.T) {
	reg, _ := dhcpRegistry(t, "eth1")
	got := runDHCP(t, reg, "dns.conf.pending", map[string]any{})
	p, ok := got["pending"].(*PendingInfo)
	if !ok || p != nil {
		t.Fatalf("nothing has been committed: %#v", got["pending"])
	}
}

func TestAStoredModelWithNoPoolIsCompleted(t *testing.T) {
	/* The state a real machine was found in.
	 *
	 * At 1.12.0 the appliance already had a hand-written dnsmasq.conf, so
	 * the defaults were recorded as a stand-in -- and lan_addr did not
	 * exist yet, so Default() had nothing to derive a pool from and stored
	 * one with dhcp_from and dhcp_to empty. The DHCP page then showed
	 * "0 of 0 in the pool" for ever, because nothing ever looked at the
	 * model again.
	 */
	dir := t.TempDir()
	confPath := filepath.Join(dir, "dnsmasq.conf")
	stateDir := filepath.Join(dir, "state")
	if err := os.WriteFile(confPath, []byte("# hand-written\ninterface=lo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A model exactly as the stand-in wrote it: everything but the pool.
	broken := `{"version":1,"interface":"lo","dhcp_from":"","dhcp_to":"","lease_hours":12}`
	if err := os.WriteFile(filepath.Join(stateDir, "model.json"), []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}

	stubStartup(t, nil)
	reg := NewRegistry()
	if err := RegisterDHCPVerbs(reg, DHCPConfig{BlocklistDir: filepath.Join(t.TempDir(), "blocklists"),
		ConfPath: confPath, StateDir: stateDir,
		// lo, so addrOfInterface finds 127.0.0.1 on any machine.
		LanIface: "lo", ServiceCmd: []string{"true"},
	}); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(filepath.Join(stateDir, "model.json"))
	if err != nil {
		t.Fatal(err)
	}
	var c dnsmasqconf.Config
	if err := json.Unmarshal(got, &c); err != nil {
		t.Fatal(err)
	}
	if c.DHCPFrom == "" || c.DHCPTo == "" {
		t.Fatalf("the pool was not completed: %+v", c)
	}
	// And since 1.91.3 the file follows the completed model -- it is not
	// left saying something the page does not.
	body, _ := os.ReadFile(confPath)
	if !strings.Contains(string(body), "dhcp-range="+c.DHCPFrom) {
		t.Fatalf("the configuration was not rewritten from the completed model:\n%s", body)
	}
}

func TestACompleteModelIsLeftAlone(t *testing.T) {
	// The repair must not fire on a model somebody has edited: rewriting
	// a working configuration from the defaults would undo their work.
	dir := t.TempDir()
	confPath := filepath.Join(dir, "dnsmasq.conf")
	stateDir := filepath.Join(dir, "state")
	os.WriteFile(confPath, []byte("interface=lo\n"), 0o644)
	os.MkdirAll(stateDir, 0o700)
	mine := `{"version":1,"interface":"lo","dhcp_from":"10.9.9.10",` +
		`"dhcp_to":"10.9.9.20","lease_hours":3}`
	os.WriteFile(filepath.Join(stateDir, "model.json"), []byte(mine), 0o600)

	reg := NewRegistry()
	if err := RegisterDHCPVerbs(reg, DHCPConfig{BlocklistDir: filepath.Join(t.TempDir(), "blocklists"),
		ConfPath: confPath, StateDir: stateDir,
		LanIface: "lo", ServiceCmd: []string{"true"},
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(stateDir, "model.json"))
	var c dnsmasqconf.Config
	json.Unmarshal(got, &c)
	if c.DHCPFrom != "10.9.9.10" || c.LeaseHours != 3 {
		t.Fatalf("somebody's own settings were overwritten: %+v", c)
	}
}

func TestAModelMissingTheBlocklistDirectoryIsCompleted(t *testing.T) {
	/* The state a real machine was in.
	 *
	 * blocklist_dir arrived at 1.20.0 and a model written before it stayed
	 * without one -- so the rendered config had no conf-dir line, dnsmasq
	 * never read the lists, and 2.4MB of fetched names blocked nothing
	 * while the page reported them as loaded.
	 *
	 * The 1.13.1 repair did not catch it because it named the pool
	 * specifically. This is the same fault one field later, which is why
	 * the check now covers every field the panel always sets.
	 */
	dir := t.TempDir()
	confPath := filepath.Join(dir, "dnsmasq.conf")
	stateDir := filepath.Join(dir, "state")
	os.WriteFile(confPath, []byte("# existing\ninterface=lo\n"), 0o644)
	os.MkdirAll(stateDir, 0o700)
	// Everything the older model had, and nothing it did not.
	old := `{"version":1,"interface":"lo","dhcp_from":"10.0.0.100",` +
		`"dhcp_to":"10.0.0.200","lease_hours":12}`
	os.WriteFile(filepath.Join(stateDir, "model.json"), []byte(old), 0o600)

	reg := NewRegistry()
	// The directory in the test's tree (1.145.7): the default is made, and was /var/db/panel/blocklists.
	blocklists := filepath.Join(dir, "blocklists")
	if err := RegisterDHCPVerbs(reg, DHCPConfig{
		ConfPath: confPath, StateDir: stateDir, BlocklistDir: blocklists,
		LanIface: "lo", ServiceCmd: []string{"true"},
	}); err != nil {
		t.Fatal(err)
	}

	got, _ := os.ReadFile(filepath.Join(stateDir, "model.json"))
	var c dnsmasqconf.Config
	json.Unmarshal(got, &c)
	if c.BlocklistDir != blocklists {
		t.Fatal("the blocklist directory was not filled in, so nothing would be blocked")
	}
	// The pool it already had must survive the repair.
	if c.DHCPFrom != "10.0.0.100" {
		t.Fatalf("the existing pool was replaced: %q", c.DHCPFrom)
	}
}

func TestACompleteModelIsStillLeftAlone(t *testing.T) {
	// The repair must not fire on a model that has everything, or it
	// would rewrite somebody's settings on every start.
	dir := t.TempDir()
	confPath := filepath.Join(dir, "dnsmasq.conf")
	stateDir := filepath.Join(dir, "state")
	os.WriteFile(confPath, []byte("interface=lo\n"), 0o644)
	os.MkdirAll(stateDir, 0o700)
	mine := `{"version":1,"interface":"lo","dhcp_from":"10.9.9.10",` +
		`"dhcp_to":"10.9.9.20","lease_hours":3,"blocklist_dir":"/tmp/mine"}`
	os.WriteFile(filepath.Join(stateDir, "model.json"), []byte(mine), 0o600)

	reg := NewRegistry()
	blocklists := filepath.Join(t.TempDir(), "blocklists")
	RegisterDHCPVerbs(reg, DHCPConfig{BlocklistDir: blocklists,
		ConfPath: confPath, StateDir: stateDir,
		LanIface: "lo", ServiceCmd: []string{"true"},
	})
	got, _ := os.ReadFile(filepath.Join(stateDir, "model.json"))
	var c dnsmasqconf.Config
	json.Unmarshal(got, &c)
	/* The settings survive. blocklist_dir is no longer one of them
	 * (1.92.1): the broker puts panel.conf's in, because a model naming
	 * another directory had dnsmasq reading lists the blocklist verbs
	 * never wrote to -- and was a way to name any directory as conf-dir.
	 * No page ever set it. */
	if c.LeaseHours != 3 || c.DHCPFrom != "10.9.9.10" || c.DHCPTo != "10.9.9.20" {
		t.Fatalf("a complete model's settings were overwritten: %+v", c)
	}
	if c.BlocklistDir != blocklists {
		t.Fatalf("the blocklist directory is the model's (%q), not the broker's", c.BlocklistDir)
	}
	// And the file dnsmasq reads them from (1.126.0), put in by the broker too.
	if c.BlocklistFile != dnsmasqconf.Default("", "").BlocklistFile {
		t.Fatalf("the blocked names' file is %q, not the broker's", c.BlocklistFile)
	}
}

/* The repair list has now forgotten three fields in a row.
 *
 * The pool was the gap it was written for at 1.13.1. blocklist_dir arrived at
 * 1.20.0 and a model written before it stayed without one for ever -- 2.4MB of
 * lists fetched on a real machine and never read, with nothing saying so.
 * log_facility was the third, found at 1.56.5: the DNS page reporting that the
 * resolver's figures could not be read, about a file the panel wrote itself.
 *
 * Each time the fix named the field and so did not generalise.
 *
 * Deriving the list automatically is NOT safe here and that is the point of
 * this being a test rather than a clever function. Some fields may legitimately
 * be empty -- upstreams cleared to use the uplink's resolvers, no static leases
 * -- and "repairing" those would overwrite a deliberate choice on every start.
 * Only a person can say which kind a new field is.
 *
 * So the test forces the decision instead: a field Default() sets must be
 * named in one of the two lists below. Adding a field to the config and not
 * classifying it fails here, with the question in front of whoever added it.
 */
func TestEveryDefaultedFieldIsClassified(t *testing.T) {
	// Fields the panel ALWAYS sets, and whose absence is therefore a model
	// that was never finished rather than a choice. ensureDnsmasqConf
	// repairs these.
	alwaysSet := map[string]bool{
		"DHCPFrom": true, "DHCPTo": true, "BlocklistDir": true, "BlocklistFile": true,
		"Interface": true, "LogFacility": true,
	}
	/* Fields that are NEVER repaired, each with the reason -- because the
	 * reason is the decision, and a bare list would just record that
	 * somebody once wrote a name down. */
	notRepaired := map[string]string{
		"Upstreams": "a deployment may clear these to use the uplink's " +
			"resolvers; Default()'s own comment says so",
		"LeaseHours":    "a number somebody chooses",
		"CacheSize":     "a number somebody chooses",
		"Domain":        "optional",
		"LocalOnly":     "optional",
		"Leases":        "static leases; an empty set is normal",
		"LogQueries":    "off is a valid and common choice",
		"Address":       "optional overrides",
		"NoResolv":      "follows from Upstreams",
		"ExpandHosts":   "optional",
		"DNSSEC":        "optional",
		"ListenAddress": "optional",
		"BogusPriv":     "optional",
		"DomainNeeded":  "optional",
		"StopDNSRebind": "optional",
		/* Router and DNSServer default to the appliance itself, and the
		 * renderer omits the directive when either is empty -- which is a
		 * WORKING configuration for a segment whose clients are meant to
		 * use something else as gateway or resolver. Repairing them would
		 * overrule that on every start. */
		"Router":    "clearing it is a working configuration, not a gap",
		"DNSServer": "clearing it is a working configuration, not a gap",
		/* Version is metadata rather than a setting. "Repairing" an old
		 * model by stamping the current version would relabel it as
		 * something it is not, which is a lie on disk of exactly the kind
		 * the commit path refuses to write. */
		"Version": "schema metadata; stamping it would misdescribe the model",
	}

	d := dnsmasqconf.Default("eth1", "192.168.50.1")
	v := reflect.ValueOf(*d)
	typ := v.Type()
	for i := 0; i < typ.NumField(); i++ {
		name := typ.Field(i).Name
		if v.Field(i).IsZero() {
			continue // Not defaulted; nothing to decide.
		}
		if alwaysSet[name] {
			continue
		}
		if _, ok := notRepaired[name]; ok {
			continue
		}
		t.Errorf("Default() sets %q and neither list in this test mentions "+
			"it. Decide: if the panel always sets it and an empty value is a "+
			"model that was never finished, add it to alwaysSet AND to the "+
			"missing-field checks in ensureDnsmasqConf. If somebody may "+
			"legitimately clear it, add it to notRepaired WITH THE "+
			"REASON and leave the repair alone.", name)
	}
}

func TestTheRepairNoticesAMissingLogFacility(t *testing.T) {
	/* The specific gap, kept as its own case so the list above cannot be
	 * satisfied by classification alone -- a field can be named in
	 * alwaysSet and still not be checked by ensureDnsmasqConf, which is
	 * exactly how blocklist_dir was missed after the pool was fixed. */
	c := dnsmasqconf.Default("eth1", "192.168.50.1")
	c.LogFacility = ""
	body, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(body, "log-facility") {
		t.Fatal("a model with no log facility still rendered the directive")
	}
	/* And with it set, it is rendered -- so the panel can read the
	 * statistics it reports on. */
	c.LogFacility = "/var/log/dnsmasq.log"
	body, err = c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "log-facility=/var/log/dnsmasq.log") {
		t.Fatal("the log facility was not rendered")
	}
}

func TestDriftIsJudgedOnDirectivesNotComments(t *testing.T) {
	/* The renderer stamps a generated-at header, so the same model
	 * rendered a second later differs in one line. Reporting that as drift
	 * would print the NOTE on every start on every machine, which is how a
	 * warning stops being read.
	 */
	c := dnsmasqconf.Default("eth1", "192.168.50.1")
	a, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	b, err := c.Render(time.Now().Add(72 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !sameIgnoringComments(a, b) {
		t.Fatal("the same model rendered at two times was called drift")
	}

	// A real difference is drift. This is the machine that was reported:
	// a file with no log-facility line against a model that has one.
	c2 := dnsmasqconf.Default("eth1", "192.168.50.1")
	c2.LogFacility = ""
	stale, err := c2.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if sameIgnoringComments(a, stale) {
		t.Fatal("a config missing log-facility compared equal to one with it")
	}
}

/* ---- 1.91.3: the file follows the model at every start ---------------- */

/* startupStub stands in for runStartupCmd: it records every command and
 * answers from `fail`, which maps a word of argv[0] ("restart-dnsmasq",
 * "dnsmasq") to the error that command should return. */
type startupStub struct {
	mu   sync.Mutex
	cmds []string
	fail map[string]error
}

func stubStartup(t *testing.T, fail map[string]error) *startupStub {
	t.Helper()
	sc := &startupStub{fail: fail}
	/* dnsmasq counts as running unless a test says otherwise, so the
	 * config tests see only the commands the config step runs. */
	prevRunning := dnsmasqRunning
	dnsmasqRunning = func() bool { return true }
	t.Cleanup(func() { dnsmasqRunning = prevRunning })
	prev := runStartupCmd
	runStartupCmd = func(argv []string) (string, error) {
		sc.mu.Lock()
		defer sc.mu.Unlock()
		sc.cmds = append(sc.cmds, strings.Join(argv, " "))
		if err := sc.fail[argv[0]]; err != nil {
			return "refused by the stub", err
		}
		return "", nil
	}
	t.Cleanup(func() { runStartupCmd = prev })
	return sc
}

func (sc *startupStub) restarts() int {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	n := 0
	for _, c := range sc.cmds {
		if strings.HasPrefix(c, "restart-dnsmasq") {
			n++
		}
	}
	return n
}

// What Debian's dnsmasq package installs as /etc/dnsmasq.conf: comments.
const debianStock = `# Configuration file for dnsmasq.
#
# Format is one option per line, legal options are the same
# as the long options legal on the command line. See
# "/usr/sbin/dnsmasq --help" or "man 8 dnsmasq" for details.

# Listen on this specific port instead of the standard DNS port
# (53). Setting this to zero completely disables DNS function,
# leaving only DHCP and/or TFTP.
#port=5353
#interface=
#dhcp-range=192.168.0.50,192.168.0.150,12h
`

func startDHCP(t *testing.T, confPath, stateDir string) {
	t.Helper()
	if err := RegisterDHCPVerbs(NewRegistry(), DHCPConfig{BlocklistDir: filepath.Join(t.TempDir(), "blocklists"),
		ConfPath: confPath, StateDir: stateDir,
		LanIface: "eth1", LanAddr: "192.168.50.1",
		ServiceCmd: []string{"restart-dnsmasq"},
	}); err != nil {
		t.Fatal(err)
	}
}

/* THE FAULT, as it was found on an installed Debian VM at 1.91.2: the
 * package's all-comment file present, no stored model. Before 1.91.3 the
 * panel recorded its defaults as a "stand-in" and left the file, so dnsmasq
 * ran with no configuration -- no DHCP, no upstreams, no log -- while the
 * DHCP page showed the panel's pool. */
func TestDebiansStockConfigurationIsReplacedAndDnsmasqRestarted(t *testing.T) {
	sc := stubStartup(t, nil)
	dir := t.TempDir()
	confPath := filepath.Join(dir, "dnsmasq.conf")
	os.WriteFile(confPath, []byte(debianStock), 0o644)

	startDHCP(t, confPath, filepath.Join(dir, "state"))

	body, _ := os.ReadFile(confPath)
	for _, want := range []string{
		"interface=eth1", "dhcp-range=192.168.50.100,192.168.50.200",
		"no-resolv", "server=1.1.1.1", "log-facility=/var/log/dnsmasq.log",
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("the running configuration lacks %q:\n%s", want, body)
		}
	}
	kept, _ := os.ReadFile(confPath + ".before-panel")
	if string(kept) != debianStock {
		t.Errorf("Debian's file was not kept as it was:\n%s", kept)
	}
	// Checked before it was installed, then restarted -- in that order.
	/* The candidate is in the state directory (1.106.0): in
	 * /etc/dnsmasq.d, one beside the live file would be read too. */
	candidate := filepath.Join(dir, "state", "candidate.conf")
	if len(sc.cmds) != 2 || !strings.Contains(sc.cmds[0], "--test -C "+candidate) ||
		sc.cmds[1] != "restart-dnsmasq" {
		t.Fatalf("want a --test of the candidate and then one restart, got %q", sc.cmds)
	}
	if _, err := os.Stat(candidate); !os.IsNotExist(err) {
		t.Error("the candidate was left behind")
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(confPath), "*.panel-new")); len(left) > 0 {
		t.Errorf("a candidate was left beside the live file: %v", left)
	}
}

/* Once the file matches, a start changes nothing and restarts nothing --
 * which is what makes doing this on every start acceptable at all. */
func TestAMatchingConfigurationIsNotRestarted(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "dnsmasq.conf")
	os.WriteFile(confPath, []byte(debianStock), 0o644)
	stubStartup(t, nil)
	startDHCP(t, confPath, filepath.Join(dir, "state"))
	first, _ := os.ReadFile(confPath)

	sc := stubStartup(t, nil)
	startDHCP(t, confPath, filepath.Join(dir, "state"))
	if len(sc.cmds) != 0 {
		t.Fatalf("a second start ran %q on a file that already matched", sc.cmds)
	}
	if again, _ := os.ReadFile(confPath); string(again) != string(first) {
		t.Fatal("a second start rewrote a file that already matched")
	}
}

/* The backup is the ORIGINAL. A second replacement -- somebody edits the
 * file by hand again -- must not overwrite it with the panel's own. */
func TestTheKeptCopyIsTheOriginalNotTheLastWrite(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "dnsmasq.conf")
	os.WriteFile(confPath, []byte(debianStock), 0o644)
	stubStartup(t, nil)
	startDHCP(t, confPath, filepath.Join(dir, "state"))

	os.WriteFile(confPath, []byte("# edited later\nport=0\n"), 0o644)
	stubStartup(t, nil)
	startDHCP(t, confPath, filepath.Join(dir, "state"))

	kept, _ := os.ReadFile(confPath + ".before-panel")
	if string(kept) != debianStock {
		t.Fatalf("the kept copy was replaced by a later file:\n%s", kept)
	}
}

/* A file an older panel rendered that has gone stale -- the 1.56.5 case,
 * no log-facility line -- is re-rendered, and no backup is made of the
 * panel's own file. */
func TestAStaleRenderingIsRewrittenWithoutABackup(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "dnsmasq.conf")
	stateDir := filepath.Join(dir, "state")
	old := dnsmasqconf.Default("eth1", "192.168.50.1")
	old.LogFacility = ""
	body, _ := old.Render(time.Now())
	os.WriteFile(confPath, []byte(body), 0o644)
	os.MkdirAll(stateDir, 0o700)
	m, _ := json.Marshal(dnsmasqconf.Default("eth1", "192.168.50.1"))
	os.WriteFile(filepath.Join(stateDir, "model.json"), m, 0o600)

	sc := stubStartup(t, nil)
	startDHCP(t, confPath, stateDir)

	got, _ := os.ReadFile(confPath)
	if !strings.Contains(string(got), "log-facility=") {
		t.Fatalf("the stale file was not re-rendered:\n%s", got)
	}
	if _, err := os.Stat(confPath + ".before-panel"); !os.IsNotExist(err) {
		t.Error("a copy was kept of a file the panel wrote itself")
	}
	if sc.restarts() != 1 {
		t.Fatalf("want one restart, got %q", sc.cmds)
	}
}

/* A candidate dnsmasq refuses is not installed, and nothing is restarted:
 * the file there is at least one dnsmasq was running. */
func TestACandidateDnsmasqRefusesIsNotInstalled(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "dnsmasq.conf")
	os.WriteFile(confPath, []byte(debianStock), 0o644)
	sc := stubStartup(t, map[string]error{"dnsmasq": errors.New("exit status 1")})

	startDHCP(t, confPath, filepath.Join(dir, "state"))

	if got, _ := os.ReadFile(confPath); string(got) != debianStock {
		t.Fatalf("a configuration dnsmasq refused was installed:\n%s", got)
	}
	if sc.restarts() != 0 {
		t.Fatalf("dnsmasq was restarted for a refused candidate: %q", sc.cmds)
	}
	if _, err := os.Stat(confPath + ".panel-new"); !os.IsNotExist(err) {
		t.Error("the refused candidate was left beside the live file")
	}
}

/* It passed --test and would not run. The previous file goes back and
 * dnsmasq is restarted on it, so the network keeps the DHCP it had. */
func TestAFailedRestartPutsThePreviousFileBack(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "dnsmasq.conf")
	os.WriteFile(confPath, []byte(debianStock), 0o644)
	sc := stubStartup(t, map[string]error{"restart-dnsmasq": errors.New("exit status 1")})

	startDHCP(t, confPath, filepath.Join(dir, "state"))

	if got, _ := os.ReadFile(confPath); string(got) != debianStock {
		t.Fatalf("the previous file was not put back after a failed restart:\n%s", got)
	}
	if sc.restarts() != 2 {
		t.Fatalf("want the failed restart and one on the old file, got %q", sc.cmds)
	}
}

/* A change awaiting confirmation is left alone. The model is written on
 * confirm, so during the window the file is newer than the model, and
 * re-rendering would quietly undo what is being tried. */
func TestNothingIsTouchedWhileAChangeAwaitsConfirmation(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "dnsmasq.conf")
	stateDir := filepath.Join(dir, "state")
	os.WriteFile(confPath, []byte("# being tried\nport=0\n"), 0o644)
	os.MkdirAll(stateDir, 0o700)
	/* A window still open. Until 1.92.6 this fixture had no deadline,
	 * which nothing read: the broker never looked at pending.json beyond
	 * its existence. It now settles one whose window has passed, which a
	 * zero deadline has. */
	open, _ := json.Marshal(map[string]any{"token": "x",
		"deadline": time.Now().Add(time.Hour), "snapshot": filepath.Join(stateDir, "none")})
	os.WriteFile(filepath.Join(stateDir, "pending.json"), open, 0o600)
	sc := stubStartup(t, nil)

	startDHCP(t, confPath, stateDir)

	if got, _ := os.ReadFile(confPath); string(got) != "# being tried\nport=0\n" {
		t.Fatalf("a change awaiting confirmation was overwritten:\n%s", got)
	}
	if len(sc.cmds) != 0 {
		t.Fatalf("commands ran during a confirmation window: %q", sc.cmds)
	}
}

/* And against the real binary: what replaces Debian's file is something
 * dnsmasq itself accepts. The stubs above cannot say that. */
func TestTheRealDnsmasqAcceptsWhatReplacesTheStockFile(t *testing.T) {
	if _, err := exec.LookPath("dnsmasq"); err != nil {
		t.Skip("dnsmasq is not installed here; the replacement was not checked by it")
	}
	dir := t.TempDir()
	confPath := filepath.Join(dir, "dnsmasq.conf")
	os.WriteFile(confPath, []byte(debianStock), 0o644)
	// The real runStartupCmd, so --test really runs; only the restart is
	// harmless.
	var logs strings.Builder
	if err := RegisterDHCPVerbs(NewRegistry(), DHCPConfig{BlocklistDir: filepath.Join(t.TempDir(), "blocklists"),
		ConfPath: confPath, StateDir: filepath.Join(dir, "state"),
		LanIface: "eth1", LanAddr: "192.168.50.1", ServiceCmd: []string{"true"},
		Logger: log.New(&logs, "", 0),
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(confPath)
	if !strings.Contains(string(got), panelRenderMark) {
		t.Fatalf("the real dnsmasq refused the replacement:\n%s", logs.String())
	}
}

/* ---- 1.91.4: a dnsmasq that is down at start is started --------------- */

/* The first installed appliance: the file matched, so the config step did
 * nothing -- and dnsmasq had failed at boot, so the LAN had no DHCP until
 * somebody pressed "start" on the DNS page. */
func TestADnsmasqThatIsDownAtStartIsStarted(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "dnsmasq.conf")
	os.WriteFile(confPath, []byte(debianStock), 0o644)
	stubStartup(t, nil)
	startDHCP(t, confPath, filepath.Join(dir, "state")) // file now matches

	sc := stubStartup(t, nil)
	up := false
	dnsmasqRunning = func() bool { return up }
	runStartupCmd = func(argv []string) (string, error) {
		sc.cmds = append(sc.cmds, strings.Join(argv, " "))
		up = true
		return "", nil
	}
	startDHCP(t, confPath, filepath.Join(dir, "state"))
	if len(sc.cmds) != 1 || sc.cmds[0] != "restart-dnsmasq" {
		t.Fatalf("a stopped dnsmasq was not started exactly once: %q", sc.cmds)
	}
}

/* A running dnsmasq is never restarted just because the broker started --
 * that would drop the cache and the DHCP socket on every panel restart. */
func TestARunningDnsmasqIsLeftAlone(t *testing.T) {
	dir := t.TempDir()
	confPath := filepath.Join(dir, "dnsmasq.conf")
	os.WriteFile(confPath, []byte(debianStock), 0o644)
	stubStartup(t, nil)
	startDHCP(t, confPath, filepath.Join(dir, "state"))

	sc := stubStartup(t, nil) // running, file matches
	startDHCP(t, confPath, filepath.Join(dir, "state"))
	if len(sc.cmds) != 0 {
		t.Fatalf("a running dnsmasq with a matching file was touched: %q", sc.cmds)
	}
}

/* THE LEASE SCRIPT IS THE BROKER'S, NEVER THE CALLER'S (1.91.8).
 *
 * dnsmasq executes dhcp-script, as root unless told otherwise. A model
 * that could name it would let anybody allowed to edit DHCP run a program
 * of their choice as root, so render overwrites both fields with the
 * broker's own values whatever it was sent. */
func TestACallerCannotChooseTheLeaseScript(t *testing.T) {
	stubStartup(t, nil)
	dir := t.TempDir()
	cfg := DHCPConfig{BlocklistDir: filepath.Join(t.TempDir(), "blocklists"),
		ConfPath: filepath.Join(dir, "dnsmasq.conf"), StateDir: filepath.Join(dir, "state"),
		LanIface: "eth1", LanAddr: "192.168.50.1", ServiceCmd: []string{"restart-dnsmasq"},
		DeviceScript: "/usr/local/sbin/panel-dhcp-device", DeviceScriptUser: "dnsmasq",
		SeenDir: filepath.Join(dir, "seen"),
	}
	reg := NewRegistry()
	if err := RegisterDHCPVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	m := dnsmasqconf.Default("eth1", "192.168.50.1")
	m.DeviceScript, m.DeviceScriptUser = "/tmp/evil", "root"
	got := runDHCP(t, reg, "dns.conf.render", m)
	body, _ := got["body"].(string)
	if strings.Contains(body, "/tmp/evil") || strings.Contains(body, "scriptuser=root") {
		t.Fatalf("the caller's script was rendered:\n%s", body)
	}
	if !strings.Contains(body, "dhcp-script=/usr/local/sbin/panel-dhcp-device\n") ||
		!strings.Contains(body, "dhcp-scriptuser=dnsmasq\n") {
		t.Fatalf("the broker's own script was not rendered:\n%s", body)
	}

	// And with no script installed, a caller cannot add one either.
	cfg.DeviceScript, cfg.DeviceScriptUser = "", ""
	cfg.ConfPath = filepath.Join(dir, "other.conf")
	reg = NewRegistry()
	if err := RegisterDHCPVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	got = runDHCP(t, reg, "dns.conf.render", m)
	if body, _ := got["body"].(string); strings.Contains(body, "dhcp-script") {
		t.Fatalf("a script was rendered on a machine without one:\n%s", body)
	}
}

/* An upgrade from 1.91.7 has a stored model without the script, and a
 * model somebody tampered with has another one: both are put right at
 * start, rendered into the running configuration, and the directory the
 * script writes to is made. */
func TestStartUpPutsTheBrokersScriptIntoTheConfiguration(t *testing.T) {
	sc := stubStartup(t, nil)
	dir := t.TempDir()
	confPath := filepath.Join(dir, "dnsmasq.conf")
	stateDir := filepath.Join(dir, "state")
	// A stored model with somebody else's script in it.
	os.MkdirAll(stateDir, 0o700)
	m := dnsmasqconf.Default("eth1", "192.168.50.1")
	m.DeviceScript = "/tmp/evil"
	b, _ := json.Marshal(m)
	// Where the commit manager keeps the model (CommitManager.ModelPath).
	os.WriteFile(filepath.Join(stateDir, "model.json"), b, 0o600)
	seen := filepath.Join(dir, "seen")
	cfg := DHCPConfig{BlocklistDir: filepath.Join(t.TempDir(), "blocklists"),
		ConfPath: confPath, StateDir: stateDir,
		LanIface: "eth1", LanAddr: "192.168.50.1", ServiceCmd: []string{"restart-dnsmasq"},
		DeviceScript: "/usr/local/sbin/panel-dhcp-device", SeenDir: seen,
	}
	if err := RegisterDHCPVerbs(NewRegistry(), cfg); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(confPath)
	if strings.Contains(string(body), "/tmp/evil") {
		t.Fatalf("a script from the stored model was rendered:\n%s", body)
	}
	if !strings.Contains(string(body), "dhcp-script=/usr/local/sbin/panel-dhcp-device\n") {
		t.Fatalf("the running configuration lacks the lease script:\n%s", body)
	}
	if fi, err := os.Stat(seen); err != nil || !fi.IsDir() {
		t.Fatalf("the directory the script writes to was not made: %v", err)
	}
	if sc.restarts() != 1 {
		t.Fatalf("dnsmasq was restarted %d times, want once", sc.restarts())
	}
}

func TestTheLeaseScriptIsFoundOnlyWhenInstalled(t *testing.T) {
	dir := t.TempDir()
	if s, _ := FindDeviceScript(dir); s != "" {
		t.Fatalf("found %q in an empty directory", s)
	}
	p := filepath.Join(dir, "panel-dhcp-device")
	os.WriteFile(p, []byte("#!/bin/sh\n"), 0o644)
	if s, _ := FindDeviceScript(dir); s != "" {
		t.Fatal("a file dnsmasq cannot execute was used")
	}
	os.Chmod(p, 0o755)
	s, account := FindDeviceScript(dir)
	if s != p {
		t.Fatalf("an installed script was not found: %q", s)
	}
	if _, err := user.Lookup("dnsmasq"); err != nil && account != "" {
		t.Fatalf("named the account %q, which does not exist", account)
	}
}

/* The machine's names (1.91.15): "panel" always, the hostname when it is a
 * usable label, and nothing a caller sends. */
func TestTheMachineAnswersToPanelAndItsHostname(t *testing.T) {
	for host, want := range map[string]string{
		"raspberrypi":      "panel,raspberrypi",
		"Star.example.lan": "panel,star",
		"panel":            "panel",
		"localhost":        "panel",
		"":                 "panel",
		"not_a_label!":     "panel",
	} {
		if got := strings.Join(MachineNames(host), ","); got != want {
			t.Errorf("MachineNames(%q) = %q, want %q", host, got, want)
		}
	}

	stubStartup(t, nil)
	dir := t.TempDir()
	reg := NewRegistry()
	if err := RegisterDHCPVerbs(reg, DHCPConfig{BlocklistDir: filepath.Join(t.TempDir(), "blocklists"),
		ConfPath: filepath.Join(dir, "dnsmasq.conf"), StateDir: filepath.Join(dir, "state"),
		LanIface: "eth1", LanAddr: "192.168.50.1", ServiceCmd: []string{"restart-dnsmasq"},
		SelfNames: MachineNames("raspberrypi"),
	}); err != nil {
		t.Fatal(err)
	}
	m := dnsmasqconf.Default("eth1", "192.168.50.1")
	m.SelfNames = []string{"evil"}
	body, _ := runDHCP(t, reg, "dns.conf.render", m)["body"].(string)
	if strings.Contains(body, "evil") || !strings.Contains(body, "interface-name=panel,eth1\n") ||
		!strings.Contains(body, "interface-name=raspberrypi,eth1\n") {
		t.Fatalf("the rendered names are not the machine's:\n%s", body)
	}
}

/* The panel's dnsmasq settings move to their own file once (1.106.0,
 * decision 58), and /etc/dnsmasq.conf is Debian's again: never the same
 * settings in both, which dnsmasq would read twice. */
func TestTheDnsmasqSettingsMoveOnceAndTheOldFileIsDebiansAgain(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "dnsmasq.conf")
	now := filepath.Join(dir, "dnsmasq.d", "panel.conf")
	lg := log.New(io.Discard, "", 0)
	ours := panelRenderMark + ", version 3\ninterface=eth1\ndhcp-range=192.168.50.100,192.168.50.200\n"
	debian := "# Configuration file for dnsmasq.\n#interface=\n"

	// A file the panel did not write is not touched.
	os.WriteFile(legacy, []byte(debian), 0o644)
	if got := MoveDnsmasqConf(legacy, now, lg); got != now {
		t.Errorf("answered %s", got)
	}
	if _, err := os.Stat(now); err == nil {
		t.Error("Debian's file was copied as the panel's")
	}

	// The panel's: moved, and Debian's copy put back.
	os.WriteFile(legacy, []byte(ours), 0o644)
	os.WriteFile(legacy+".before-panel", []byte(debian), 0o644)
	if got := MoveDnsmasqConf(legacy, now, lg); got != now {
		t.Errorf("answered %s", got)
	}
	if b, _ := os.ReadFile(now); string(b) != ours {
		t.Errorf("moved: %q", b)
	}
	if b, _ := os.ReadFile(legacy); string(b) != debian {
		t.Errorf("left: %q", b)
	}
	// Again: nothing to do.
	if got := MoveDnsmasqConf(legacy, now, lg); got != now {
		t.Errorf("second time answered %s", got)
	}

	// No copy of Debian's: a file of comments, with no directive in it.
	os.Remove(legacy + ".before-panel")
	os.Remove(now)
	os.WriteFile(legacy, []byte(ours), 0o644)
	MoveDnsmasqConf(legacy, now, lg)
	b, _ := os.ReadFile(legacy)
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if !strings.HasPrefix(line, "#") {
			t.Errorf("the old file still says %q", line)
		}
	}
}

/* In /etc/dnsmasq.d every file is configuration (1.106.0): a file of
 * somebody else's replaced there is kept in the state directory, not
 * beside it, where dnsmasq would read it as well. */
func TestAKeptCopyIsNotLeftWhereDnsmasqReadsIt(t *testing.T) {
	stubStartup(t, nil)
	dir := t.TempDir()
	confDir := filepath.Join(dir, "dnsmasq.d")
	os.MkdirAll(confDir, 0o755)
	confPath := filepath.Join(confDir, "panel.conf")
	os.WriteFile(confPath, []byte("# somebody's own\nport=0\n"), 0o644)
	startDHCP(t, confPath, filepath.Join(dir, "state"))
	entries, _ := os.ReadDir(confDir)
	if len(entries) != 1 || entries[0].Name() != "panel.conf" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("dnsmasq.d holds %v", names)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "state", "panel.conf.before-panel")); err != nil ||
		!strings.Contains(string(b), "somebody's own") {
		t.Errorf("the previous file was not kept: %v", err)
	}
}

/* Review, 1.106.0: a kept copy with settings in it is never put back, and
 * a file of somebody else's settings is not left to be read beside the
 * panel's -- a setting in both stops dnsmasq starting. */
func TestNoSettingsAreLeftWhereDnsmasqWouldReadThemTwice(t *testing.T) {
	lg := log.New(io.Discard, "", 0)
	ours := panelRenderMark + ", version 3\nlog-facility=/var/log/dnsmasq.log\n"
	hand := "# the operator's own, from before the panel\ninterface=eth1\nlog-facility=/var/log/x.log\n"
	settings := func(t *testing.T, path string) []string {
		t.Helper()
		b, _ := os.ReadFile(path)
		var out []string
		for _, l := range strings.Split(string(b), "\n") {
			if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
				out = append(out, l)
			}
		}
		return out
	}
	for _, c := range []struct {
		name          string
		legacy, kept  string
		nowExists     bool
		wantKeptAfter string
	}{
		{"the panel's, with a hand-written copy kept", ours, hand, false, hand},
		{"somebody's own, never replaced", hand, "", false, hand},
		{"the panel's, already moved once", ours, "", true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			legacy := filepath.Join(dir, "dnsmasq.conf")
			now := filepath.Join(dir, "dnsmasq.d", "panel.conf")
			os.WriteFile(legacy, []byte(c.legacy), 0o644)
			if c.kept != "" {
				os.WriteFile(legacy+".before-panel", []byte(c.kept), 0o644)
			}
			if c.nowExists {
				os.MkdirAll(filepath.Dir(now), 0o755)
				os.WriteFile(now, []byte(ours), 0o644)
			}
			if got := MoveDnsmasqConf(legacy, now, lg); got != now {
				t.Fatalf("answered %s", got)
			}
			if s := settings(t, legacy); len(s) > 0 {
				t.Errorf("%s still sets %v", legacy, s)
			}
			if b, _ := os.ReadFile(legacy + ".before-panel"); c.wantKeptAfter != "" && string(b) != c.wantKeptAfter {
				t.Errorf("the kept copy is %q", b)
			}
		})
	}
}

// Checked as the service reads it (review, 1.106.0): a setting repeated in
// another file of /etc/dnsmasq.d is caught, which --test -C cannot see.
func TestTheConfigurationIsCheckedAsTheServiceReadsIt(t *testing.T) {
	bin, err := exec.LookPath("dnsmasq")
	if err != nil {
		t.Skip("no dnsmasq here")
	}
	dir := filepath.Join(t.TempDir(), "dnsmasq.d")
	os.MkdirAll(dir, 0o755)
	conf := filepath.Join(dir, "panel.conf")
	os.WriteFile(conf, []byte("port=0\nlog-facility="+filepath.Join(dir, "..", "log")+"\n"), 0o644)
	cmd := serviceTestCmd(bin, conf)
	if out, err := exec.Command(cmd[0], cmd[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("alone: %v: %s", err, out)
	}
	os.WriteFile(filepath.Join(dir, "other.conf"), []byte("log-facility=/tmp/x\n"), 0o644)
	if out, err := exec.Command(cmd[0], cmd[1:]...).CombinedOutput(); err == nil {
		t.Errorf("a repeated setting in the directory passed: %s", out)
	}
	if got := serviceTestCmd(bin, "/etc/dnsmasq.conf"); strings.Join(got[1:], " ") != "--test -C /etc/dnsmasq.conf" {
		t.Errorf("the main file is checked as %v", got)
	}
}
