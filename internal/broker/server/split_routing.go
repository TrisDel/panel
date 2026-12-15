package server

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"panel/internal/nftsplit"
)

/* The routing half of split tunnelling.
 *
 * nftsplit marks the chosen clients' packets; this makes the mark mean
 * something. Two pieces:
 *
 *   ip rule    send mark 0x9a11e to table 51821
 *   ip route   table 51821 has one default route, out the tunnel
 *
 * Neither is a file, so neither survives a reboot on its own -- they are
 * re-applied at every start, the same way the firewall and the forwarding
 * switch are. A configuration that only works until the power goes out is
 * worse than one that never worked, because it was tested.
 */

// splitPriority is where the rule sits in the policy list.
//
// Below the kernel's own local/main/default rules (0, 32766, 32767) and
// clear of them, so a marked packet is sent to the tunnel table before
// the main table's default route is consulted -- which is the whole
// point -- while unmarked traffic is untouched.
const splitPriority = 10000

/* mainFirstPriority is the rule that keeps local traffic local.
 *
 * WITHOUT IT A SELECTED DEVICE LOSES EVERYTHING, including the router
 * itself. The marking chain marks every packet from that device --
 * including the ones to 192.168.50.1 and to its neighbours -- and table
 * 51821 holds only a default route, so all of it went out the tunnel and
 * vanished. The device could reach the internet through the VPN and
 * nothing else at all.
 *
 * `suppress_prefixlength 0` says: consult the main table, but ignore any
 * route whose prefix length is 0 -- that is, its default. So a marked
 * packet to the LAN matches main's connected route and is delivered
 * locally, while a packet to the internet finds only the suppressed
 * default, falls through, and reaches the tunnel rule below.
 *
 * This is what wg-quick does for the same reason. Enumerating the local
 * subnets instead would mean knowing them, and knowing them again every
 * time one changed.
 *
 * Just below the tunnel rule: rules are read in ascending priority, so
 * this has to be consulted first for the fall-through to work.
 */
const mainFirstPriority = 9999

/* legacyTables are routing tables earlier versions of this used.
 *
 * Cleared when the panel takes over the routing, because a stale default
 * route in 51820 tells wg-quick that table is in use and pushes it to
 * 51821 -- the number the version after that used. The wreckage from one
 * bad choice made the next one collide too.
 */
var legacyTables = []int{51820, 51821}

/* applySplitRouting makes the split mark route out of iface.
 *
 * Idempotent: it removes any rule it previously added before adding one,
 * because `ip rule add` does not replace and running it twice gives two
 * identical rules. The same mistake nft -f made at 1.33.0, in a different
 * tool.
 */
func applySplitRouting(ctx context.Context, ipBin, iface string, endpoints []string) error {
	return applySplitRoutingFor(ctx, ipBin, 0, iface, endpoints)
}

/* The priorities of a slot's two rules (1.211.0): the first tunnel's are
 * 9999 and 10000, as they were; each tunnel after it has its tunnel rule
 * one up and its local-first rule one down, so every local-first rule is
 * read before every tunnel rule. Two local-first rules say the same thing
 * and do no harm; each tunnel's comes and goes with it. */
func slotPriorities(slot nftsplit.Slot) (mainFirst, rule int) {
	return mainFirstPriority - int(slot), splitPriority + int(slot)
}

