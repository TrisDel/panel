package nftconf

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// checkWithRealNft runs the rendered ruleset through `nft -c -f`, nft's own
// check-only mode -- the actual grammar, not this package's guess at it.
// Skips rather than fails if the nft binary is not on PATH, so this test
// suite still runs somewhere without it (a CI image without nftables
// installed, say) without pretending the ones that did run here proved
// something they did not check.
func checkWithRealNft(t *testing.T, rendered string) {
	t.Helper()
	bin, err := exec.LookPath("nft")
	if err != nil {
		t.Skip("nft binary not on PATH; cannot verify against the real grammar")
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "ruleset.nft")
	if err := os.WriteFile(path, []byte(rendered), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := exec.Command(bin, "-c", "-f", path).CombinedOutput()
	if err != nil {
		t.Fatalf("nft -c -f rejected the rendered ruleset:\n%s\n--- rendered ---\n%s", out, rendered)
	}
}

func TestDayZeroRendersAndPassesRealNft(t *testing.T) {
	rs := DayZero(443, 22, "eth1")
	out, err := rs.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	/* Matched loosely on purpose. These used to assert "tcp dport 22
	 * accept" exactly, and broke at 1.2.0 when a per-rule counter was
	 * added between the match and the verdict -- the rules were still
	 * right. What matters is that the port is admitted, not the exact
	 * byte sequence, and nft's own check below is what verifies the
	 * syntax. */
	if !strings.Contains(out, "tcp dport 22") || !strings.Contains(out, "accept") {
		t.Fatalf("expected the ssh rule rendered, got:\n%s", out)
	}
	if !strings.Contains(out, "tcp dport 443") {
		t.Fatalf("expected the panel rule rendered, got:\n%s", out)
	}
	checkWithRealNft(t, out)
}

func TestDayZeroDefaultPorts(t *testing.T) {
	rs := DayZero(0, 0, "")
	out, err := rs.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "tcp dport 22") || !strings.Contains(out, "tcp dport 443") {
		t.Fatalf("expected 0,0 to default to 22 and 443, got:\n%s", out)
	}
}

func TestRenderWithBlocklistEntriesPassesRealNft(t *testing.T) {
	rs := DayZero(443, 22, "eth1")
	rs.Sets[0].Entries = []string{"203.0.113.5", "198.51.100.0/24"}
	out, err := rs.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "203.0.113.5") {
		t.Fatalf("expected blocklist entries rendered, got:\n%s", out)
	}
	checkWithRealNft(t, out)
}

func TestRenderWithIPv6SetUsesIP6Family(t *testing.T) {
	// The bug caught and fixed while building this: addrMatch used to
	// hardcode "ip" for every set reference regardless of the set's own
	// type, which would have silently rendered an ipv6_addr set as an ip
	// (v4) match -- wrong syntax nft would reject, or worse, syntax it
	// accepted but that matched nothing real. This both exercises the fix
	// and checks the result against the real grammar.
	rs := &Ruleset{
		Version: Version, TableName: "filter", ForwardPolicy: "drop",
		Sets: []Set{{Name: "v6block", Type: "ipv6_addr", Entries: []string{"2001:db8::1"}}},
		Rules: []Rule{
			{ID: "block6", Action: "drop", Chain: "input", From: "@v6block", Label: "test"},
		},
	}
	out, err := rs.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "ip6 saddr @v6block") {
		t.Fatalf("expected an ip6 match for the ipv6_addr set, got:\n%s", out)
	}
	if strings.Contains(out, "ip saddr @v6block") {
		t.Fatalf("must not render an ipv4 match for an ipv6_addr set, got:\n%s", out)
	}
	checkWithRealNft(t, out)
}

func TestRenderRejectsInvalidModel(t *testing.T) {
	rs := &Ruleset{
		Version: Version, TableName: "filter", ForwardPolicy: "drop",
		Rules: []Rule{{ID: "bad rule id", Action: "accept", Chain: "input"}},
	}
	if _, err := rs.Render(time.Now()); err == nil {
		t.Fatal("expected a rule id with a space to be rejected")
	}
}

func TestRenderRejectsUnknownSetReference(t *testing.T) {
	rs := &Ruleset{
		Version: Version, TableName: "filter", ForwardPolicy: "drop",
		Rules: []Rule{{ID: "r1", Action: "drop", Chain: "input", From: "@nosuchset"}},
	}
	errs := rs.Validate()
	if len(errs) == 0 {
		t.Fatal("expected a reference to an undeclared set to be rejected")
	}
}

