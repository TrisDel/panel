package server

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/nftconf"
)

func firewallRegistry(t *testing.T) *Registry {
	t.Helper()
	quietAtEnd(t) // 1.138.1: its windows stopped and its background work waited for at its end
	reg := NewRegistry()
	dir := t.TempDir()
	if err := RegisterFirewallVerbs(reg, FirewallConfig{
		ConfPath: filepath.Join(dir, "nftables.conf"),
		StateDir: filepath.Join(dir, "state"),
	}); err != nil {
		t.Fatal(err)
	}
	return reg
}

func run(t *testing.T, reg *Registry, name string, args any) map[string]any {
	t.Helper()
	v, ok := reg.Lookup(name)
	if !ok {
		t.Fatalf("%s is not registered", name)
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	if v.Validate != nil {
		if err := v.Validate(raw); err != nil {
			t.Fatalf("%s rejected its arguments: %v", name, err)
		}
	}
	got, err := v.Run(context.Background(), proto.Request{Verb: name, Args: raw})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	m, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("%s returned %T, not an object", name, got)
	}
	return m
}

func TestFirewallVerbsAreRegistered(t *testing.T) {
	reg := firewallRegistry(t)
	// check/commit/confirm/rollback/pending come from registerCommitVerbs;
	// the rest are the firewall's own. A missing one is a page that cannot
	// do something it offers.
	for _, name := range []string{
		"fw.ruleset.check",
		"fw.ruleset.commit",
		"fw.ruleset.confirm",
		"fw.ruleset.rollback",
		"fw.ruleset.pending",
		"fw.ruleset.render",
		"fw.ruleset.default",
		"fw.ruleset.live",
	} {
		if _, ok := reg.Lookup(name); !ok {
			t.Errorf("%s is not registered", name)
		}
	}
}

func TestOnlyTheWritingVerbsSayTheyMutate(t *testing.T) {
	// Mutates drives the audit trail and the permission checks. A verb that
	// changes the machine and does not say so is not recorded as having.
	reg := firewallRegistry(t)
	want := map[string]bool{
		"fw.ruleset.check":    false,
		"fw.ruleset.render":   false,
		"fw.ruleset.default":  false,
		"fw.ruleset.live":     false,
		"fw.ruleset.commit":   true,
		"fw.ruleset.confirm":  true,
		"fw.ruleset.rollback": true,
	}
	for name, mutates := range want {
		v, ok := reg.Lookup(name)
		if !ok {
			t.Fatalf("%s missing", name)
		}
		if v.Mutates != mutates {
			t.Errorf("%s: Mutates is %v, want %v", name, v.Mutates, mutates)
		}
	}
}

func TestDefaultRulesetOpensTheTwoDoorsThatMatter(t *testing.T) {
	// A day-zero ruleset that does not admit the panel locks the machine
	// away from the person who just installed it.
	reg := firewallRegistry(t)
	got := run(t, reg, "fw.ruleset.default", map[string]int{
		"panel_port": 443, "ssh_port": 22,
	})
	raw, _ := json.Marshal(got["model"])
	var rs nftconf.Ruleset
	if err := json.Unmarshal(raw, &rs); err != nil {
		t.Fatal(err)
	}

	ports := map[string]bool{}
	for _, r := range rs.Rules {
		if r.Action == "accept" && r.Port != "" {
			ports[r.Port] = true
		}
	}
	if !ports["443"] {
		t.Error("the day-zero ruleset does not admit the panel")
	}
	if !ports["22"] {
		t.Error("the day-zero ruleset does not admit ssh")
	}
}

/* Asked with no ports, as the page's reset asks (1.118.0), the defaults
 * open the ports this machine really uses: a panel moved off 443 must not
 * be closed by its own reset. */
func TestTheDefaultRulesetUsesTheMachinesOwnPorts(t *testing.T) {
	reg := NewRegistry()
	dir := t.TempDir()
	if err := RegisterFirewallVerbs(reg, FirewallConfig{
		ConfPath: filepath.Join(dir, "nftables.conf"), StateDir: filepath.Join(dir, "state"),
		PanelPort: 8443, SSHPort: 2222,
	}); err != nil {
		t.Fatal(err)
	}
	got := run(t, reg, "fw.ruleset.default", map[string]int{})
	raw, _ := json.Marshal(got["model"])
	var rs nftconf.Ruleset
	json.Unmarshal(raw, &rs)
	ports := map[string]bool{}
	for _, r := range rs.Rules {
		if r.Action == "accept" && r.Port != "" {
			ports[r.Port] = true
		}
	}
	if !ports["8443"] || !ports["2222"] || ports["443"] {
		t.Errorf("the defaults open %v", ports)
	}
}