// applySplitRoutingFor is applySplitRouting for one tunnel's slot.
func applySplitRoutingFor(ctx context.Context, ipBin string, slot nftsplit.Slot, iface string, endpoints []string) error {
	if ipBin == "" {
		ipBin = "ip"
	}
	mainFirst, rulePrio := slotPriorities(slot)

	// Whatever is there from a previous run, however many there are.
	clearSplitRoutingFor(ctx, ipBin, slot)

	if iface == "" {
		// Nothing to route to. The rule is left off rather than pointing
		// at an interface that does not exist.
		return nil
	}

	table := strconv.Itoa(slot.Table())

	/* The default route first, then the rule that reaches it.
	 *
	 * In that order on purpose: a rule pointing at an empty table sends
	 * marked packets nowhere and they are dropped as unroutable. Filling
	 * the table first means the rule is never live against nothing.
	 */
	if out, err := exec.CommandContext(ctx, ipBin, "route", "replace",
		"default", "dev", iface, "table", table).CombinedOutput(); err != nil {
		return fmt.Errorf("routing marked traffic out %s: %w: %s",
			iface, err, strings.TrimSpace(string(out)))
	}

	/* The tunnel's own far end goes out the UPLINK, not the tunnel.
	 *
	 * With AllowedIPs 0.0.0.0/0 -- which is what most providers hand out
	 * -- this table's default is wg0, so a marked packet addressed to the
	 * VPN server matches it and is routed into the tunnel. That is the
	 * tunnel carrying the packets that build the tunnel.
	 *
	 * True today for a selected device sending anything to the server's
	 * address, and true for EVERYTHING the moment this machine marks its
	 * own traffic -- because its WireGuard packets are exactly packets
	 * addressed to the server. So the exception comes first and both are
	 * safe.
	 *
	 * A more specific route wins over the default regardless of the order
	 * they are added in; added after only because the default must exist
	 * before the rule that reaches this table does.
	 */
	via, dev := defaultVia(ctx, ipBin)
	for _, ep := range endpoints {
		if ep == "" {
			continue
		}
		args := []string{"route", "replace", ep + "/32"}
		if via != "" {
			args = append(args, "via", via)
		}
		if dev != "" {
			args = append(args, "dev", dev)
		}
		args = append(args, "table", table)
		if out, err := exec.CommandContext(ctx, ipBin, args...).CombinedOutput(); err != nil {
			/* Not fatal, and said rather than swallowed: without it the
			 * tunnel may still work -- the server is often reachable by a
			 * route the main table holds -- but if it loops, this line in
			 * the log is the only thing that explains it. */
			return fmt.Errorf("keeping %s off the tunnel: %w: %s",
				ep, err, strings.TrimSpace(string(out)))
		}
	}

	/* Local traffic first, or a selected device can reach the internet
	 * and nothing on its own network. See mainFirstPriority. */
	if out, err := exec.CommandContext(ctx, ipBin, "rule", "add",
		"from", "all", "lookup", "main", "suppress_prefixlength", "0",
		"priority", strconv.Itoa(mainFirst)).CombinedOutput(); err != nil {
		return fmt.Errorf("keeping local traffic local: %w: %s",
			err, strings.TrimSpace(string(out)))
	}

	if out, err := exec.CommandContext(ctx, ipBin, "rule", "add",
		"fwmark", fmt.Sprintf("0x%x", slot.Mark()),
		"table", table,
		"priority", strconv.Itoa(rulePrio)).CombinedOutput(); err != nil {
		return fmt.Errorf("adding the policy rule: %w: %s",
			err, strings.TrimSpace(string(out)))
	}
	return nil
}

/* clearSplitRouting removes the rule and empties the table.
 *
 * Errors are ignored: every one of these means "it was not there", which
 * is the state being asked for. A failure that matters shows up when the
 * add that follows does not work.
 */
func clearSplitRouting(ctx context.Context, ipBin string) {
	clearSplitRoutingFor(ctx, ipBin, 0)
}