func TestRenderRejectsPortWithoutTCPUDP(t *testing.T) {
	rs := &Ruleset{
		Version: Version, TableName: "filter", ForwardPolicy: "drop",
		Rules: []Rule{{ID: "r1", Action: "accept", Chain: "input", Proto: "icmp", Port: "80"}},
	}
	errs := rs.Validate()
	if len(errs) == 0 {
		t.Fatal("expected a port on a non-tcp/udp rule to be rejected")
	}
}

func TestNothingIsDeclaredTwice(t *testing.T) {
	/* A duplicated declaration is invisible to `nft -c`, which accepts a
	 * counter or set declared twice, so the whole grammar-checking
	 * apparatus passed while the rendered file carried every counter and
	 * every set two times. It was found by reading the output.
	 *
	 * Counted here rather than eyeballed, because the cause was a block
	 * added alongside the one it should have replaced -- the kind of edit
	 * that reads fine in a diff.
	 */
	rs := &Ruleset{
		Version: Version, TableName: "filter", ForwardPolicy: "drop",
		Sets: []Set{{Name: "blocklist", Type: "ipv4_addr"}},
		Rules: []Rule{
			{ID: "a", Action: "accept", Chain: "input"},
			{ID: "b", Action: "drop", Chain: "input", From: "@blocklist"},
		},
	}
	out, err := rs.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		"counter " + counterName("a") + " {}",
		"counter " + counterName("b") + " {}",
		"set blocklist {",
	} {
		if n := strings.Count(out, want); n != 1 {
			t.Errorf("%q appears %d times, want exactly 1:\n%s", want, n, out)
		}
	}
}

func TestDayZeroAdmitsTheServicesTheApplianceItselfProvides(t *testing.T) {
	/* The fault this prevents was found on a real machine: clients could
	 * not get a DHCP lease. dnsmasq was running and the DISCOVERs arrived
	 * at the interface -- tcpdump showed them -- and the input chain's
	 * policy is drop with no rule for UDP 67, so they were dropped before
	 * dnsmasq could answer. The firewall did exactly what it said; what it
	 * said did not account for the appliance being a server as well as a
	 * host.
	 */
	out, err := DayZero(443, 22, "eth1").Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{
		`iifname "eth1" udp dport 67`,
		`iifname "eth1" udp dport 53`,
		`iifname "eth1" tcp dport 53`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the day-zero ruleset does not admit %q:\n%s", want, out)
		}
	}
	checkWithRealNft(t, out)
}

func TestDayZeroDoesNotOfferServicesToTheUplink(t *testing.T) {
	/* The other half, and the reason these rules are interface-scoped
	 * rather than global: a DHCP server reachable from the uplink hands
	 * addresses to the internet, and a resolver reachable from the uplink
	 * is an open resolver that will be found and abused.
	 *
	 * With no LAN interface known, the rules are left out entirely --
	 * costing a fresh appliance its DHCP, which is the safer of the two
	 * failures and is why this is not defaulted to "any".
	 */
	out, err := DayZero(443, 22, "").Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, unwanted := range []string{"dport 67", "dport 53"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("with no LAN interface named, %q must not be opened at all:\n%s", unwanted, out)
		}
	}
}

func TestAnyIsNotAnAddress(t *testing.T) {
	/* Reported from a real machine. Adding a rule through the drawer with
	 * From 1.1.1.1 and To left as "any" produced:
	 *
	 *   ip saddr 1.1.1.1 ip daddr any tcp dport 443 ...
	 *   Error: Could not resolve hostname: Name does not resolve
	 *
	 * "any" passes validAddrOrSetRef -- it is how a person says "no
	 * constraint", and the rules table prints it in every empty cell -- and
	 * addrMatch had no case for it, so it was emitted as a literal address
	 * and nft tried to resolve it as a hostname.
	 *
	 * The fix is in the renderer rather than the validator: "any" is a
	 * reasonable thing to type into an address box and it means something.
	 * What it means is "omit the clause".
	 */
	rs := DayZero(443, 22, "eth1")
	rs.Rules = append(rs.Rules, Rule{
		ID: "rule_1", Action: "accept", Chain: "input",
		From: "1.1.1.1", To: "any", Proto: "tcp", Port: "443",
	})
	out, err := rs.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "daddr any") || strings.Contains(out, "saddr any") {
		t.Fatalf("\"any\" was rendered as an address:\n%s", out)
	}
	if !strings.Contains(out, "ip saddr 1.1.1.1") {
		t.Fatalf("the real constraint was dropped:\n%s", out)
	}
	// The check that actually failed on the machine.
	checkWithRealNft(t, out)
}

