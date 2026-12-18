// Package nftconf owns the panel's model of an nftables(8) ruleset and
// renders it.
//
// The Linux counterpart to internal/pfconf (OpenBSD's, removed), on the same principle: the
// panel generates the whole file, so every string reaching the renderer is a
// potential rule injection, and nothing is rendered before Validate has
// checked it against an allowlist of shapes. That discipline transfers
// directly even though the syntax underneath does not -- nftables has tables,
// chains and sets where pf has an implicit ruleset and tables; this is a
// fresh model shaped for nftables' own grammar, not pfconf's Ruleset
// relabelled.
//
// Scope, stated plainly rather than left to be discovered: this covers the
// filter table only -- input/forward/output chains, a blocklist set, plain
// allow/block rules. NAT (pfconf's NAT/Forward) is not here yet; nftables
// expresses it as a separate "nat" table (prerouting/postrouting chains,
// dnat/masquerade statements) with real differences from pf's translation
// rules worth their own design pass rather than a rushed analogy.
package nftconf

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Version is written into the file so a future panel can recognise what
// generated it.
const Version = 1

var (
	/* An interface name as the kernel allows it: letters, digits, and the
	 * punctuation vlan and wireguard names use. Deliberately not nameRE --
	 * "eth1.20" has a dot and "br-lan" a hyphen, neither of which a bare
	 * identifier permits, and widening nameRE would also widen what is
	 * accepted as a table or set name. 15 characters because that is the
	 * kernel's own IFNAMSIZ limit. */
	ifaceRE = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.@-]{0,14}$`)
	nameRE  = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,31}$`)
	portRE  = regexp.MustCompile(`^[0-9]{1,5}(-[0-9]{1,5})?$`)
	// A label becomes a comment, so it may not contain anything that ends a
	// line or starts one of its own -- nftables comments are also `#` to
	// end of line, so the same constraint pfconf's labelRE enforces applies
	// unchanged.
	macRE   = regexp.MustCompile(`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`)
	uidRE   = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)
	labelRE = regexp.MustCompile(`^[^\r\n]{0,120}$`)
	// An address or CIDR going into a set element or a saddr/daddr match.
	// Deliberately conservative -- digits, dots, colons (for v6), slash and
	// hex letters -- rather than an attempt at a fully correct IP grammar;
	// anything this rejects can still be entered as a set entry by someone
	// willing to be more precise, and anything it accepts is inert if wrong
	// (nft itself will refuse to load a malformed address).
	addrRE = regexp.MustCompile(`^[0-9a-fA-F:.]{1,45}(/[0-9]{1,3})?$`)
)

