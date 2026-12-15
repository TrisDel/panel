package nftconf

import "strings"

/* Paused devices (1.133.0, decisions 178-181): a device's internet paused
 * from the Network page or the household page. Everything it sends
 * through the router is dropped, first in the forward chain -- before the
 * rule that lets a connection already open go on, so a film already
 * streaming stops too. What it sends to the router itself (the panel,
 * DNS, DHCP) and to other devices on the LAN is not forwarded, and goes
 * on: the media box, the printer, the panel. */

// PausedRules are the forward drops for each device, by hardware address, from the LAN.
func PausedRules(lan string, macs []string) []Rule {
	var out []Rule
	seen := map[string]bool{}
	for _, m := range macs {
		m = strings.ToLower(m)
		/* Everyone (1.161.0, decision 271): all the LAN sends through the
		 * router, by one rule, first. */
		if m == "everyone" && !seen[m] {
			seen[m] = true
			out = append([]Rule{{ID: AutoPrefix + "pause_everyone", Action: "drop", Chain: "forward", Quick: true, In: lan,
				Label: "the internet paused for everyone, from the household page"}}, out...)
			continue
		}
		if seen[m] || !macRE.MatchString(m) {
			continue
		}
		seen[m] = true
		out = append(out, Rule{
			ID: AutoPrefix + "pause_" + strings.ReplaceAll(m, ":", ""), Action: "drop", Chain: "forward", Quick: true,
			In: lan, MAC: m,
			Label: "the internet paused for " + m + ", from the Network or household page",
		})
	}
	return out
}

/* WithPaused is the ruleset with PausedRules first: before anything in
 * the forward chain, the established rule included, could pass it. */
func (rs *Ruleset) WithPaused(lan string, macs []string) *Ruleset {
	add := PausedRules(lan, macs)
	if rs == nil || len(add) == 0 {
		return rs
	}
	c := *rs
	c.Rules = append(append([]Rule{}, add...), rs.Rules...)
	return &c
}
