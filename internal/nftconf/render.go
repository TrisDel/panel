package nftconf

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

/* counterName is the nftables identifier for one rule's hit counter.
 *
 * Prefixed so a person reading `nft list ruleset` on their own machine can
 * see what put it there, and so it cannot collide with a counter somebody
 * else defined. Rule ids are already bare identifiers (nameRE), so nothing
 * needs escaping.
 */
func counterName(ruleID string) string { return counterPrefix + ruleID }

const counterPrefix = "panel_rule_"

/* RuleIDFromCounter reverses counterName, for a caller reading counters
 * back out of the kernel.
 *
 * Exported because the broker reads them and the mangling belongs here, with
 * the code that wrote it -- a second copy in the verb would be a second
 * place to change if the prefix ever did. Returns false for a counter this
 * package did not create, which includes internal/nftacct's per-device
 * counters: they live in their own table, but a caller listing counters
 * without a table filter would see both.
 */
func RuleIDFromCounter(name string) (string, bool) {
	if !strings.HasPrefix(name, counterPrefix) {
		return "", false
	}
	return strings.TrimPrefix(name, counterPrefix), true
}

// NATTableName is the table NAT rules live in. Separate from the filter
// table because nftables does not allow nat chains in a filter table.
const NATTableName = "nat"

// ErrInvalid is returned when the model would not render safely.
var ErrInvalid = errors.New("nftconf: ruleset is not valid")

// Render produces a complete nftables config, suitable for `nft -f`.
//
// No checksum, no drift detection: panel owns this file outright, on an
// appliance panel owns outright, and does not check whether a hand edit
// happened between one write and the next -- there is no "hand edit" this
// is meant to survive. pfconf's Checksum/Unmodified mechanism existed for a
// different product shape, where panel might be installed onto a machine
// somebody was already administering by hand; that shape is gone. Rendered
// output is simply installed, every time, and whatever was there before is
// simply replaced.
//
// Rule order within a chain matters here the same way it does in pf, for a
// related but not identical reason: nftables stops evaluating a chain the
// moment a rule with a terminal verdict (accept, drop) matches, so a rule
// meant to override a later one has to come first. Every rule in this model
// carries a terminal verdict (Action is always "accept" or "drop"), which
// means nftables' own evaluation is inherently "quick" here -- there is no
// rule in this model a later one can still override after it matches. The
// Quick field is kept on Rule anyway, both for parity with pfconf's model
// and because a future rule type without a terminal verdict (a counter-only
// rule, say) would need it to mean something again.
/* RenderFor renders with the machine's current uplink supplied.
 *
 * Separate from Render rather than a changed signature, because most
 * callers -- tests, the default ruleset, anything checking a candidate --
 * have no uplink to give and do not need one. The share rule is the only
 * thing that wants it.
 *
 * wan empty means the uplink is not known. The share rule is then omitted
 * rather than guessed at: masquerading out of the wrong interface sends
 * the LAN's traffic somewhere it will not come back from, and a router
 * that is briefly not sharing is a recoverable state that says so on the
 * page. This is the same reasoning as leaving DHCP closed when lan_iface
 * is unset (1.2.2) -- when the machine does not know which side is which,
 * doing nothing is the only safe answer.
 */
/* RenderFor adds the sharing rules for the ways off this machine.
 *
 * `exits` is every interface a LAN packet may leave by -- the uplink,
 * and any tunnel. Variadic so the existing callers that pass one still
 * compile and mean the same thing.
 */