func TestAnyIsNotAnAddressInANATRule(t *testing.T) {
	// The same fault was in both NAT paths: a share narrowed to "any"
	// would render `ip saddr any` and refuse to load.
	rs := &Ruleset{
		Version: Version, TableName: "filter", ForwardPolicy: "drop",
		NAT: []NATRule{
			{ID: "share", Kind: "share", Out: "eth0", From: "any"},
		},
	}
	out, err := rs.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "saddr any") {
		t.Fatalf("\"any\" was rendered as an address in a NAT rule:\n%s", out)
	}
	checkWithRealNft(t, out)
}

func TestSharingIsOnByDefault(t *testing.T) {
	/* An appliance that does not share its connection is a router that
	 * does not route. A model written before the flag existed -- every
	 * model on every machine already deployed -- has no opinion, and the
	 * only sensible reading of no opinion is "behave like a router".
	 */
	rs := DayZero(443, 22, "eth1")
	if !rs.SharesConnection() {
		t.Fatal("a ruleset with no opinion should share the connection")
	}
	out, err := rs.RenderFor(time.Now(), "eth0")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "masquerade") {
		t.Fatalf("the uplink is not being shared:\n%s", out)
	}
	if !strings.Contains(out, `oifname "eth0"`) {
		t.Fatalf("the share does not name the uplink it was given:\n%s", out)
	}
	checkWithRealNft(t, out)
}

func TestSharingCanBeTurnedOff(t *testing.T) {
	off := false
	rs := DayZero(443, 22, "eth1")
	rs.ShareConnection = &off
	if rs.SharesConnection() {
		t.Fatal("an explicit false must stay false")
	}
	out, err := rs.RenderFor(time.Now(), "eth0")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "masquerade") {
		t.Fatalf("sharing was turned off and the rule is still there:\n%s", out)
	}
}

func TestNoUplinkMeansNoShareRatherThanAGuess(t *testing.T) {
	/* Masquerading out of the wrong interface sends the LAN's traffic
	 * somewhere it will not come back from. With no default route there is
	 * nothing to name, and a router that is briefly not sharing is a
	 * recoverable state the page can report -- the same reasoning as
	 * leaving DHCP closed when lan_iface is unset.
	 */
	rs := DayZero(443, 22, "eth1")
	out, err := rs.RenderFor(time.Now(), "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "masquerade") {
		t.Fatalf("with no uplink known, nothing should be masqueraded:\n%s", out)
	}
}

func TestRenderingDoesNotMutateTheModel(t *testing.T) {
	/* The derived share must not end up in the stored ruleset: the model
	 * is what somebody wrote, and a rule appearing in it that nobody
	 * added would be edited, saved, and then duplicated by the next
	 * render.
	 */
	rs := DayZero(443, 22, "eth1")
	before := len(rs.NAT)
	if _, err := rs.RenderFor(time.Now(), "eth0"); err != nil {
		t.Fatal(err)
	}
	if len(rs.NAT) != before {
		t.Fatalf("rendering added a rule to the model: %d -> %d", before, len(rs.NAT))
	}
}

func TestAForwardNeedsItsAcceptAndGetsOne(t *testing.T) {
	/* A dnat rewrites where a packet is going; it does not decide whether
	 * the packet may continue. The forward chain's policy is drop, so a
	 * forward on its own rewrites and then discards -- and Validate
	 * refuses exactly that.
	 *
	 * The editor therefore writes the pair. This is that pair, and the
	 * first half of the test is the refusal the editor exists to avoid
	 * handing somebody.
	 */
	lonely := &Ruleset{
		Version: Version, TableName: "filter", ForwardPolicy: "drop",
		NAT: []NATRule{{
			ID: "fwd_1", Kind: "forward", In: "eth0",
			Proto: "tcp", Port: "443", To: "10.0.0.14", ToPort: "8443",
		}},
	}
	errs := lonely.Validate()
	if len(errs) == 0 {
		t.Fatal("a forward with nothing accepting it should be refused")
	}

	paired := &Ruleset{
		Version: Version, TableName: "filter", ForwardPolicy: "drop",
		Rules: []Rule{{
			ID: "fwd_1_allow", Action: "accept", Chain: "forward",
			Proto: "tcp", To: "10.0.0.14", Port: "8443",
		}},
		NAT: []NATRule{{
			ID: "fwd_1", Kind: "forward", In: "eth0",
			Proto: "tcp", Port: "443", To: "10.0.0.14", ToPort: "8443",
		}},
	}
	out, err := paired.Render(time.Now())
	if err != nil {
		t.Fatalf("the pair the editor writes does not render: %v", err)
	}
	if !strings.Contains(out, "dnat ip to 10.0.0.14:8443") {
		t.Fatalf("the forward did not render:\n%s", out)
	}
	checkWithRealNft(t, out)
}