func TestRenderProducesLoadableNftables(t *testing.T) {
	reg := firewallRegistry(t)
	def := run(t, reg, "fw.ruleset.default", map[string]int{"panel_port": 443, "ssh_port": 22})

	got := run(t, reg, "fw.ruleset.render", def["model"])
	if got["ok"] != true {
		t.Fatalf("the default ruleset did not render: %v", got["problems"])
	}
	body, _ := got["body"].(string)
	if !strings.Contains(body, "table inet") {
		t.Fatalf("rendered output is not an nftables ruleset:\n%s", body)
	}

	// The claim worth checking is not "it produced text" but "nft accepts
	// it". -c checks without loading, so this is safe anywhere.
	bin, err := exec.LookPath("nft")
	if err != nil {
		t.Skip("nft not on PATH; cannot check the rendered ruleset against the real grammar")
	}
	path := filepath.Join(t.TempDir(), "candidate.nft")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(bin, "-c", "-f", path).CombinedOutput(); err != nil {
		t.Fatalf("nft rejected what the render verb produced:\n%s\n--- ruleset ---\n%s", out, body)
	}
}

func TestRenderRefusesAModelThatWouldNotBeSafe(t *testing.T) {
	// nftconf.Validate exists because every string in a model becomes part
	// of a ruleset loaded into the kernel. The verb has to honour it rather
	// than render whatever it was handed.
	reg := firewallRegistry(t)
	got := run(t, reg, "fw.ruleset.render", nftconf.Ruleset{
		Version:       nftconf.Version,
		TableName:     "filter",
		ForwardPolicy: "drop",
		Rules: []nftconf.Rule{
			{ID: "bad id with spaces", Action: "accept", Chain: "input"},
		},
	})
	if got["ok"] != false {
		t.Fatal("a model with an invalid rule id was rendered anyway")
	}
	// []string, not []any: the verb is called in-process here, so there is
	// no JSON round trip to turn it into interfaces the way a real request
	// would.
	if len(got["problems"].([]string)) == 0 {
		t.Fatal("refused without saying why")
	}
}

func TestRenderReportsProblemsRatherThanFailingTheCall(t *testing.T) {
	// A half-built model from a form being filled in is an ordinary state.
	// Returning an error would make the page treat "not finished yet" the
	// same as "the broker is broken".
	reg := firewallRegistry(t)
	v, _ := reg.Lookup("fw.ruleset.render")
	raw, _ := json.Marshal(nftconf.Ruleset{TableName: "filter", ForwardPolicy: "nonsense"})
	got, err := v.Run(context.Background(), proto.Request{Args: raw})
	if err != nil {
		t.Fatalf("an invalid model should come back as problems, not an error: %v", err)
	}
	if got.(map[string]any)["ok"] != false {
		t.Fatal("an invalid forward policy was accepted")
	}
}

func TestCheckRejectsRubbishBeforeItReachesTheKernel(t *testing.T) {
	// The whole safety claim: a candidate is checked without being loaded.
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("nft not on PATH")
	}
	reg := firewallRegistry(t)
	/* Since 1.92.1 a check renders from the model, so the rubbish has
	 * to come through the model's own escape hatch to reach nft at all. */
	def := run(t, reg, "fw.ruleset.default", map[string]int{"panel_port": 443, "ssh_port": 22})
	m := def["model"].(*nftconf.Ruleset)
	m.Custom = "this is not an nftables rule"
	got := run(t, reg, "fw.ruleset.check", map[string]any{"model": m})
	if got["ok"] != false {
		t.Fatal("nonsense passed the check")
	}
	if out, _ := got["output"].(string); out == "" {
		t.Error("the check said no without saying why; nft's own message is the useful part")
	}
}

func TestCheckAcceptsTheDefaultRuleset(t *testing.T) {
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("nft not on PATH")
	}
	reg := firewallRegistry(t)
	def := run(t, reg, "fw.ruleset.default", map[string]int{"panel_port": 443, "ssh_port": 22})
	rendered := run(t, reg, "fw.ruleset.render", def["model"])
	got := run(t, reg, "fw.ruleset.check", map[string]any{
		"body": rendered["body"].(string), "model": def["model"],
	})
	if got["ok"] != true {
		t.Fatalf("the day-zero ruleset failed its own check: %v", got["output"])
	}
}