// clearSplitRoutingFor is clearSplitRouting for one tunnel's slot.
func clearSplitRoutingFor(ctx context.Context, ipBin string, slot nftsplit.Slot) {
	if ipBin == "" {
		ipBin = "ip"
	}
	table := strconv.Itoa(slot.Table())
	mainFirst, rulePrio := slotPriorities(slot)

	/* Looped, because `ip rule add` run twice leaves two and deleting one
	 * leaves the other. Bounded rather than `for {}`: a delete that keeps
	 * succeeding without removing anything would spin for ever, and this
	 * runs inside a verb somebody is waiting on. */
	for i := 0; i < 8; i++ {
		out, err := exec.CommandContext(ctx, ipBin, "rule", "del",
			"fwmark", fmt.Sprintf("0x%x", slot.Mark()),
			"table", table, "priority", strconv.Itoa(rulePrio)).CombinedOutput()
		if err != nil || strings.Contains(string(out), "No such") {
			break
		}
	}
	/* And the local-first rule, which is only useful beside the other
	 * one. Left behind it would be harmless -- it changes nothing for
	 * unmarked traffic -- but it is this feature's rule and should go
	 * when the feature does. */
	for i := 0; i < 8; i++ {
		out, err := exec.CommandContext(ctx, ipBin, "rule", "del",
			"from", "all", "lookup", "main", "suppress_prefixlength", "0",
			"priority", strconv.Itoa(mainFirst)).CombinedOutput()
		if err != nil || strings.Contains(string(out), "No such") {
			break
		}
	}
	exec.CommandContext(ctx, ipBin, "route", "flush", "table", table).Run()

	/* And the tables older versions of this used.
	 *
	 * 51820 and 51821 were both tried and both collided with wg-quick,
	 * which allocates from 51820 upwards. A machine upgraded through
	 * those versions still holds their routes -- and a stale table at
	 * 51820 is worse than useless: it makes wg-quick think 51820 is taken
	 * and move to 51821, which was the next number this panel used.
	 *
	 * Only safe to flush when the panel is doing the routing, which is
	 * the only time this runs on the apply path: `Table = off` is set
	 * then, so wg-quick owns no table and anything in these is ours.
	 */
	if slot != 0 {
		return // The older tables were only ever the first tunnel's.
	}
	for _, legacy := range legacyTables {
		exec.CommandContext(ctx, ipBin, "route", "flush",
			"table", strconv.Itoa(legacy)).Run()
	}
}

/* splitRoutingState reports what is actually installed, for the page.
 *
 * Read from the kernel rather than from the model: the model says what
 * was asked for, and the question somebody has when traffic is not going
 * where they expect is what is really there.
 */
func splitRoutingState(ctx context.Context, ipBin string) (bool, string) {
	return splitRoutingStateFor(ctx, ipBin, 0)
}

// splitRoutingStateFor is splitRoutingState for one tunnel's slot.
func splitRoutingStateFor(ctx context.Context, ipBin string, slot nftsplit.Slot) (bool, string) {
	if ipBin == "" {
		ipBin = "ip"
	}
	table := strconv.Itoa(slot.Table())

	rules, err := exec.CommandContext(ctx, ipBin, "rule", "show").Output()
	if err != nil {
		return false, ""
	}
	mark := fmt.Sprintf("0x%x", slot.Mark())
	haveRule := false
	for _, line := range strings.Split(string(rules), "\n") {
		f := strings.Fields(line)
		hasMark, hasTable := false, false
		for i, w := range f {
			if w == "fwmark" && i+1 < len(f) && f[i+1] == mark {
				hasMark = true
			}
			if w == "lookup" && i+1 < len(f) && f[i+1] == table {
				hasTable = true
			}
		}
		if hasMark && hasTable {
			haveRule = true
		}
	}

	routes, err := exec.CommandContext(ctx, ipBin, "route", "show",
		"table", table).Output()
	if err != nil {
		return haveRule, ""
	}
	for _, line := range strings.Split(string(routes), "\n") {
		if !strings.HasPrefix(line, "default") {
			continue
		}
		f := strings.Fields(line)
		for i, w := range f {
			if w == "dev" && i+1 < len(f) {
				return haveRule, f[i+1]
			}
		}
	}
	return haveRule, ""
}

/* defaultVia reports the gateway and interface of the main table's
 * default route.
 *
 * Read rather than configured: the uplink's gateway comes from DHCP and
 * changes, and an exception route pointing at yesterday's gateway is an
 * exception that does not work.
 */
func defaultVia(ctx context.Context, ipBin string) (string, string) {
	out, err := exec.CommandContext(ctx, ipBin, "route", "show", "default").Output()
	if err != nil {
		return "", ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] != "default" {
			continue
		}
		var via, dev string
		for i, w := range f {
			if w == "via" && i+1 < len(f) {
				via = f[i+1]
			}
			if w == "dev" && i+1 < len(f) {
				dev = f[i+1]
			}
		}
		return via, dev
	}
	return "", ""
}