func TestAForwardToTheSamePortNeedsNoDestinationPort(t *testing.T) {
	// The common case: 443 outside to 443 inside. Writing "dnat to ADDR:"
	// with an empty port is a syntax error, and writing the port back is
	// wrong the day somebody changes one and not the other.
	rs := &Ruleset{
		Version: Version, TableName: "filter", ForwardPolicy: "drop",
		Rules: []Rule{{
			ID: "fwd_1_allow", Action: "accept", Chain: "forward",
			Proto: "tcp", To: "10.0.0.14", Port: "443",
		}},
		NAT: []NATRule{{
			ID: "fwd_1", Kind: "forward", In: "eth0",
			Proto: "tcp", Port: "443", To: "10.0.0.14",
		}},
	}
	out, err := rs.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "10.0.0.14:") {
		t.Fatalf("no destination port was given, so none should be written:\n%s", out)
	}
	checkWithRealNft(t, out)
}

func TestAForwardCannotHijackThePanel(t *testing.T) {
	/* The real lockout this prevents.
	 *
	 * A user forwarded tcp/443 -- the obvious port to forward -- to a
	 * machine on the LAN. The panel also listens on 443, so the dnat on
	 * the uplink rewrote every incoming connection including the panel's
	 * own, and there was no way back in from outside.
	 *
	 * Nothing caught it: nft accepted the rule, the ruleset loaded, and
	 * commit-confirm saw a machine still answering on the LAN, so the
	 * change was confirmed rather than rolled back.
	 */
	rs := DayZero(443, 22, "eth1")
	rs.Rules = append(rs.Rules, Rule{
		ID: "fwd_1_allow", Action: "accept", Chain: "forward",
		Proto: "tcp", To: "192.168.50.133", Port: "443",
	})
	rs.NAT = append(rs.NAT, NATRule{
		ID: "fwd_1", Kind: "forward", In: "eth0",
		Proto: "tcp", Port: "443", To: "192.168.50.133",
	})

	errs := rs.Validate()
	if len(errs) == 0 {
		t.Fatal("forwarding the panel's own port was accepted")
	}
	var found bool
	for _, e := range errs {
		if strings.Contains(e.Error(), "lock you out") {
			found = true
		}
	}
	if !found {
		t.Fatalf("refused, but not for the reason that matters: %v", errs)
	}
}

func TestAForwardCannotHijackSSH(t *testing.T) {
	rs := DayZero(443, 22, "eth1")
	rs.Rules = append(rs.Rules, Rule{
		ID: "fwd_1_allow", Action: "accept", Chain: "forward",
		Proto: "tcp", To: "192.168.50.10", Port: "22",
	})
	rs.NAT = append(rs.NAT, NATRule{
		ID: "fwd_1", Kind: "forward", In: "eth0",
		Proto: "tcp", Port: "22", To: "192.168.50.10",
	})
	if len(rs.Validate()) == 0 {
		t.Fatal("forwarding the machine's own ssh port was accepted")
	}
}

func TestAnOrdinaryForwardIsStillAllowed(t *testing.T) {
	// The check must not refuse the thing people actually want: a port
	// that is not one of the two ways back in.
	rs := DayZero(443, 22, "eth1")
	rs.Rules = append(rs.Rules, Rule{
		ID: "fwd_1_allow", Action: "accept", Chain: "forward",
		Proto: "tcp", To: "192.168.50.133", Port: "8443",
	})
	rs.NAT = append(rs.NAT, NATRule{
		ID: "fwd_1", Kind: "forward", In: "eth0",
		Proto: "tcp", Port: "8443", To: "192.168.50.133",
	})
	if errs := rs.Validate(); len(errs) > 0 {
		t.Fatalf("an ordinary forward was refused: %v", errs)
	}
	out, err := rs.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	checkWithRealNft(t, out)
}