func (rs *Ruleset) RenderFor(now time.Time, exits ...string) (string, error) {
	rs = rs.withMDNS()
	wan := ""
	if len(exits) > 0 {
		wan = exits[0]
	}
	if !rs.SharesConnection() || wan == "" {
		return rs.Render(now)
	}

	/* Derived here rather than stored, so it is always the current uplink.
	 * Copied rather than appended to the caller's slice: rendering must
	 * not mutate the model it was handed, or the stored ruleset would
	 * gain a rule nobody wrote. */
	withShare := *rs
	withShare.NAT = make([]NATRule, 0, len(rs.NAT)+1)
	withShare.NAT = append(withShare.NAT, rs.NAT...)
	withShare.NAT = append(withShare.NAT, NATRule{
		ID:    "share_uplink",
		Kind:  "share",
		Out:   wan,
		Label: "Private addresses go out as the uplink address.",
	})

	/* And out of every tunnel, for the same reason.
	 *
	 * A LAN client's packet to the far end of a tunnel is routed out wg0
	 * with its own 192.168.x.x source. The route is right and the forward
	 * chain accepts it; the far end simply has no way to reply, because
	 * it has never heard of that network. The ping leaves and nothing
	 * comes back -- found on a real machine, where adding this rule by
	 * hand fixed it immediately.
	 *
	 * Masquerading out of the uplink has never been controversial. A
	 * tunnel is another way off this box and the reasoning does not
	 * change because the interface is virtual.
	 *
	 * What this DOES cost: the far end sees one address instead of each
	 * client's own, so it cannot tell devices apart or filter per device.
	 * Somebody who needs that routes 192.168.x.0/24 through the tunnel
	 * instead, which needs the other end's cooperation and is a different
	 * feature.
	 */
	for i, exit := range exits[1:] {
		if exit == "" || exit == wan {
			continue
		}
		withShare.NAT = append(withShare.NAT, NATRule{
			ID:    fmt.Sprintf("share_tunnel_%d", i),
			Kind:  "share",
			Out:   exit,
			Label: "Private addresses go out as this machine's " + exit + " address.",
		})
	}
	return withShare.Render(now)
}

func (rs *Ruleset) Render(now time.Time) (string, error) {
	if errs := rs.Validate(); len(errs) > 0 {
		msgs := make([]string, 0, len(errs))
		for _, e := range errs {
			msgs = append(msgs, e.Error())
		}
		return "", fmt.Errorf("%w: %s", ErrInvalid, strings.Join(msgs, "; "))
	}
	return rs.renderBody(now), nil
}

func (rs *Ruleset) renderBody(now time.Time) string {
	var b strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }

	p("#!/usr/sbin/nft -f")
	p("# generated by the panel, version %d, %s", rs.Version, now.UTC().Format(time.RFC3339))
	// One of two words, never the model's text (a newline in it would be a
	// line of the file; render_only_test tries every string field).
	mode := "router"
	if rs.Mode == "host" {
		mode = "host"
	}
	p("# panel-mode: %s", mode)
	p("")

	/* Replace these tables, do not add to them.
	 *
	 * `nft -f` APPENDS. Without this, every load stacked another copy of
	 * every rule onto the ones already in the kernel -- a real machine
	 * had seven identical masquerade rules after seven commits:
	 *
	 *   chain postrouting {
	 *     oifname "eth0" masquerade
	 *     oifname "eth0" masquerade
	 *     ... x7
	 *   }
	 *
	 * Seven masquerades are harmless in themselves; the first matches.
	 * What is not harmless is that a rule REMOVED from the model stayed
	 * in the kernel for ever, because nothing ever took it out. Turning a
	 * port forward off left it forwarding. The file said one thing and
	 * the kernel did another, and the firewall page reads the file.
	 *
	 * `delete table` rather than `flush ruleset`: flushing the ruleset
	 * would take out tables belonging to anything else on the machine --
	 * docker, kube-proxy, an admin's own -- which is not the panel's to
	 * do. `table ... {}` first so the delete cannot fail on a machine
	 * where the table does not exist yet; nft has no delete-if-exists.
	 */
	p("# Declared-then-deleted so a first load has something to delete:")
	p("# nft has no delete-if-exists, and a delete of a missing table is an")
	p("# error that would abort the whole file.")
	p("table inet %s { }", rs.TableName)
	p("delete table inet %s", rs.TableName)
	p("table inet %s { }", NATTableName)
	p("delete table inet %s", NATTableName)
	p("")
	p("table inet %s {", rs.TableName)

	/* Counters declared before the chains that name them. nftables
	 * requires a named counter to exist before a rule references it, and
	 * within one `nft -f` file that means textually earlier. */
	for _, r := range rs.Rules {
		p("\tcounter %s {}", counterName(r.ID))
	}
	if len(rs.Rules) > 0 {
		p("")
	}

	for _, s := range rs.Sets {
		p("\tset %s {", s.Name)
		p("\t\ttype %s", s.Type)
		p("\t\tflags interval")
		if len(s.Entries) > 0 {
			p("\t\telements = { %s }", strings.Join(s.Entries, ", "))
		}
		p("\t}")
		p("")
	}

	/* Only building the lookup here -- the sets themselves were emitted
	 * above. An earlier version of this function declared every counter
	 * and every set twice, because this block was added alongside the one
	 * above rather than instead of it. `nft -c` accepts a duplicate
	 * counter declaration, so the output loaded and nothing complained;
	 * it was visible only by reading the rendered file. */
	setType := make(map[string]string, len(rs.Sets))
	for _, s := range rs.Sets {
		setType[s.Name] = s.Type
	}

	rs.renderChain(&b, "input", "policy drop;", now, setType)
	rs.renderChain(&b, "forward", "policy "+rs.ForwardPolicy+";", now, setType)
	rs.renderChain(&b, "output", "policy accept;", now, setType)

	p("}")

	/* The nat table, when there is any.
	 *
	 * Its own table because nftables requires it -- a filter table cannot
	 * hold nat chains. Written only when there are rules for it: an empty
	 * nat table with two empty chains is inert, but it appears in `nft
	 * list ruleset` and on the firewall page's "tables loaded" count, and
	 * a machine doing no NAT should look like it.
	 *
	 * Priorities are nftables' documented ones for these hooks: dstnat
	 * (-100) before filter so a forwarded packet is rewritten before the
	 * filter chain decides about it, and srcnat (100) after, so a
	 * masquerade applies to what survived.
	 */
	if len(rs.NAT) > 0 {
		p("")
		p("table inet %s {", NATTableName)
		var pre, post []NATRule
		for _, n := range rs.NAT {
			if n.Kind == "forward" || n.Kind == "redirect" {
				pre = append(pre, n)
			} else {
				post = append(post, n)
			}
		}

		p("\tchain prerouting {")
		p("\t\ttype nat hook prerouting priority dstnat; policy accept;")
		for _, n := range pre {
			if n.Label != "" {
				p("\t\t# %s", n.Label)
			}
			p("\t\t%s", n.render())
		}
		p("\t}")
		p("")
		p("\tchain postrouting {")
		p("\t\ttype nat hook postrouting priority srcnat; policy accept;")
		for _, n := range post {
			if n.Label != "" {
				p("\t\t# %s", n.Label)
			}
			p("\t\t%s", n.render())
		}
		p("\t}")
		p("}")
	}

	if rs.Custom != "" {
		p("")
		p("# --- your rules ------------------------------------------------------------")
		p("# nft -c checks this file whole, including everything below this line, before")
		p("# any of it reaches the machine, and it is covered by the same rollback timer")
		p("# as everything the panel generated above.")
		p("%s", rs.Custom)
	}

	return b.String()
}