func TestCommitRefusesAMissingModel(t *testing.T) {
	/* Was "refuses an empty body". Since 1.92.1 the body is not what is
	 * installed, and the model is what a caller that failed to build one
	 * would be missing: a commit without one installs nothing. */
	reg := firewallRegistry(t)
	got := run(t, reg, "fw.ruleset.commit", map[string]string{"body": "table inet panel {}\n"})
	if got["ok"] != false {
		t.Fatalf("a commit with no model was accepted: %v", got)
	}
}

func TestCommitRefusesAnEnormousBody(t *testing.T) {
	reg := firewallRegistry(t)
	v, _ := reg.Lookup("fw.ruleset.commit")
	raw, _ := json.Marshal(map[string]string{
		"body": strings.Repeat("x", MaxRulesetBytes+1),
	})
	if err := v.Validate(raw); err == nil {
		t.Fatal("a body over the cap was accepted")
	}
}

func TestPendingIsEmptyBeforeAnythingIsCommitted(t *testing.T) {
	reg := firewallRegistry(t)
	got := run(t, reg, "fw.ruleset.pending", map[string]any{})
	/* Compared through reflection, not against nil.
	 *
	 * Pending() returns a *PendingCommit, and a nil pointer put into an
	 * `any` is an interface with a type and a nil value -- which is not
	 * equal to nil. Writing `got["pending"] != nil` reads correctly and is
	 * always true, so the test would pass whatever the manager reported.
	 * This is the same Go subtlety that makes a nil *error return non-nil
	 * through an interface.
	 */
	p, ok := got["pending"].(*PendingInfo)
	if !ok || p != nil {
		t.Fatalf("nothing has been committed, so nothing should be pending: %#v", got["pending"])
	}
}

func TestSharingSetsTheKernelForwardingSwitch(t *testing.T) {
	/* nftables NAT rewrites packets the kernel has already decided to
	 * forward. With net.ipv4.ip_forward = 0 -- the kernel's default -- every
	 * rule loads cleanly, the page reports sharing as on, and nothing
	 * routes. That is what a real machine was doing, and nothing in this
	 * tree had ever written that switch.
	 *
	 * Checked against /proc, because the value the kernel is actually
	 * using is the only one that matters.
	 */
	if os.Geteuid() != 0 {
		t.Skip("not root; cannot write /proc/sys")
	}
	before, err := os.ReadFile("/proc/sys/net/ipv4/ip_forward")
	if err != nil {
		t.Skip("no ip_forward on this kernel")
	}
	t.Cleanup(func() { os.WriteFile("/proc/sys/net/ipv4/ip_forward", before, 0o644) })

	if err := (FirewallConfig{}).setForwarding(true); err != nil {
		t.Fatalf("turning forwarding on: %v", err)
	}
	if b, _ := os.ReadFile("/proc/sys/net/ipv4/ip_forward"); strings.TrimSpace(string(b)) != "1" {
		t.Fatalf("the kernel is still not forwarding: %q", b)
	}

	/* And it has to survive a reboot. A router that stops routing when it
	 * is restarted is worse than one that never routed, because it worked
	 * when somebody tested it. */
	body, err := os.ReadFile("/etc/sysctl.d/90-panel-forwarding.conf")
	if err != nil {
		t.Fatalf("nothing will set it at the next boot: %v", err)
	}
	if !strings.Contains(string(body), "net.ipv4.ip_forward = 1") {
		t.Fatalf("the sysctl file does not turn it on:\n%s", body)
	}

	if err := (FirewallConfig{}).setForwarding(false); err != nil {
		t.Fatalf("turning forwarding off: %v", err)
	}
	if b, _ := os.ReadFile("/proc/sys/net/ipv4/ip_forward"); strings.TrimSpace(string(b)) != "0" {
		t.Fatalf("forwarding stayed on: %q", b)
	}
	body, _ = os.ReadFile("/etc/sysctl.d/90-panel-forwarding.conf")
	if !strings.Contains(string(body), "net.ipv4.ip_forward = 0") {
		t.Fatalf("the sysctl file still turns it on:\n%s", body)
	}
}

/* Where it is switched, from panel.conf (1.145.7): smoke.sh's broker
 * switched the forwarding of the machine running it, and left its file. */