func TestARulesetWithNoRecordedPortsRefusesNothing(t *testing.T) {
	/* A model written before PanelPort existed has no opinion, and must
	 * keep working rather than being rejected for a missing field --
	 * every already-deployed appliance is in that state.
	 */
	rs := &Ruleset{
		Version: Version, TableName: "filter", ForwardPolicy: "drop",
		Rules: []Rule{{
			ID: "a", Action: "accept", Chain: "forward",
			Proto: "tcp", To: "10.0.0.9", Port: "443",
		}},
		NAT: []NATRule{{
			ID: "f", Kind: "forward", In: "eth0",
			Proto: "tcp", Port: "443", To: "10.0.0.9",
		}},
	}
	if errs := rs.Validate(); len(errs) > 0 {
		t.Fatalf("a ruleset with no recorded ports should not be refused: %v", errs)
	}
}

func TestLoadingTwiceDoesNotStackRules(t *testing.T) {
	/* `nft -f` APPENDS. Without a delete, every commit stacked another
	 * copy of every rule onto the kernel -- a real machine had seven
	 * identical masquerade rules after seven commits.
	 *
	 * The duplicates are not the damage. The damage is that a rule
	 * REMOVED from the model stayed in the kernel for ever, because
	 * nothing took it out: turning a port forward off left it forwarding,
	 * while the page -- which reads the file -- said it was gone.
	 *
	 * Checked against the real nft, because this is entirely about what
	 * that program does with a file and a test of my beliefs about it
	 * would prove nothing.
	 */
	nft, err := exec.LookPath("nft")
	if err != nil {
		t.Skip("no nft here")
	}
	if os.Geteuid() != 0 {
		t.Skip("not root")
	}

	rs := DayZero(8443, 22, "eth1")
	body, err := rs.RenderFor(time.Now(), "eth0")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "rules.conf")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	/* In a network namespace of its own where one can be made (1.101.0):
	 * loaded into the machine's own, this ruleset -- whose input policy
	 * drops -- filtered every other test's traffic for as long as it was
	 * there, and a test of mDNS between two panels, run beside it by
	 * `go test ./...`, heard nothing. */
	var out []byte
	if exec.Command("unshare", "-n", "true").Run() == nil {
		script := "set -e; for i in 1 2 3; do " + nft + " -f " + path + "; done; " +
			nft + " list table inet " + NATTableName
		out, err = exec.Command("unshare", "-n", "sh", "-c", script).CombinedOutput()
		if err != nil {
			t.Fatalf("loading three times in a namespace of its own: %v\n%s", err, out)
		}
	} else {
		clean := func() {
			exec.Command(nft, "delete", "table", "inet", rs.TableName).Run()
			exec.Command(nft, "delete", "table", "inet", NATTableName).Run()
		}
		clean()
		t.Cleanup(clean)
		for i := 0; i < 3; i++ {
			if out, err := exec.Command(nft, "-f", path).CombinedOutput(); err != nil {
				t.Fatalf("load %d failed: %v\n%s", i+1, err, out)
			}
		}
		out, err = exec.Command(nft, "list", "table", "inet", NATTableName).CombinedOutput()
		if err != nil {
			t.Fatalf("listing the nat table: %v\n%s", err, out)
		}
	}
	if n := strings.Count(string(out), "masquerade"); n != 1 {
		t.Fatalf("three loads left %d masquerade rules; the ruleset is being "+
			"appended rather than replaced:\n%s", n, out)
	}
}

/* The panel-lockout guard, which reordering made reachable.
 *
 * A drop below the panel rule is inert -- nftables stops at the first
 * terminal verdict, and the accept comes first. Moved above it, the same
 * rule ends the session of whoever moved it. Until rules could be
 * reordered this could not be built by accident, because the editor
 * appends and the panel rule sits near the end of the day-zero ruleset.
 */
func lockoutErrs(rs *Ruleset) []error {
	var out []error
	for _, e := range rs.Validate() {
		if strings.Contains(e.Error(), "end your session") {
			out = append(out, e)
		}
	}
	return out
}