func (rs *Ruleset) renderChain(b *strings.Builder, name, policy string, now time.Time, setType map[string]string) {
	fmt.Fprintf(b, "\tchain %s {\n", name)
	fmt.Fprintf(b, "\t\ttype filter hook %s priority 0; %s\n", name, policy)

	any := false
	for _, r := range rs.Rules {
		if r.Chain != name {
			continue
		}
		any = true
		fmt.Fprintf(b, "\n")
		if r.Label != "" {
			fmt.Fprintf(b, "\t\t# %s\n", r.Label)
		}
		fmt.Fprintf(b, "\t\t%s\n", r.renderMatch(setType))
	}
	if !any {
		fmt.Fprintf(b, "\n")
	}
	fmt.Fprintf(b, "\t}\n\n")
}

// renderMatch renders everything but the leading tab: the match expression,
// an optional log statement, and the terminal verdict. setType maps a set's
// name to its element type, so a reference to it (From/To starting with
// "@") renders with the right IP family -- ip vs ip6 -- rather than
// assuming ip for every set the way a first pass at this did, which was
// silently wrong for anything typed ipv6_addr.
func (r *Rule) renderMatch(setType map[string]string) string {
	var parts []string

	/* Interfaces first, because that is the cheapest match to fail on and
	 * nftables evaluates a rule's expressions left to right. A rule scoped
	 * to one interface should reject traffic from every other one before
	 * looking at addresses or ports. */
	if r.In != "" {
		parts = append(parts, `iifname "`+r.In+`"`)
	}
	if r.Out != "" {
		parts = append(parts, `oifname "`+r.Out+`"`)
	}

	if r.MAC != "" {
		parts = append(parts, "ether saddr "+r.MAC)
	}
	if r.UID != "" {
		parts = append(parts, "meta skuid "+r.UID)
	}
	if r.Established {
		parts = append(parts, "ct state established,related")
	}
	/* unconstrained(), not != "".
	 *
	 * Validation accepts "any" as an address (it is how somebody says "no
	 * constraint" and the page shows it in every empty cell), and
	 * addrMatch has no case for it -- so a rule with To: "any" rendered
	 * `ip daddr any`, which nft tries to resolve as a hostname and
	 * refuses: "Could not resolve hostname: Name does not resolve". A
	 * value the validator called legal and the renderer could not emit.
	 *
	 * Reported from a real machine, where adding a rule through the drawer
	 * failed at check with exactly that message. The drawer sends the
	 * fields as typed and "any" is a word a person may reasonably type
	 * into an address box, so refusing it in validation would be the wrong
	 * fix -- it means something, and what it means is "omit this clause". */
	if unconstrained(r.From) {
		parts = append(parts, addrMatch("saddr", r.From, setType))
	}
	if unconstrained(r.To) {
		parts = append(parts, addrMatch("daddr", r.To, setType))
	}
	switch r.Proto {
	case "tcp", "udp":
		parts = append(parts, r.Proto)
		if r.Port != "" {
			// portRE already only accepts "NNNNN" or "NNNNN-NNNNN", and
			// nft's own range syntax is exactly "low-high" -- nothing to
			// translate.
			parts = append(parts, "dport", r.Port)
		}
	case "icmp":
		parts = append(parts, "icmp type echo-request")
	case "icmpv6":
		parts = append(parts, "icmpv6 type { echo-request, nd-neighbor-solicit, nd-neighbor-advert, nd-router-solicit, nd-router-advert }")
	}

	if r.Log {
		parts = append(parts, fmt.Sprintf(`log prefix "panel/%s: "`, r.ID))
	}

	/* A named counter per rule, which is what the Hits column reads.
	 *
	 * Named rather than anonymous: an anonymous `counter` counts but
	 * cannot be read back by rule, so the page would have a number per
	 * rule in the kernel and no way to say which rule it belonged to.
	 * Named counters are addressable -- `nft -j list counters` returns
	 * them with their names, the same mechanism internal/nftacct uses for
	 * per-device traffic.
	 *
	 * Before the verdict, because a terminal verdict ends evaluation: a
	 * counter after `accept` never increments.
	 *
	 * Not optional. A rule without one is a blank cell in a column every
	 * other row fills, and the cost is a counter per rule -- which is what
	 * nftables counters are for. */
	parts = append(parts, "counter name "+strconv.Quote(counterName(r.ID)))

	parts = append(parts, r.Action)

	if len(parts) == 1 {
		// Nothing matched -- accept/drop everything in this chain. A real
		// rule (the day-zero ruleset has none like this; a hand-built one
		// might for a "block everything else" catch-all, though nft's own
		// chain policy already covers that case more simply).
		return r.Action
	}
	return strings.Join(parts, " ")
}