func TestForwardingIsSwitchedWhereTheConfigSays(t *testing.T) {
	dir := t.TempDir()
	proc := filepath.Join(dir, "ip_forward")
	os.WriteFile(proc, []byte("0\n"), 0o644)
	cfg := FirewallConfig{ForwardingProc: proc, SysctlDir: filepath.Join(dir, "sysctl.d")}
	if err := cfg.setForwarding(true); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(proc)
	kept, _ := os.ReadFile(filepath.Join(dir, "sysctl.d", "90-panel-forwarding.conf"))
	if string(b) != "1\n" || !strings.Contains(string(kept), "net.ipv4.ip_forward = 1") {
		t.Errorf("now %q, kept %q", b, kept)
	}
	if on := cfg.kernelForwarding(); on == nil || !*on {
		t.Errorf("read back: %v", on)
	}
	cfg.setForwarding(false)
	if on := cfg.kernelForwarding(); on == nil || *on {
		t.Errorf("read back off: %v", on)
	}
}

func TestAnOldModelGetsItsForwardRules(t *testing.T) {
	/* DayZero gained forward rules at 1.33.0, which fixes a machine that
	 * has never been configured and does nothing for one that has --
	 * and every machine this panel has ever run on is the second kind.
	 *
	 * A real one, after deploying the fix:
	 *
	 *   chain forward {
	 *     type filter hook forward priority filter; policy drop;
	 *   }
	 *
	 * Still empty, still routing nothing.
	 */
	rs := nftconf.DayZero(8443, 22, "eth1")
	// Strip them, which is what a model written before 1.33.0 looks like.
	var kept []nftconf.Rule
	for _, r := range rs.Rules {
		if r.Chain != "forward" {
			kept = append(kept, r)
		}
	}
	rs.Rules = kept

	if len(repairLanRules(rs, "eth1", 8443, 22)) == 0 {
		t.Fatal("a model with no forward rules was not repaired")
	}
	var established, lanOut bool
	for _, r := range rs.Rules {
		if r.Chain != "forward" {
			continue
		}
		if r.Established {
			established = true
		}
		if r.In == "eth1" {
			lanOut = true
		}
	}
	if !established || !lanOut {
		t.Fatalf("the repair did not add both rules: established=%v lanOut=%v",
			established, lanOut)
	}

	/* And it must not run twice: a machine that is already correct should
	 * not be rewritten and reloaded on every start. */
	if added := repairLanRules(rs, "eth1", 8443, 22); len(added) > 0 {
		t.Fatalf("it repaired a model that was already correct: %v", added)
	}
}

func TestTheRepairLeavesSomebodysOwnForwardingAlone(t *testing.T) {
	/* Somebody who has configured forwarding has made decisions, and
	 * adding an accept beneath them could widen what they chose to allow.
	 * The case the repair is for is an EMPTY chain, which is not a
	 * decision anybody made.
	 *
	 * The input half is NOT skipped alongside it, and that is the point
	 * of the two chains being treated separately. Having written a
	 * forward rule says nothing about whether this machine is supposed
	 * to answer DHCP -- reading it as consent to leave the resolver shut
	 * is how the old repair managed to half-fix a machine.
	 */
	rs := nftconf.DayZero(8443, 22, "eth1")
	rs.Rules = []nftconf.Rule{{
		ID: "theirs", Action: "accept", Chain: "forward",
		In: "eth2", Label: "a decision somebody made",
	}}
	added := repairLanRules(rs, "eth1", 8443, 22)
	for _, id := range added {
		if id == "fwd_established" || id == "fwd_lan_out" {
			t.Fatalf("it added %q to a model that already forwards", id)
		}
	}
	for _, r := range rs.Rules {
		if r.Chain == "forward" && r.ID != "theirs" {
			t.Fatalf("their forward chain gained a rule: %+v", r)
		}
	}
	// And the services they never had were still restored.
	for _, id := range []string{"dhcp", "dns_udp", "dns_tcp"} {
		found := false
		for _, r := range rs.Rules {
			if r.ID == id {
				found = true
			}
		}
		if !found {
			t.Errorf("%q was not restored, so this machine still serves "+
				"nothing to the network behind it", id)
		}
	}
}