// Ruleset is the whole of a generated nftables config.
type Ruleset struct {
	Version int `json:"version"`

	// TableName is the inet table everything lives in. "filter" unless a
	// deployment has a reason to name it otherwise.
	TableName string `json:"table_name"`

	// ForwardPolicy is "drop" or "accept" for traffic routed through the
	// machine rather than to or from it. "drop" by default, the same
	// day-zero stance pf's BlockPolicy takes -- a fresh appliance forwards
	// nothing until something (NAT, a LAN rule) says otherwise.
	ForwardPolicy string `json:"forward_policy"`
	LogBlocked    bool   `json:"log_blocked"`

	// Sets are named address sets -- nftables' counterpart to pf's tables --
	// referenced from rules as "@name".
	Sets []Set `json:"sets"`

	Rules []Rule `json:"rules"`

	/* NAT lives in its own table, which is nftables' own arrangement
	 * rather than a choice: a filter table cannot carry nat chains, and a
	 * machine can have both. So "share" and "forward" in the UI are not
	 * filter rules with a different verb -- they are rules in a second
	 * table with different hooks, and modelling them as Rule with an extra
	 * action would have produced a renderer that silently put a
	 * masquerade in a filter chain and a ruleset nft refuses.
	 *
	 * Both still need a filter rule to work. A port forward that is not
	 * also accepted in the forward chain is a packet rewritten and then
	 * dropped -- the commonest way a port forward "does not work" -- so
	 * Validate warns when a Forward has no rule admitting it. */
	NAT []NATRule `json:"nat,omitempty"`

	/* ShareConnection is whether this appliance masquerades its LAN out
	 * of the uplink -- the thing that makes a private network reach the
	 * internet at all.
	 *
	 * A flag rather than a rule in NAT above, and that is the design
	 * decision worth keeping: sharing the connection is what a router
	 * *is*, not a rule somebody composes. There is nothing to get right
	 * about it beyond on or off, and offering it as an authored rule
	 * invites getting the interface wrong -- with the failure being "the
	 * house has no internet", discovered by somebody else in the house.
	 *
	 * The uplink is not stored with it. Which interface is the WAN is a
	 * fact about the machine now, resolved when the ruleset is rendered
	 * (RenderFor), so an appliance whose uplink moves keeps sharing
	 * instead of silently masquerading out of an interface that no longer
	 * exists.
	 *
	 * Pointer so that absent and false are different: a ruleset written
	 * before this existed has no opinion and should get the default (on),
	 * where one explicitly turned off must stay off. */
	ShareConnection *bool `json:"share_connection,omitempty"`

	/* PanelPort and SSHPort are the ports that must keep working, because
	 * they are how somebody fixes a mistake in this ruleset.
	 *
	 * Recorded rather than derived, and this is why: a port forward for
	 * tcp/443 on the uplink rewrites every connection arriving there --
	 * including the one carrying the panel. The rule loads, nft accepts
	 * it, commit-confirm sees a healthy machine (the panel is still
	 * reachable from the LAN), and the person who made the change cannot
	 * get back in from outside. It happened on a real machine.
	 *
	 * DayZero knew these numbers and threw them away, so Validate could
	 * not tell that 443 was special. Now it can.
	 *
	 * Zero means unknown, and nothing is refused -- a ruleset written
	 * before this existed should keep working rather than being rejected
	 * for missing a field.
	 */
	PanelPort int `json:"panel_port,omitempty"`
	SSHPort   int `json:"ssh_port,omitempty"`

	// Custom is rendered verbatim at the end of the filter table's input
	// chain. The same escape hatch pfconf.Ruleset.Custom is: still inside
	// the generated file, still covered by the rollback timer, still
	// checked by `nft -c` before anything is installed.
	Custom string `json:"custom"`

	/* Mode is what kind of ruleset this is (1.96.0): "router" -- the
	 * ruleset the Firewall page edits whole on a router -- or "host", the
	 * base firewall of a device that is not one (see Host). Written into
	 * the rendered file's header, so a broker starting after a change was
	 * rolled back while it was down can tell which one is installed.
	 * Empty is a router ruleset from before there was a choice.
	 *
	 * NEVER FROM JSON (review, 1.96.0): a caller's model saying "host"
	 * made a router's file say it was the base firewall, and the next
	 * start believed it and switched Router off. Only Host sets it. */
	Mode string `json:"-"`
}

// Set is a named, typed address set -- pf's <table>, nftables' set.
type Set struct {
	Name string `json:"name"`
	// Type is nftables' element type: "ipv4_addr", "ipv6_addr". Only these
	// two for now -- a set of ports or of interfaces is a real nftables
	// feature this model does not need yet, since the one set the day-zero
	// ruleset uses (the blocklist) is always addresses.
	Type    string   `json:"type"`
	Entries []string `json:"entries,omitempty"`
}