// addrMatch renders a From/To value: a bare address/CIDR becomes an ip
// saddr/daddr match; a "@set" reference becomes a set membership test. IPv6
// is detected by the presence of a colon, the same test everything else in
// this codebase that has to tell v4 from v6 apart uses.
// unconstrained reports whether an address field asks for a match at all.
//
// Empty and "any" are the same statement -- "do not narrow by address" --
// and both must produce no clause rather than a clause matching the literal
// string. Anything else is a real constraint.
func unconstrained(val string) bool {
	return val != "" && val != "any"
}

func addrMatch(dir, val string, setType map[string]string) string {
	/* Negation, stripped here and re-applied as nft's own "!=" operator.
	 * "!10.0.0.0/8" means "anywhere but the house" -- how a guest network
	 * is kept off the LAN, and not sayable any other way: a rule listing
	 * every address that is not the LAN is a rule nobody can maintain. */
	op := " "
	if strings.HasPrefix(val, "!") {
		val = strings.TrimPrefix(val, "!")
		op = " != "
	}

	/* "self" is this machine's own addresses. nftables has no keyword, but
	 * fib does the lookup the kernel would do anyway: "is this address one
	 * of mine". The alternative is enumerating addresses, which changes
	 * whenever DHCP renews the uplink. Only meaningful for a destination;
	 * validation allows it either way and this renders the source form as
	 * the same lookup, which is what "from self" means -- traffic this
	 * machine originated. */
	if val == "self" {
		kind := "daddr"
		if dir == "saddr" {
			kind = "saddr"
		}
		if op == " != " {
			return "fib " + kind + " type != local"
		}
		return "fib " + kind + " type local"
	}

	if strings.HasPrefix(val, "@") {
		family := "ip"
		if setType[strings.TrimPrefix(val, "@")] == "ipv6_addr" {
			family = "ip6"
		}
		return family + " " + dir + op + val
	}
	if strings.Contains(val, ":") {
		return "ip6 " + dir + op + val
	}
	return "ip " + dir + op + val
}