func TestTheRepairRestoresTheServicesAnUpgradeLeftOut(t *testing.T) {
	/* The 0.1.28.x machine, exactly: `lan_iface` was absent when the
	 * ruleset was written, so none of the five rules exist. The old
	 * repair restored two of them and announced it had fixed the
	 * forwarding, on a machine that still could not hand out a lease.
	 */
	rs := nftconf.DayZero(8443, 22, "")
	for _, r := range rs.Rules {
		if r.ID == "dhcp" || r.ID == "fwd_lan_out" {
			t.Fatal("the test did not produce a model written without a LAN")
		}
	}

	added := repairLanRules(rs, "eth1", 8443, 22)
	for _, id := range []string{"fwd_established", "fwd_lan_out", "dhcp", "dns_udp", "dns_tcp"} {
		found := false
		for _, got := range added {
			if got == id {
				found = true
			}
		}
		if !found {
			t.Errorf("%q was not restored; added=%v", id, added)
		}
	}

	/* Twice is a no-op. A machine that is already correct must not be
	 * rewritten and reloaded on every start -- that is a ruleset reload
	 * on a live router, on a timer, for no reason. */
	if again := repairLanRules(rs, "eth1", 8443, 22); len(again) > 0 {
		t.Fatalf("the repair ran a second time on a repaired model: %v", again)
	}
}

func TestTheRepairDoesNotDuplicateAHandWrittenRule(t *testing.T) {
	/* Somebody whose DHCP stopped may well have fixed it themselves by
	 * adding the rule through the editor, which gives it an id of
	 * `rule_N` rather than `dhcp`. An id comparison alone would not
	 * recognise it, and the repair would add a second identical accept
	 * beside theirs -- on the page whose entire subtitle is that order
	 * is meaning.
	 */
	rs := nftconf.DayZero(8443, 22, "")
	rs.Rules = append(rs.Rules, nftconf.Rule{
		ID: "rule_1", Action: "accept", Chain: "input",
		In: "eth1", Proto: "udp", Port: "67",
		Label: "I worked out why DHCP was broken",
	})

	added := repairLanRules(rs, "eth1", 8443, 22)
	for _, id := range added {
		if id == "dhcp" {
			t.Fatal("it added a second copy of a rule that was already there")
		}
	}
	n := 0
	for _, r := range rs.Rules {
		if r.Chain == "input" && r.Proto == "udp" && r.Port == "67" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("there are now %d rules accepting DHCP on the LAN", n)
	}
	// The ones they did not write are still restored.
	for _, id := range []string{"dns_udp", "dns_tcp"} {
		found := false
		for _, got := range added {
			if got == id {
				found = true
			}
		}
		if !found {
			t.Errorf("%q was not restored; added=%v", id, added)
		}
	}
}

func TestTheRepairDoesNotOverrideSomebodysDrop(t *testing.T) {
	/* A drop somebody wrote must keep winning. Rules are evaluated in
	 * model order and the first match is the verdict, so the repair
	 * appends: if it prepended, an accept it added would sit above their
	 * drop and silently reverse a decision they made deliberately.
	 *
	 * This is the one property that makes the repair safe to run
	 * unattended at startup, so it is asserted on positions rather than
	 * inferred from the code doing an append.
	 */
	rs := nftconf.DayZero(8443, 22, "")
	rs.Rules = append(rs.Rules, nftconf.Rule{
		ID: "rule_1", Action: "drop", Chain: "input",
		In: "eth1", Proto: "udp", Port: "53",
		Label: "no DNS from the lab segment",
	})

	repairLanRules(rs, "eth1", 8443, 22)

	theirs, ours := -1, -1
	for i, r := range rs.Rules {
		if r.ID == "rule_1" {
			theirs = i
		}
		if r.ID == "dns_udp" {
			ours = i
		}
	}
	if theirs < 0 || ours < 0 {
		t.Fatalf("expected both rules present, got theirs=%d ours=%d", theirs, ours)
	}
	if ours < theirs {
		t.Fatalf("the repair put its accept (%d) above their drop (%d), "+
			"which reverses a rule they wrote", ours, theirs)
	}
}

func TestTheRepairDoesNothingWithoutALan(t *testing.T) {
	// Nothing to scope to, and an unscoped accept forwards the uplink
	// into itself.
	rs := nftconf.DayZero(8443, 22, "")
	if added := repairLanRules(rs, "", 8443, 22); len(added) > 0 {
		t.Fatalf("it added unscoped rules on a machine with no LAN: %v", added)
	}
}

