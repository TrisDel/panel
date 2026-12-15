package server

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

/* An appliance boots with a firewall.
 *
 * These cover the correction made when the user pointed out that there is no
 * unmanaged state on an appliance: the ruleset is established at startup the
 * way the TLS certificate is, not offered as a button. The two behaviours
 * that matter are that it appears when absent and that it is never written
 * over when present -- the second being the one that would quietly destroy
 * somebody's rules on every reboot.
 */

func fwConfig(t *testing.T) FirewallConfig {
	t.Helper()
	quietAtEnd(t) // 1.138.1: its windows stopped and its background work waited for at its end
	dir := t.TempDir()
	return FirewallConfig{
		ConfPath:  filepath.Join(dir, "nftables.conf"),
		StateDir:  filepath.Join(dir, "state"),
		PanelPort: 8443,
		SSHPort:   2222,
	}
}

func TestAFreshApplianceGetsARuleset(t *testing.T) {
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("nft not on PATH")
	}
	cfg := fwConfig(t)
	reg := NewRegistry()
	if err := RegisterFirewallVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}

	body, err := os.ReadFile(cfg.ConfPath)
	if err != nil {
		t.Fatalf("a fresh appliance should have a ruleset written: %v", err)
	}
	if !strings.Contains(string(body), "table inet "+ManagedTable) {
		t.Fatalf("what was written is not the panel's ruleset:\n%s", body)
	}

	/* The ports from the config, not the defaults.
	 *
	 * This is the whole risk of installing a ruleset unattended: a
	 * day-zero ruleset that opens 443 on a panel listening on 8443 is an
	 * appliance that boots unreachable, and nobody is there to roll it
	 * back. */
	if !strings.Contains(string(body), "dport 8443") {
		t.Errorf("the ruleset does not admit the panel's own port:\n%s", body)
	}
	if !strings.Contains(string(body), "dport 2222") {
		t.Errorf("the ruleset does not admit the configured ssh port:\n%s", body)
	}

	// And the model, so an editor loads the rules rather than a blank slate.
	mgr, _ := NewCommitManager(CommitConfig{Name: "fw", ConfPath: cfg.ConfPath, StateDir: cfg.StateDir})
	stored, err := os.ReadFile(mgr.ModelPath())
	if err != nil {
		t.Fatalf("the model should have been stored: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(stored, &parsed); err != nil {
		t.Fatalf("the stored model is not valid JSON: %v", err)
	}
	if parsed["rules"] == nil {
		t.Error("the stored model has no rules")
	}
}

