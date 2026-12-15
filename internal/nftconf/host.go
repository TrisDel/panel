package nftconf

import (
	"fmt"
	"strings"
)

/* The base firewall of a device that is not a router (1.96.0; design/
 * appliances.md, decisions 3, 5 and 9).
 *
 * Nothing to configure. It protects this machine only -- no forwarding,
 * no NAT -- and lets in what is switched on: the panel (and 80, which only
 * redirects to it), SSH and ping, on every interface, and the ports the
 * enabled modules declare. With the Firewall module on, the person's own
 * rules follow; AFTER the automatic ones, so no rule of theirs can close
 * the panel or SSH (decision 5).
 *
 * The automatic rules are not in any stored model: they are made here,
 * from what is enabled, every time the ruleset is rendered. Their ids start
 * "auto_", which a person's rule may not use.
 */

// HostService is a port an enabled module declares (its manifest's
// `provides`).
type HostService struct {
	Name, Proto, Port, Scope, Module string
}

// AutoPrefix starts the id of every automatic rule.
const AutoPrefix = "auto_"

/* Host is the base ruleset: the automatic rules, then custom, with no
 * subnets known (see HostWith). */
func Host(panelPort, sshPort int, services []HostService, custom []Rule) (rs *Ruleset, skipped []string) {
	return HostWith(panelPort, sshPort, services, custom, nil)
}

/* HostWith is the base ruleset: the automatic rules, then custom.
 *
 * A service with scope "local" is opened to subnets, the machine's own
 * networks (1.108.0; local.go). With none known it is left CLOSED, and
 * returned in skipped: closed is the side a firewall should err on. */
func HostWith(panelPort, sshPort int, services []HostService, custom []Rule, subnets []string) (rs *Ruleset, skipped []string) {
	if panelPort == 0 {
		panelPort = 443
	}
	if sshPort == 0 {
		sshPort = 22
	}
	f := false
	auto := []Rule{
		{ID: "auto_established", Action: "accept", Chain: "input", Quick: true, Established: true,
			Label: "replies to connections this machine opened or accepted"},
		{ID: "auto_loopback", Action: "accept", Chain: "input", Quick: true, From: "127.0.0.0/8",
			Label: "the machine talking to itself"},
		{ID: "auto_blocklist", Action: "drop", Chain: "input", Quick: true, Log: true, From: "@panel_blocklist",
			Label: "blocked addresses, before anything below can let them in"},
		{ID: "auto_ssh", Action: "accept", Chain: "input", Proto: "tcp", Port: fmt.Sprint(sshPort),
			Label: "secure shell, on every interface"},
		{ID: "auto_panel", Action: "accept", Chain: "input", Proto: "tcp", Port: fmt.Sprint(panelPort),
			Label: "the panel itself, on every interface"},
		{ID: "auto_panel_redirect", Action: "accept", Chain: "input", Proto: "tcp", Port: "80",
			Label: "the http redirect to the panel"},
		{ID: "auto_icmp", Action: "accept", Chain: "input", Proto: "icmp",
			Label: "ping, so the machine can be diagnosed"},
		// Other panels finding this one (1.101.0).
		MDNSRule(),
		{ID: "auto_icmp6", Action: "accept", Chain: "input", Proto: "icmpv6",
			Label: "IPv6 ping and neighbour discovery"},
		/* Replies go out whatever the person's own output rules say
		 * (review M5): a drop in the output chain would otherwise take the
		 * panel's and SSH's answers with it. */
		{ID: "auto_established_out", Action: "accept", Chain: "output", Quick: true, Established: true,
			Label: "replies to connections this machine accepted, and the rest of connections it opened"},
		/* And IPv6 neighbour discovery, which conntrack does not track:
		 * dropped, the panel over IPv6 dies when the neighbour cache runs
		 * out (review follow-up). */
		{ID: "auto_icmp6_out", Action: "accept", Chain: "output", Proto: "icmpv6",
			Label: "IPv6 neighbour discovery, which the network needs"},
	}
	seen := map[string]bool{}
	skip := map[string]bool{}
	for _, s := range services {
		if s.Scope != "anywhere" {
			what := s.Name + " (" + s.Proto + "/" + s.Port + ")"
			if (s.Scope != "local" || len(subnets) == 0) && !skip[what] {
				skip[what] = true
				skipped = append(skipped, what)
			}
			continue
		}
		/* A short id from what the port is (review L3): the name made
		 * ids longer than a rule id may be, and the whole base firewall
		 * failed to render. The same port twice is one rule. */
		key := s.Proto + "/" + s.Port
		if seen[key] {
			continue
		}
		seen[key] = true
		auto = append(auto, Rule{
			ID:     AutoPrefix + s.Proto + "_" + s.Port,
			Action: "accept", Chain: "input", Proto: s.Proto, Port: s.Port,
			Label: s.Name + ", which the " + s.Module + " module provides",
		})
	}
	auto = append(auto, hostLocalRules(services, subnets)...)
	rs = &Ruleset{
		Version: Version, TableName: "filter", ForwardPolicy: "drop", LogBlocked: true,
		Sets:            []Set{{Name: "panel_blocklist", Type: "ipv4_addr"}},
		Rules:           append(auto, custom...),
		ShareConnection: &f,
		PanelPort:       panelPort, SSHPort: sshPort,
		Mode: "host",
	}
	return rs, skipped
}

/* CheckCustom is what a person's own rules on a device that is not a
 * router may be: rules about this machine's own traffic (input, output),
 * never forwarding or NAT, never an automatic rule's id or anything the
 * model carries besides rules. */
func CheckCustom(rs Ruleset) []error {
	var errs []error
	for _, r := range rs.Rules {
		if strings.HasPrefix(r.ID, AutoPrefix) {
			errs = append(errs, fmt.Errorf("rule %s: ids starting %q are the automatic rules'", r.ID, AutoPrefix))
		}
		if r.Chain != "input" && r.Chain != "output" {
			errs = append(errs, fmt.Errorf("rule %s: a device that is not a router forwards nothing, "+
				"so its rules are about its own traffic (input or output)", r.ID))
		}
	}
	if len(rs.NAT) > 0 {
		errs = append(errs, fmt.Errorf("port forwards and sharing are a router's; switch Router on for them"))
	}
	if strings.TrimSpace(rs.Custom) != "" {
		errs = append(errs, fmt.Errorf("raw nftables text is not accepted here"))
	}
	return errs
}