func TestEnsureRulesetRepairsAModelOnDisk(t *testing.T) {
	/* The end-to-end version of the repair, which is what the user's
	 * machine needed and the unit test above does not prove: that
	 * `ensureRuleset` actually calls it on a machine that already has
	 * both a ruleset file and a model.
	 *
	 * Written after trying to check this through the smoke test, where
	 * the run's own setup and cleanup kept rewriting the files being
	 * measured -- three wrong readings before I stopped inferring and
	 * tested the function directly.
	 */
	nftBin, err := exec.LookPath("nft")
	if err != nil {
		t.Skip("no nft here")
	}
	dir := t.TempDir()
	cfg := FirewallConfig{
		ConfPath: filepath.Join(dir, "nftables.conf"),
		StateDir: filepath.Join(dir, "state"),
		LanIface: "eth1", PanelPort: 8443, SSHPort: 22,
		Logger: log.New(io.Discard, "", 0),
	}
	os.MkdirAll(cfg.StateDir, 0o700)
	mgr, err := NewCommitManager(CommitConfig{
		Name: "fw", ConfPath: cfg.ConfPath, StateDir: cfg.StateDir,
		Logger: cfg.Logger,
	})
	if err != nil {
		t.Fatal(err)
	}

	/* A machine as it was before 1.33.0: a model with no forward rules,
	 * and a rendered file to match. */
	rs := nftconf.DayZero(cfg.PanelPort, cfg.SSHPort, cfg.LanIface)
	var kept []nftconf.Rule
	for _, r := range rs.Rules {
		if r.Chain != "forward" {
			kept = append(kept, r)
		}
	}
	rs.Rules = kept
	body, err := rs.RenderFor(time.Now(), "eth0")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(cfg.ConfPath, []byte(body), 0o644)
	b, _ := json.Marshal(rs)
	os.WriteFile(mgr.ModelPath(), b, 0o600)

	if strings.Contains(body, "fwd_lan_out") {
		t.Fatal("the test did not actually produce an old-style model")
	}

	if err := ensureRuleset(mgr, nftBin, cfg); err != nil {
		t.Fatal(err)
	}

	after, err := os.ReadFile(cfg.ConfPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), "fwd_lan_out") {
		t.Fatalf("the rendered file still has no forward rule, so nothing "+
			"behind the appliance can reach anything:\n%s", after)
	}
	stored, err := loadModel(mgr)
	if err != nil || stored == nil {
		t.Fatalf("the model could not be read back: %v", err)
	}
	var found bool
	for _, r := range stored.Rules {
		if r.Chain == "forward" && r.In == "eth1" {
			found = true
		}
	}
	if !found {
		t.Fatal("the model on disk was not repaired, so the next start would repair it again")
	}
}

func TestAStaleRulesetIsReRendered(t *testing.T) {
	/* The file is derived from the model, and the render depends on
	 * things discovered at render time -- which interfaces traffic leaves
	 * by. So a machine that rendered its ruleset before the tunnel came
	 * up kept a file with no masquerade for it, for ever, because nothing
	 * re-rendered.
	 *
	 * That is what the user saw: a working tunnel, `nft list table inet
	 * nat` showing only the uplink, and no way back but editing by hand.
	 */
	nftBin, err := exec.LookPath("nft")
	if err != nil {
		t.Skip("no nft here")
	}
	dir := t.TempDir()
	cfg := FirewallConfig{
		ConfPath: filepath.Join(dir, "nftables.conf"),
		StateDir: filepath.Join(dir, "state"),
		LanIface: "eth1", PanelPort: 8443, SSHPort: 22,
		TunnelIface: "wg0",
		Logger:      log.New(io.Discard, "", 0),
	}
	os.MkdirAll(cfg.StateDir, 0o700)
	mgr, err := NewCommitManager(CommitConfig{
		Name: "fw", ConfPath: cfg.ConfPath, StateDir: cfg.StateDir,
		Logger: cfg.Logger,
	})
	if err != nil {
		t.Fatal(err)
	}

	/* The machine as it was: a model, and a file rendered without the
	 * tunnel because it did not exist yet. */
	rs := nftconf.DayZero(cfg.PanelPort, cfg.SSHPort, cfg.LanIface)
	stale, err := rs.RenderFor(time.Now(), "eth0")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(cfg.ConfPath, []byte(stale), 0o644)
	b, _ := json.Marshal(rs)
	os.WriteFile(mgr.ModelPath(), b, 0o600)

	if strings.Contains(stale, `oifname "wg0"`) {
		t.Fatal("the fixture already has the tunnel rule, so this tests nothing")
	}

	defer func() {
		exec.Command(nftBin, "delete", "table", "inet", "filter").Run()
		exec.Command(nftBin, "delete", "table", "inet", "nat").Run()
	}()
	if err := ensureRuleset(mgr, nftBin, cfg); err != nil {
		t.Fatal(err)
	}

	after, err := os.ReadFile(cfg.ConfPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), `oifname "wg0" masquerade`) {
		t.Fatalf("a ruleset rendered before the tunnel existed was not re-rendered:\n%s", after)
	}
}