// render turns one NAT rule into an nftables statement.
func (n *NATRule) render() string {
	var parts []string
	if n.In != "" {
		parts = append(parts, `iifname "`+n.In+`"`)
	}
	if n.Out != "" {
		parts = append(parts, `oifname "`+n.Out+`"`)
	}

	/* One device, by its hardware address (1.229.0): a paused device's
	 * plain-web requests sent to the panel. */
	if n.MAC != "" {
		parts = append(parts, "ether saddr "+n.MAC)
	}

	switch n.Kind {
	case "redirect":
		/* redirect: to this machine, at the address of the interface it
		 * arrived on, so no address has to be written in and none goes
		 * stale. */
		parts = append(parts, n.Proto, "dport", n.Port)
		if n.ToPort != "" {
			parts = append(parts, "redirect to :"+n.ToPort)
		} else {
			parts = append(parts, "redirect")
		}
	case "forward":
		if unconstrained(n.From) {
			parts = append(parts, addrMatch("saddr", n.From, nil))
		}
		parts = append(parts, n.Proto, "dport", n.Port)
		/* dnat to ADDR:PORT when the port changes, ADDR when it does not.
		 * Writing "dnat to ADDR:" with an empty port is a syntax error, and
		 * writing the original port back is the same thing more verbosely
		 * -- and wrong the day somebody changes Port and not ToPort. */
		/* "dnat ip to" rather than "dnat to".
		 *
		 * In an inet table nft refuses the bare form: "specify `dnat ip'
		 * or `dnat ip6' in inet table to disambiguate". The table handles
		 * both families, so the statement has to say which one the
		 * rewritten address belongs to -- and it cannot be inferred,
		 * because the rule might match v4 and v6 traffic alike. Caught by
		 * nft itself; everything else in this ruleset loaded first time.
		 */
		fam := "ip"
		if strings.Contains(n.To, ":") {
			fam = "ip6"
		}
		if n.ToPort != "" {
			parts = append(parts, "dnat "+fam+" to "+n.To+":"+n.ToPort)
		} else {
			parts = append(parts, "dnat "+fam+" to "+n.To)
		}
	case "share":
		if unconstrained(n.From) {
			parts = append(parts, addrMatch("saddr", n.From, nil))
		}
		/* masquerade, not "snat to ADDR": an uplink's address comes from
		 * DHCP and changes, and masquerade asks the kernel what it
		 * currently is. snat would need the ruleset rewritten on every
		 * lease renewal. */
		parts = append(parts, "masquerade")
	}

	return strings.Join(parts, " ")
}

/* MDNSRule lets other panels find this one (1.101.0; design/appliances.md,
 * decision 32: mDNS, 5353/udp, open on the local side). Only packets to
 * the mDNS group, which no router forwards: the local side by what it is.
 * The panel's own responder does not answer on a router's uplink. */
func MDNSRule() Rule {
	return Rule{ID: "auto_mdns", Action: "accept", Chain: "input", Proto: "udp", Port: "5353",
		To: "224.0.0.251", Label: "mDNS, so the other panels on this network can find this one"}
}

/* withMDNS is a router's ruleset with the mDNS rule, derived at render as
 * the sharing rules are: not in the stored model, so the Firewall page's
 * rules are the person's own, and a router from before 1.101.0 has it
 * without its model being touched.
 *
 * On the LAN interface only -- the one the panel itself is open on -- so a
 * router does not start accepting mDNS from its uplink for anything else
 * on the machine that listens for it; and after the blocklist, so a
 * blocked address is blocked for this too. No LAN named, no rule: there is
 * no local side to be found on. */
func (rs *Ruleset) withMDNS() *Ruleset {
	lan := ""
	at := 0
	for i, r := range rs.Rules {
		switch r.ID {
		case "auto_mdns":
			return rs
		case "panel", "dhcp":
			if lan == "" {
				lan = r.In
			}
		case "established", "loopback", "blocklist":
			at = i + 1
		}
	}
	if lan == "" {
		return rs
	}
	m := MDNSRule()
	m.In = lan
	c := *rs
	c.Rules = append(append(append([]Rule{}, rs.Rules[:at]...), m), rs.Rules[at:]...)
	return &c
}