/* relaxReversePathFilter lets replies come back down the tunnel.
 *
 * THIS IS WHAT STOPPED A SELECTED DEVICE WORKING, and it is a
 * consequence of policy routing that the panel itself introduced.
 *
 * In strict mode (1) the kernel drops a packet if the route back to its
 * SOURCE does not leave by the interface it arrived on. A reply from the
 * internet arrives on wg0; the router's own route to that address is the
 * default via the uplink, because only MARKED packets use the tunnel
 * table and a reply carries no mark. Source says uplink, packet came
 * from wg0, so the kernel discards it before netfilter runs.
 *
 * tcpdump shows the packet and no firewall counter moves, which is a
 * confusing pair of facts to be handed: the drop happens above the
 * firewall, not in it.
 *
 * Loose mode (2) accepts the packet if the source is reachable by ANY
 * interface, which it is. NOT 0: loose still rejects a source that is
 * unroutable altogether, which is the part worth keeping.
 *
 * Only while split tunnelling is on, and only `all` plus the tunnel --
 * the LAN interface keeps whatever it had, so a spoofed source on the
 * LAN is still treated as it was.
 */
func relaxReversePathFilter(iface string, on bool) error {
	want := "2"
	if !on {
		/* Back to the kernel's own default when the panel is not routing.
		 * 1 rather than whatever it was before: the panel does not know
		 * what it was, and strict is the safer of the two guesses. */
		want = "1"
	}
	paths := []string{"/proc/sys/net/ipv4/conf/all/rp_filter"}
	if iface != "" {
		paths = append(paths, "/proc/sys/net/ipv4/conf/"+iface+"/rp_filter")
	}
	for _, path := range paths {
		if _, err := os.Stat(path); err != nil {
			/* An interface that is not up yet has no directory. Not an
			 * error: `all` covers it until it appears, and this runs
			 * again on the next apply. */
			continue
		}
		if err := os.WriteFile(path, []byte(want+"\n"), 0o644); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}

	/* And for the next boot, beside the forwarding switch this sits with.
	 * A configuration that only works until the power goes out is worse
	 * than one that never worked, because it was tested. */
	const conf = "/etc/sysctl.d/91-panel-split.conf"
	if !on {
		os.Remove(conf)
		return nil
	}
	body := "# Written by the panel. Replies to split-tunnelled clients arrive\n" +
		"# on the tunnel while the route to their source leaves by the uplink,\n" +
		"# which strict reverse-path filtering discards.\n" +
		"net.ipv4.conf.all.rp_filter = 2\n"
	if iface != "" {
		body += "net.ipv4.conf." + iface + ".rp_filter = 2\n"
	}
	if err := os.MkdirAll("/etc/sysctl.d", 0o755); err != nil {
		return nil
	}
	os.WriteFile(conf, []byte(body), 0o644)
	return nil
}

// setRPFilter sets one interface's reverse-path filter, if it is there.
func setRPFilter(iface, val string) {
	path := "/proc/sys/net/ipv4/conf/" + iface + "/rp_filter"
	if _, err := os.Stat(path); err == nil {
		os.WriteFile(path, []byte(val+"\n"), 0o644)
	}
}

/* writeRPConf is relaxReversePathFilter's file for the next boot, naming
 * every tunnel that carries devices (1.211.0): written after each of them
 * has had its say, each of which wrote it naming only itself. */
func writeRPConf(active []string) {
	const conf = "/etc/sysctl.d/91-panel-split.conf"
	if len(active) == 0 {
		os.Remove(conf)
		return
	}
	body := "# Written by the panel. Replies to split-tunnelled clients arrive\n" +
		"# on the tunnel while the route to their source leaves by the uplink,\n" +
		"# which strict reverse-path filtering discards.\n" +
		"net.ipv4.conf.all.rp_filter = 2\n"
	for _, a := range active {
		body += "net.ipv4.conf." + a + ".rp_filter = 2\n"
	}
	if err := os.MkdirAll("/etc/sysctl.d", 0o755); err != nil {
		return
	}
	os.WriteFile(conf, []byte(body), 0o644)
}