func TestAnUnchangedRulesetIsLeftAlone(t *testing.T) {
	/* Re-rendering on every start is only acceptable because an identical
	 * file is not rewritten. Otherwise every boot would touch the file and
	 * reload the ruleset for nothing. */
	nftBin, err := exec.LookPath("nft")
	if err != nil {
		t.Skip("no nft here")
	}
	dir := t.TempDir()
	cfg := FirewallConfig{
		ConfPath: filepath.Join(dir, "nftables.conf"),
		StateDir: filepath.Join(dir, "state"),
		LanIface: "eth1", PanelPort: 8443, SSHPort: 22,
		TunnelIface: "wg0",
		Logger:      log.New(io.Discard, "", 0),
	}
	os.MkdirAll(cfg.StateDir, 0o700)
	mgr, _ := NewCommitManager(CommitConfig{
		Name: "fw", ConfPath: cfg.ConfPath, StateDir: cfg.StateDir,
		Logger: cfg.Logger,
	})

	/* Rendered at the LAST start, an hour ago, as on a real machine. The
	 * header carries the render time, and this fixture used to be
	 * rendered a few milliseconds before the check -- the same second --
	 * so the test passed while every real start rewrote the file and
	 * reloaded the ruleset (the operator's Pi logged "no longer matched
	 * the model" at every broker start, 1.92.4). */
	rs := nftconf.DayZero(cfg.PanelPort, cfg.SSHPort, cfg.LanIface)
	body, _ := rs.RenderFor(time.Now().Add(-time.Hour), currentWAN(context.Background()), cfg.TunnelIface)
	os.WriteFile(cfg.ConfPath, []byte(body), 0o644)
	b, _ := json.Marshal(rs)
	os.WriteFile(mgr.ModelPath(), b, 0o600)

	info, err := os.Stat(cfg.ConfPath)
	if err != nil {
		t.Fatal(err)
	}
	before := info.ModTime()

	defer func() {
		exec.Command(nftBin, "delete", "table", "inet", "filter").Run()
		exec.Command(nftBin, "delete", "table", "inet", "nat").Run()
	}()
	time.Sleep(10 * time.Millisecond)
	if err := ensureRuleset(mgr, nftBin, cfg); err != nil {
		t.Fatal(err)
	}

	after, _ := os.Stat(cfg.ConfPath)
	if !after.ModTime().Equal(before) {
		t.Error("an unchanged ruleset was rewritten, so every start touches the file")
	}
}