// Rule is one filter rule.
type Rule struct {
	ID string `json:"id"`
	// Action is "accept", "drop" or "reject" -- nftables' own verbs, used directly
	// rather than translated through pf's "pass"/"block" the way a shared
	// model might, since this ruleset is never rendered as anything but
	// nftables and a borrowed vocabulary would only be one more thing to
	// keep in sync with meanings that do not quite match (pf's "block"
	// defaults to "block drop"; nftables has no equivalent default to get
	// subtly wrong).
	Action string `json:"action"`
	// Chain is "input" (traffic to this machine), "output" (traffic from
	// it), or "forward" (traffic routed through it). nftables makes this
	// explicit where pf infers it from direction and address; naming the
	// chain directly is more verbose and considerably harder to get wrong.
	Chain string `json:"chain"`
	Quick bool   `json:"quick"` // true unless another rule after this one should still be able to match
	Log   bool   `json:"log"`
	// Established matches ct state established,related -- traffic
	// belonging to a connection this machine already opened or accepted.
	// Its own field rather than inferred from Proto/From/To being empty,
	// since "no other match given" and "match established connections"
	// are different rules that happen to both have no address or port.
	Established bool `json:"established,omitempty"`

	/* In and Out are interface matches: iifname and oifname.
	 *
	 * Left out until 1.2.0 with a comment saying so, which made every rule
	 * machine-wide -- "let the house out" could not be said about the LAN
	 * without also saying it about the uplink. A router's rules are mostly
	 * about which side traffic arrived from, so this was the largest thing
	 * missing from the model.
	 *
	 * iifname rather than iif: the name form matches by string at rule
	 * evaluation, so a rule survives an interface that does not exist yet
	 * or is renumbered. iif resolves to an index when the rule is loaded
	 * and fails outright if the interface is absent, which on an appliance
	 * whose wg0 comes and goes is a ruleset that will not load.
	 */
	In  string `json:"in,omitempty"`
	Out string `json:"out,omitempty"`

	Proto string `json:"proto,omitempty"` // tcp, udp, icmp, icmpv6, ""=any
	/* From and To are addresses, CIDRs, a set reference "@name", the word
	 * "self" for this machine's own addresses, or "" for any. A leading
	 * "!" negates: "!10.0.0.0/8" is "anywhere but the house", which is how
	 * a guest network is kept off the LAN and is not expressible any other
	 * way. */
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// Port matches the destination port. Source-port matching is not
	// modelled -- nothing in this panel's rules needs it yet.
	Port  string `json:"port,omitempty"`
	Label string `json:"label,omitempty"`
	/* UID matches the account a packet is sent by (meta skuid), in the
	 * output chain only, and only in the panel's own rules (1.128.3): an
	 * app kept off the network's multicast (HostQuiet). Digits, not a
	 * name, so the rule does not depend on nft resolving it. */
	UID string `json:"uid,omitempty"`
	/* MAC matches the hardware address a packet came from (ether saddr),
	 * in the forward chain only, and only in the panel's own rules
	 * (1.133.0): a device whose internet is paused. */
	MAC string `json:"mac,omitempty"`
}

/* NATRule is a masquerade or a port forward.
 *
 * Two shapes in one type because they are two answers to one question --
 * "what does this machine do to an address as it passes" -- and a page
 * showing them in one table (as the mockup does, as "share" and "forward")
 * would otherwise be joining two lists.
 */
type NATRule struct {
	ID string `json:"id"`
	// Kind is "share" or "forward".
	//
	//   share   -- masquerade: traffic leaving Out gets this machine's
	//              address, which is what makes a private network reach
	//              the internet at all.
	//   forward -- dnat: traffic arriving on In for Port is rewritten to
	//              To (and ToPort if the port changes too).
	//
	// The UI's own words rather than nftables' "masquerade" and "dnat":
	// somebody setting up a home router is thinking "share the connection"
	// and "forward a port", and the panel should not require them to learn
	// which nftables statement that is.
	Kind string `json:"kind"`

	// In and Out are interface matches, as on Rule. A share needs Out
	// (which uplink to leave by); a forward needs In (which side the
	// traffic arrives on).
	In  string `json:"in,omitempty"`
	Out string `json:"out,omitempty"`

	// From narrows a share to one source network, so a guest VLAN can be
	// shared without sharing everything.
	From string `json:"from,omitempty"`

	// Proto, Port, To and ToPort describe a forward: what arrives, and
	// where it goes.
	Proto  string `json:"proto,omitempty"`
	Port   string `json:"port,omitempty"`
	To     string `json:"to,omitempty"`
	ToPort string `json:"to_port,omitempty"`

	/* MAC narrows a forward or a redirect to one device (1.229.0). A
	 * redirect -- the third kind -- sends what arrives on In for Port to
	 * this machine itself, ToPort if given: a paused device's plain-web
	 * requests to the page that asks for more time. */
	MAC string `json:"mac,omitempty"`

	Label string `json:"label,omitempty"`
}