func TestABlanketDropAboveThePanelRuleIsRefused(t *testing.T) {
	rs := DayZero(8443, 22, "eth1")
	// Prepended: above everything, including the panel rule.
	rs.Rules = append([]Rule{{
		ID: "rule_1", Action: "drop", Chain: "input",
		Label: "moved up by mistake",
	}}, rs.Rules...)

	if len(lockoutErrs(rs)) == 0 {
		t.Fatal("a drop matching everything above the panel rule was accepted")
	}
}

func TestTheSameDropBelowThePanelRuleIsFine(t *testing.T) {
	/* The identical rule, in the position the editor puts it in. This is
	 * the pair that shows the check is about ORDER and not about the rule
	 * -- a guard that refused the rule wherever it sat would make the
	 * ruleset uneditable rather than safe. */
	rs := DayZero(8443, 22, "eth1")
	rs.Rules = append(rs.Rules, Rule{
		ID: "rule_1", Action: "drop", Chain: "input",
		Label: "a catch-all somebody appended",
	})
	if errs := lockoutErrs(rs); len(errs) > 0 {
		t.Fatalf("a drop below the panel rule was refused: %v", errs)
	}
}

func TestTheDayZeroRulesetIsNotRefused(t *testing.T) {
	/* The blocklist rule is a drop in the input chain above the panel
	 * rule. It is narrowed by From, so it must not trip this -- a check
	 * that refuses the ruleset the panel itself writes is a check that
	 * makes the product unusable on first boot. */
	rs := DayZero(8443, 22, "eth1")
	if errs := lockoutErrs(rs); len(errs) > 0 {
		t.Fatalf("the default ruleset was refused: %v", errs)
	}
}

func TestANarrowedDropAboveThePanelRuleIsAllowed(t *testing.T) {
	/* Blocking one subnet, or one interface, from reaching the panel is a
	 * reasonable thing to configure and the panel has no business
	 * overruling it. Only the rule that locks out everybody from
	 * everywhere is refused.
	 */
	for _, narrowing := range []Rule{
		{From: "10.9.0.0/24"},
		{To: "192.168.50.1"},
		{In: "eth0"},
		{Proto: "udp"},
		{Proto: "tcp", Port: "8080"},
		{Established: true},
	} {
		rs := DayZero(8443, 22, "eth1")
		r := narrowing
		r.ID = "rule_1"
		r.Action = "drop"
		r.Chain = "input"
		rs.Rules = append([]Rule{r}, rs.Rules...)
		if errs := lockoutErrs(rs); len(errs) > 0 {
			t.Errorf("a drop narrowed by %+v was refused: %v", narrowing, errs)
		}
	}
}

func TestADropCoveringThePanelPortByRangeIsRefused(t *testing.T) {
	// "1-65535" and "8000-9000" both cover 8443 without naming it. A
	// check comparing the port string to the panel port would miss both.
	for _, port := range []string{"1-65535", "8000-9000", "8443"} {
		rs := DayZero(8443, 22, "eth1")
		rs.Rules = append([]Rule{{
			ID: "rule_1", Action: "drop", Chain: "input",
			Proto: "tcp", Port: port,
		}}, rs.Rules...)
		if len(lockoutErrs(rs)) == 0 {
			t.Errorf("a drop on tcp/%s above the panel rule was accepted", port)
		}
	}
}

func TestADropOnAnotherPortRangeIsAllowed(t *testing.T) {
	for _, port := range []string{"1-1024", "9000-9100", "22"} {
		rs := DayZero(8443, 22, "eth1")
		rs.Rules = append([]Rule{{
			ID: "rule_1", Action: "drop", Chain: "input",
			Proto: "tcp", Port: port,
		}}, rs.Rules...)
		if errs := lockoutErrs(rs); len(errs) > 0 {
			t.Errorf("a drop on tcp/%s was refused: %v", port, errs)
		}
	}
}

func TestAnUnknownPanelPortRefusesNothing(t *testing.T) {
	/* A ruleset written before PanelPort existed has a zero there. It
	 * must keep working rather than being rejected for missing a field --
	 * the same stance the NAT hijack check takes. */
	rs := DayZero(0, 0, "eth1")
	rs.PanelPort = 0
	rs.Rules = append([]Rule{{
		ID: "rule_1", Action: "drop", Chain: "input",
	}}, rs.Rules...)
	if errs := lockoutErrs(rs); len(errs) > 0 {
		t.Fatalf("a ruleset with no recorded panel port was refused: %v", errs)
	}
}