func TestEnsureRulesetRepairsTheUpgradedMachine(t *testing.T) {
	/* The VM this whole piece of work came from, reproduced end to end.
	 *
	 * A machine installed at 0.1.28.x, upgraded since. `lan_iface` did
	 * not exist then, so its panel.conf has no such key; the model on
	 * disk was written without one, and carries none of the five rules
	 * that name it. Then somebody sets lan_iface and restarts, which is
	 * the remedy the page and the log line both offer -- so it had
	 * better work.
	 *
	 * The unit test above proves repairLanRules builds the right list.
	 * This proves ensureRuleset calls it AND that the result reaches the
	 * rendered file, which is the only artefact the kernel ever sees. A
	 * repair that fixes the model and not the file leaves the machine
	 * exactly as broken while looking fixed in the panel.
	 */
	nftBin, err := exec.LookPath("nft")
	if err != nil {
		t.Skip("no nft here")
	}
	dir := t.TempDir()
	cfg := FirewallConfig{
		ConfPath: filepath.Join(dir, "nftables.conf"),
		StateDir: filepath.Join(dir, "state"),
		LanIface: "eth1", PanelPort: 8443, SSHPort: 22,
		Logger: log.New(io.Discard, "", 0),
	}
	os.MkdirAll(cfg.StateDir, 0o700)
	mgr, err := NewCommitManager(CommitConfig{
		Name: "fw", ConfPath: cfg.ConfPath, StateDir: cfg.StateDir,
		Logger: cfg.Logger,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Written when the machine had no lan_iface at all.
	rs := nftconf.DayZero(cfg.PanelPort, cfg.SSHPort, "")
	body, err := rs.RenderFor(time.Now(), "eth0")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(cfg.ConfPath, []byte(body), 0o644)
	b, _ := json.Marshal(rs)
	os.WriteFile(mgr.ModelPath(), b, 0o600)

	for _, id := range []string{"fwd_lan_out", "dhcp", "dns_udp", "dns_tcp"} {
		if strings.Contains(body, id) {
			t.Fatalf("the test did not produce a pre-0.1.29 model: it has %q", id)
		}
	}

	if err := ensureRuleset(mgr, nftBin, cfg); err != nil {
		t.Fatal(err)
	}

	after, err := os.ReadFile(cfg.ConfPath)
	if err != nil {
		t.Fatal(err)
	}
	/* All five, named individually. The old repair restored the forward
	 * pair and a test asserting "the forward rule is there" passed on a
	 * machine that still could not hand out a single lease. */
	for _, id := range []string{"fwd_established", "fwd_lan_out", "dhcp", "dns_udp", "dns_tcp"} {
		if !strings.Contains(string(after), id) {
			t.Errorf("the rendered ruleset is still missing %q:\n%s", id, after)
		}
	}

	stored, err := loadModel(mgr)
	if err != nil || stored == nil {
		t.Fatalf("the model could not be read back: %v", err)
	}
	for _, id := range []string{"dhcp", "dns_udp", "dns_tcp"} {
		found := false
		for _, r := range stored.Rules {
			if r.ID == id {
				found = true
			}
		}
		if !found {
			t.Errorf("%q is not in the model on disk, so every start would "+
				"repair it again and reload the ruleset on a live router", id)
		}
	}
}

/* THE RASPBERRY PI AT 1.91.10: no NAT after a reboot.
 *
 * The panel started before eth0 had its lease, so there was no default
 * route, the uplink was unknown, and the share rule was left out -- and the
 * re-render at start is the only one, so it stayed out. `systemctl restart
 * panel` fixed it, which is what showed the order was the cause.
 *
 * wan_iface was set in panel.conf all along. An `oifname "..."` rule
 * matches by name and loads whether or not the interface is up (the tunnel
 * lesson), so the configured name is used; the default route is only the
 * fallback. eth9 is deliberately not this machine's route interface. */
func TestTheConfiguredUplinkIsSharedBeforeItHasARoute(t *testing.T) {
	nftBin, err := exec.LookPath("nft")
	if err != nil {
		t.Skip("no nft here")
	}
	dir := t.TempDir()
	cfg := FirewallConfig{
		ConfPath: filepath.Join(dir, "nftables.conf"),
		StateDir: filepath.Join(dir, "state"),
		LanIface: "wlan0", WanIface: "eth9", PanelPort: 443, SSHPort: 22,
		Logger: log.New(io.Discard, "", 0),
	}
	os.MkdirAll(cfg.StateDir, 0o700)
	mgr, err := NewCommitManager(CommitConfig{
		Name: "fw", ConfPath: cfg.ConfPath, StateDir: cfg.StateDir,
		Logger: cfg.Logger,
	})
	if err != nil {
		t.Fatal(err)
	}

	// The Pi's file: rendered with no uplink known, so no share rule.
	rs := nftconf.DayZero(cfg.PanelPort, cfg.SSHPort, cfg.LanIface)
	stale, err := rs.RenderFor(time.Now(), "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stale, "masquerade") {
		t.Fatal("the fixture already masquerades, so this tests nothing")
	}
	os.WriteFile(cfg.ConfPath, []byte(stale), 0o644)
	b, _ := json.Marshal(rs)
	os.WriteFile(mgr.ModelPath(), b, 0o600)

	defer func() {
		exec.Command(nftBin, "delete", "table", "inet", "filter").Run()
		exec.Command(nftBin, "delete", "table", "inet", "nat").Run()
	}()
	if err := ensureRuleset(mgr, nftBin, cfg); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(cfg.ConfPath)
	if !strings.Contains(string(after), `oifname "eth9" masquerade`) {
		t.Fatalf("the configured uplink was not shared:\n%s", after)
	}

	// And with nothing configured, the route still decides, as before.
	cfg.WanIface = ""
	if got, want := cfg.uplink(context.Background()), currentWAN(context.Background()); got != want {
		t.Fatalf("with no wan_iface the uplink was %q, not the route's %q", got, want)
	}
}