// ValidationError names the field that failed and why.
type ValidationError struct {
	Field string
	Msg   string
}

func (e ValidationError) Error() string { return e.Field + ": " + e.Msg }

// Validate checks every string that will reach the renderer against an
// allowlist of shapes, the same discipline pfconf.Ruleset.Validate uses and
// for the same reason: everything here is about to become configuration for
// the one process standing between this machine and the network attacking
// it, generated from data an HTTP request supplied.
func (rs *Ruleset) Validate() []error {
	var errs []error
	add := func(field, msg string) { errs = append(errs, ValidationError{field, msg}) }

	if rs.TableName == "" {
		rs.TableName = "filter"
	}
	if !nameRE.MatchString(rs.TableName) {
		add("table_name", "must be a bare identifier")
	}
	if rs.ForwardPolicy != "drop" && rs.ForwardPolicy != "accept" {
		add("forward_policy", `must be "drop" or "accept"`)
	}

	seenSet := map[string]bool{}
	for i, s := range rs.Sets {
		field := fmt.Sprintf("sets[%d]", i)
		if !nameRE.MatchString(s.Name) {
			add(field+".name", "must be a bare identifier")
			continue
		}
		if seenSet[s.Name] {
			add(field+".name", "duplicate set name "+s.Name)
		}
		seenSet[s.Name] = true
		if s.Type != "ipv4_addr" && s.Type != "ipv6_addr" {
			add(field+".type", `must be "ipv4_addr" or "ipv6_addr"`)
		}
		for _, e := range s.Entries {
			if !addrRE.MatchString(e) {
				add(field+".entries", "not an address or CIDR: "+e)
			}
		}
	}

	seenID := map[string]bool{}
	for i, r := range rs.Rules {
		field := fmt.Sprintf("rules[%d]", i)
		if !nameRE.MatchString(r.ID) {
			add(field+".id", "must be a bare identifier")
		} else if seenID[r.ID] {
			add(field+".id", "duplicate rule id "+r.ID)
		}
		seenID[r.ID] = true

		/* reject (1.229.0): a paused device is told at once there is no
		 * way through, rather than left to wait out every connection. */
		if r.Action != "accept" && r.Action != "drop" && r.Action != "reject" {
			add(field+".action", `must be "accept", "drop" or "reject"`)
		}
		if r.Chain != "input" && r.Chain != "output" && r.Chain != "forward" {
			add(field+".chain", `must be "input", "output" or "forward"`)
		}
		if r.Proto != "" && r.Proto != "tcp" && r.Proto != "udp" && r.Proto != "icmp" && r.Proto != "icmpv6" {
			add(field+".proto", "unsupported protocol "+r.Proto)
		}
		if r.In != "" && !ifaceRE.MatchString(r.In) {
			add(field+".in", "not an interface name: "+r.In)
		}
		if r.Out != "" && !ifaceRE.MatchString(r.Out) {
			add(field+".out", "not an interface name: "+r.Out)
		}
		if r.From != "" && !validAddrOrSetRef(r.From, seenSet) {
			add(field+".from", "not an address, CIDR, set reference or \"self\": "+r.From)
		}
		if r.To != "" && !validAddrOrSetRef(r.To, seenSet) {
			add(field+".to", "not an address, CIDR, set reference or \"self\": "+r.To)
		}
		if r.Port != "" {
			if !portRE.MatchString(r.Port) {
				add(field+".port", "not a port or port range: "+r.Port)
			}
			if r.Proto != "tcp" && r.Proto != "udp" {
				add(field+".port", "a port requires proto tcp or udp")
			}
		}
		if r.Label != "" && !labelRE.MatchString(r.Label) {
			add(field+".label", "contains a newline or is too long")
		}
		if r.MAC != "" {
			if !macRE.MatchString(r.MAC) {
				add(field+".mac", "not a hardware address: "+r.MAC)
			}
			if r.Chain != "forward" {
				add(field+".mac", "a device is matched only on what it sends through this machine (forward)")
			}
			if !strings.HasPrefix(r.ID, AutoPrefix) {
				add(field+".mac", "only the panel's own rules match a device's hardware address")
			}
		}
		if r.UID != "" {
			if !uidRE.MatchString(r.UID) {
				add(field+".uid", "not an account number: "+r.UID)
			}
			if r.Chain != "output" {
				add(field+".uid", "an account is matched only on what this machine sends (output)")
			}
			if !strings.HasPrefix(r.ID, AutoPrefix) {
				add(field+".uid", "only the panel's own rules match an account")
			}
		}
	}

	/* A blanket drop ordered above the rule that admits the panel.
	 *
	 * Reachable for the first time at 1.56.0, when rules became
	 * reorderable. Until then a new rule was appended, which put it below
	 * the panel rule the day-zero ruleset places near the end, so this
	 * could not be built by accident. Moving one changes that: a drop
	 * lifted above the panel accept ends the session of the person
	 * lifting it, and the panel is how they would undo it.
	 *
	 * Commit-confirm's rollback timer is the real protection and stays
	 * the real protection -- this cannot catch every lockout and is not
	 * trying to. What it catches is the unambiguous one.
	 *
	 * DELIBERATELY ONLY THE BLANKET CASE. A drop that names a source, a
	 * destination or an interface may be exactly what somebody wants
	 * above the panel rule -- blocking one subnet from the panel is a
	 * reasonable thing to configure, and refusing it would be the panel
	 * overruling a decision it has no business having an opinion on. So
	 * the test is a drop with NO narrowing at all: no From, no To, no In,
	 * not established, and either every protocol or tcp on a port range
	 * covering the panel's. That rule locks out everybody from
	 * everywhere, which nobody means.
	 *
	 * The day-zero blocklist drop is exempt for free: it carries
	 * From "@panel_blocklist", so it is narrowed and never matches this.
	 *
	 * PanelPort zero means unknown -- a ruleset written before the field
	 * existed -- and nothing is refused, on the same reasoning as the NAT
	 * check below.
	 */
	if rs.PanelPort > 0 {
		panelAt := -1
		for i, r := range rs.Rules {
			if r.Chain == "input" && r.Action == "accept" &&
				r.Proto == "tcp" && r.Port == fmt.Sprint(rs.PanelPort) {
				panelAt = i
				break
			}
		}
		if panelAt >= 0 {
			for i := 0; i < panelAt; i++ {
				r := rs.Rules[i]
				if r.Chain != "input" || r.Action != "drop" {
					continue
				}
				if r.From != "" || r.To != "" || r.In != "" || r.Established {
					continue
				}
				if r.Proto != "" && r.Proto != "tcp" {
					continue
				}
				if r.Proto == "tcp" && !portRangeCovers(r.Port, rs.PanelPort) {
					continue
				}
				add(fmt.Sprintf("rules[%d]", i), fmt.Sprintf(
					"this drop matches everything and sits above the rule "+
						"admitting the panel on port %d, so loading it would "+
						"end your session with no way back in", rs.PanelPort))
			}
		}
	}

	/* NAT, and the one cross-check worth making.
	 *
	 * A port forward rewrites a destination and then relies on the filter
	 * table to let the rewritten packet through. Forget the filter rule
	 * and the packet is dnat'd and dropped -- which looks exactly like the
	 * forward not working, gives no error anywhere, and is the commonest
	 * way this feature is got wrong. So a Forward with nothing in the
	 * forward chain admitting it is reported. */
	forwardChainAccepts := func(n NATRule) bool {
		for _, r := range rs.Rules {
			if r.Chain != "forward" || r.Action != "accept" {
				continue
			}
			// A rule naming the target, or one broad enough to cover it.
			if r.To == "" || r.To == n.To {
				return true
			}
		}
		return false
	}

	seenNAT := map[string]bool{}
	for i, n := range rs.NAT {
		field := fmt.Sprintf("nat[%d]", i)
		if !nameRE.MatchString(n.ID) {
			add(field+".id", "must be a bare identifier")
		} else if seenNAT[n.ID] {
			add(field+".id", "duplicate nat rule id "+n.ID)
		}
		seenNAT[n.ID] = true

		if n.In != "" && !ifaceRE.MatchString(n.In) {
			add(field+".in", "not an interface name: "+n.In)
		}
		if n.Out != "" && !ifaceRE.MatchString(n.Out) {
			add(field+".out", "not an interface name: "+n.Out)
		}
		if n.Label != "" && !labelRE.MatchString(n.Label) {
			add(field+".label", "contains a newline or is too long")
		}

		switch n.Kind {
		case "share":
			/* Without an uplink to leave by, a masquerade rewrites
			 * everything leaving the machine including traffic to the LAN,
			 * which breaks the LAN in a way that is hard to attribute. */
			if n.Out == "" {
				add(field+".out", "a share needs the interface to leave by")
			}
			if n.From != "" && !validAddrOrSetRef(n.From, seenSet) {
				add(field+".from", "not an address or CIDR: "+n.From)
			}
			if n.To != "" || n.Port != "" {
				add(field+".kind", "a share does not take a destination or port")
			}
		case "forward":
			if n.To == "" {
				add(field+".to", "a forward needs somewhere to send it")
			} else if !addrRE.MatchString(n.To) {
				add(field+".to", "not an address: "+n.To)
			}
			if n.Proto != "tcp" && n.Proto != "udp" {
				add(field+".proto", "a forward needs proto tcp or udp")
			}
			if n.Port == "" {
				add(field+".port", "a forward needs a port to listen on")
			} else if !portRE.MatchString(n.Port) {
				add(field+".port", "not a port or port range: "+n.Port)
			}
			if n.ToPort != "" && !portRE.MatchString(n.ToPort) {
				add(field+".to_port", "not a port or port range: "+n.ToPort)
			}
			/* A forward must not swallow the panel or ssh.
			 *
			 * This is the rule that would have prevented a real lockout.
			 * A dnat on the uplink for tcp/443 rewrites every connection
			 * arriving there, including the one carrying the panel -- and
			 * nothing else notices: nft accepts the rule, the ruleset
			 * loads, and commit-confirm sees a machine that is still
			 * answering on the LAN. The person who made the change is
			 * simply locked out from outside, with a confirmed ruleset
			 * and no rollback pending.
			 *
			 * Refused rather than warned about. A warning on this would
			 * be read past: the whole point of forwarding a port is that
			 * you want traffic on it to go somewhere else, so "are you
			 * sure" sounds like a yes. Somebody who genuinely wants the
			 * panel on a different port should move the panel, which is
			 * a deliberate act with its own consequences, rather than
			 * redirect it out from under themselves.
			 *
			 * Only when the incoming interface could carry
			 * administration: a forward between two internal networks
			 * does not take the uplink away. Since In is what a forward
			 * arrives on and an empty In means every interface, an empty
			 * In is the dangerous case too.
			 */
			if rs.PanelPort > 0 && n.Proto == "tcp" && n.Port == fmt.Sprint(rs.PanelPort) {
				add(field+".port", fmt.Sprintf(
					"tcp/%d is how this panel is reached; forwarding it would "+
						"redirect the panel itself and lock you out", rs.PanelPort))
			}
			if rs.SSHPort > 0 && n.Proto == "tcp" && n.Port == fmt.Sprint(rs.SSHPort) {
				add(field+".port", fmt.Sprintf(
					"tcp/%d is this machine's ssh port; forwarding it would "+
						"redirect your own way back in", rs.SSHPort))
			}

			if n.To != "" && !forwardChainAccepts(n) {
				add(field+".to", "nothing in the forward chain accepts traffic to "+
					n.To+", so this would rewrite the packet and then drop it")
			}
		case "redirect":
			if n.In == "" {
				add(field+".in", "a redirect needs the interface it arrives on")
			}
			if n.To != "" || n.From != "" || n.Out != "" {
				add(field+".kind", "a redirect goes to this machine and takes no addresses")
			}
			if n.Proto != "tcp" && n.Proto != "udp" {
				add(field+".proto", "a redirect needs proto tcp or udp")
			}
			if !portRE.MatchString(n.Port) {
				add(field+".port", "not a port or port range: "+n.Port)
			}
			if n.ToPort != "" && !portRE.MatchString(n.ToPort) {
				add(field+".to_port", "not a port or port range: "+n.ToPort)
			}
		default:
			add(field+".kind", `must be "share", "forward" or "redirect"`)
		}
		if n.MAC != "" && !macRE.MatchString(n.MAC) {
			add(field+".mac", "not a hardware address: "+n.MAC)
		}
	}

	if rs.Custom != "" {
		for _, line := range strings.Split(rs.Custom, "\n") {
			if strings.Contains(line, "\r") {
				add("custom", "must not contain a carriage return")
				break
			}
		}
		/* No include, anywhere in it (1.92.1). nft reads the named file
		 * and, when it does not parse, prints its lines in the error --
		 * which the check returns to the page. `include "/etc/shadow"` in
		 * a custom rule was a way to read any file on the machine for
		 * somebody allowed to edit the firewall. Measured on nft 1.0.9:
		 * it works inside a chain too. Refused as a word, not a
		 * statement, so no quoting or spacing gets it past. */
		if includeRE.MatchString(rs.Custom) {
			add("custom", "must not include another file")
		}
	}

	return errs
}