func TestAnExistingRulesetIsNeverOverwritten(t *testing.T) {
	// The failure this prevents is silent and total: rules somebody spent
	// an afternoon on, replaced by the defaults on every reboot.
	cfg := fwConfig(t)
	if err := os.MkdirAll(filepath.Dir(cfg.ConfPath), 0o755); err != nil {
		t.Fatal(err)
	}
	const mine = "# somebody's own ruleset\ntable inet filter {\n}\n"
	if err := os.WriteFile(cfg.ConfPath, []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}

	reg := NewRegistry()
	if err := RegisterFirewallVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(cfg.ConfPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != mine {
		t.Fatalf("an existing ruleset was overwritten:\n%s", got)
	}
}

func TestTheFirewallPageOffersNoWayToInstallADefault(t *testing.T) {
	/* The verb still exists -- fw.ruleset.default is how a future editor
	 * offers "start again from the defaults" as a deliberate action with a
	 * confirmation. What must not come back is the page rendering it as a
	 * button on every visit, which is what this asserts against: the page
	 * source, not the verb table.
	 */
	page, err := os.ReadFile("../../../modules/fw-linux/ui/index.js")
	if err != nil {
		t.Skip("the firewall page is not where this test expects it")
	}
	/* Not "has no buttons".
	 *
	 * This asserted that `ctx.button` appeared nowhere on the page, which
	 * was true when the only button was the bootstrap one and became wrong
	 * the moment the rule editor arrived -- it banned a whole mechanism to
	 * ban one use of it. A test that has to be deleted to add a legitimate
	 * feature was testing the wrong thing.
	 *
	 * What matters is narrower and has not changed: nothing on this page
	 * installs the day-zero ruleset. The verb stays (an editor may
	 * reasonably offer "start again from the defaults" behind a
	 * confirmation); the page must not fetch it and must not offer it
	 * unprompted.
	 */
	if strings.Contains(string(page), "Install the default") {
		t.Error("the firewall page offers to install the default ruleset again; " +
			"an appliance has no unmanaged state to bootstrap out of")
	}
	/* Since 1.118.0 the page offers exactly that (decision 110): the
	 * defaults are fetched in one place, the reset drawer, which asks for
	 * "reset" to be typed -- never on a visit. */
	src := string(page)
	if n := strings.Count(src, "'/default'"); n != 1 {
		t.Errorf("the page asks for the defaults in %d places, not only in its reset drawer", n)
	}
	at := strings.Index(src, "'/default'")
	drawer := strings.Index(src, "const openReset = ")
	if drawer < 0 || at < drawer || !strings.Contains(src[drawer:at], "'reset'") {
		t.Error("the page fetches the day-zero model outside a drawer that asks for reset to be typed")
	}
}

func TestARulesetWithNoStoredModelGetsOne(t *testing.T) {
	/* Exactly the state a real machine was found in.
	 *
	 * The ruleset was installed by a build that predated the model-writing
	 * code. Every start afterwards saw ConfPath present and returned
	 * early, so the model was never written -- and the firewall page said
	 * "the panel has no stored ruleset for this machine" while fourteen
	 * rules were in force. The two files have to be established
	 * independently.
	 */
	cfg := fwConfig(t)
	if err := os.MkdirAll(filepath.Dir(cfg.ConfPath), 0o755); err != nil {
		t.Fatal(err)
	}
	const loaded = "# installed by an earlier build\ntable inet filter {\n}\n"
	if err := os.WriteFile(cfg.ConfPath, []byte(loaded), 0o644); err != nil {
		t.Fatal(err)
	}

	reg := NewRegistry()
	if err := RegisterFirewallVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}

	// The conf file is somebody's and must not be touched.
	got, err := os.ReadFile(cfg.ConfPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != loaded {
		t.Fatalf("the existing ruleset was rewritten:\n%s", got)
	}

	// But the model now exists, so the page has rules to show.
	mgr, _ := NewCommitManager(CommitConfig{Name: "fw", ConfPath: cfg.ConfPath, StateDir: cfg.StateDir})
	body, err := os.ReadFile(mgr.ModelPath())
	if err != nil {
		t.Fatalf("a loaded ruleset with no model should have got one: %v", err)
	}
	var rs struct {
		Rules []map[string]any `json:"rules"`
	}
	if err := json.Unmarshal(body, &rs); err != nil {
		t.Fatal(err)
	}
	if len(rs.Rules) == 0 {
		t.Fatal("the stored model has no rules, so the page still shows nothing")
	}
}

func TestAModelWithNoRulesetIsNotEnoughToSkip(t *testing.T) {
	// The mirror case: a state directory that survived while the conf file
	// did not. The machine would boot filtering nothing.
	cfg := fwConfig(t)
	mgr, err := NewCommitManager(CommitConfig{Name: "fw", ConfPath: cfg.ConfPath, StateDir: cfg.StateDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mgr.ModelPath(), []byte(`{"rules":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	reg := NewRegistry()
	if err := RegisterFirewallVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(cfg.ConfPath); err != nil {
		t.Fatalf("a model without a ruleset should still get a ruleset written: %v", err)
	}
}

func TestAnExistingRulesetIsLoadedOnEveryStart(t *testing.T) {
	/* The reboot bug.
	 *
	 * nftables keeps its rules in the kernel and the kernel forgets them
	 * on reboot. A machine that had been set up came back with the
	 * ruleset file present, ensureRuleset returning early because both
	 * files existed, and no firewall or NAT loaded at all -- reported
	 * after a real reboot.
	 *
	 * It worked on a fresh machine because the write path loads as well,
	 * so the only case exercised was the only case covered.
	 */
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("nft not on PATH")
	}
	cfg := fwConfig(t)

	// First start: writes and loads.
	reg := NewRegistry()
	if err := RegisterFirewallVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	if !tableLoaded(t) {
		t.Fatal("a fresh appliance did not load its ruleset")
	}

	// Now do what a reboot does: the kernel forgets, the files remain.
	exec.Command("nft", "delete", "table", "inet", ManagedTable).Run()
	if tableLoaded(t) {
		t.Fatal("the table should be gone for this test to mean anything")
	}

	// Second start, with both files already present.
	reg2 := NewRegistry()
	if err := RegisterFirewallVerbs(reg2, cfg); err != nil {
		t.Fatal(err)
	}
	if !tableLoaded(t) {
		t.Fatal("the ruleset on disk was not loaded on a restart -- " +
			"the machine would boot with no firewall and no NAT")
	}

	exec.Command("nft", "delete", "table", "inet", ManagedTable).Run()
}

// tableLoaded reports whether the panel's table is in the kernel.
func tableLoaded(t *testing.T) bool {
	t.Helper()
	out, err := exec.Command("nft", "list", "tables").Output()
	if err != nil {
		t.Skipf("cannot list tables: %v", err)
	}
	return strings.Contains(string(out), "inet "+ManagedTable)
}
