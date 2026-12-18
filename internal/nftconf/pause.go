package nftconf

import "strings"

/* Paused devices (1.133.0, decisions 178-181): a device's internet paused
 * from the Network page or the household page. Everything it sends
 * through the router is refused (1.229.0; dropped before), first in the
 * forward chain -- before the
 * rule that lets a connection already open go on, so a film already
 * streaming stops too. What it sends to the router itself (the panel,
 * DNS, DHCP) and to other devices on the LAN is not forwarded, and goes
 * on: the media box, the printer, the panel.
 *
 * Refused rather than dropped (1.229.0): a dropped connection is waited
 * on until it times out, so an app spun and a page loaded for ever. A
 * refused one fails at once, and the device's own check for a working
 * connection runs sooner -- which PausedNAT answers with the page that
 * asks for more time. */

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
			out = append([]Rule{{ID: AutoPrefix + "pause_everyone", Action: "reject", Chain: "forward", Quick: true, In: lan,
				Label: "the internet paused for everyone, from the household page"}}, out...)
			continue
		}
		if seen[m] || !macRE.MatchString(m) {
			continue
		}
		seen[m] = true
		out = append(out, Rule{
			ID: AutoPrefix + "pause_" + strings.ReplaceAll(m, ":", ""), Action: "reject", Chain: "forward", Quick: true,
			In: lan, MAC: m,
			Label: "the internet paused for " + m + ", from the Network or household page",
		})
	}
	return out
}

/* PausedNAT sends a paused device's plain-web requests to the panel
 * (1.229.0): whatever http site it asks for, the panel answers with the
 * page that asks for more time. That is what makes a phone, a laptop or a
 * console offer "Sign in to network" when its time runs out -- its check
 * for a working connection is a plain-web request, and gets a redirect.
 * Secure sites can't be answered so, and are refused. Port 80 only, to
 * the panel's own port 80, where the page is. */
func PausedNAT(lan string, macs []string) []NATRule {
	var out []NATRule
	seen := map[string]bool{}
	for _, m := range macs {
		m = strings.ToLower(m)
		if seen[m] {
			continue
		}
		seen[m] = true
		if m == "everyone" {
			out = append([]NATRule{{ID: AutoPrefix + "pause_web_everyone", Kind: "redirect", In: lan, Proto: "tcp", Port: "80", ToPort: "80",
				Label: "the internet paused for everyone: plain-web requests to the page that says so"}}, out...)
			continue
		}
		if !macRE.MatchString(m) {
			continue
		}
		out = append(out, NATRule{ID: AutoPrefix + "pause_web_" + strings.ReplaceAll(m, ":", ""), Kind: "redirect", In: lan, MAC: m,
			Proto: "tcp", Port: "80", ToPort: "80",
			Label: "the internet paused for " + m + ": plain-web requests to the page that asks for more time"})
	}
	return out
}

/* WithPaused is the ruleset with PausedRules first: before anything in
 * the forward chain, the established rule included, could pass it. And
 * PausedNAT ahead of any forward of the person's own. */
func (rs *Ruleset) WithPaused(lan string, macs []string) *Ruleset {
	add := PausedRules(lan, macs)
	if rs == nil || len(add) == 0 {
		return rs
	}
	c := *rs
	c.Rules = append(append([]Rule{}, add...), rs.Rules...)
	if lan != "" {
		c.NAT = append(PausedNAT(lan, macs), rs.NAT...)
	}
	return &c
}