var includeRE = regexp.MustCompile(`(?i)include`)

func validAddrOrSetRef(s string, sets map[string]bool) bool {
	/* Negation is stripped before anything else, so "!10.0.0.0/8" is
	 * checked as an address rather than rejected as a malformed one. A
	 * bare "!" is not negating anything and falls through to the address
	 * check, which refuses it. */
	s = strings.TrimPrefix(s, "!")
	if strings.HasPrefix(s, "@") {
		return sets[strings.TrimPrefix(s, "@")]
	}
	if s == "any" {
		return true
	}
	/* "self" is this machine's own addresses, which nftables does not have
	 * a keyword for -- the renderer turns it into `fib daddr type local`.
	 * Named here because "to: self" is how somebody says "traffic to this
	 * box" and the alternative is enumerating addresses that change. */
	if s == "self" {
		return true
	}
	return addrRE.MatchString(s)
}

// SharesConnection reports whether this ruleset masquerades its LAN out of
// the uplink, defaulting to true.
//
// True by default because an appliance that does not share its connection
// is a router that does not route: every model written before the flag
// existed, and every one that simply does not mention it, means "yes,
// behave like a router".
func (rs *Ruleset) SharesConnection() bool {
	return rs.ShareConnection == nil || *rs.ShareConnection
}

/* portRangeCovers reports whether a Port field matches the given port.
 *
 * "" is every port. "443" is one. "1-1024" is a range, which portRE already
 * allows and nothing else in this package had a reason to interpret until
 * the panel-lockout check needed to know whether a drop covers the panel.
 *
 * Anything unparseable is treated as covering, which is the safe direction
 * for a check whose job is to refuse: a malformed range means the answer is
 * unknown, and the alternative is quietly permitting a rule that may lock
 * somebody out. portRE has already rejected genuinely malformed values by
 * the time this runs, so this is the belt on top of the braces.
 */
func portRangeCovers(port string, want int) bool {
	if port == "" {
		return true
	}
	lo, hi, found := strings.Cut(port, "-")
	if !found {
		n, err := strconv.Atoi(port)
		if err != nil {
			return true
		}
		return n == want
	}
	a, err1 := strconv.Atoi(lo)
	b, err2 := strconv.Atoi(hi)
	if err1 != nil || err2 != nil {
		return true
	}
	return want >= a && want <= b
}
