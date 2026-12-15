package nftconf

import (
	"net/netip"
	"sort"
	"strconv"
	"strings"
)

/* Blocked (1.157.0; design/appliances.md, decisions 266 and 269-270): one
 * device kept from one far end, from the Network page's connections, until
 * somebody lets it through. A drop by the device's hardware address and the
 * far end's address, first in the forward chain beside the paused devices --
 * ahead of the established rule, so a connection already open stops too.
 * A far end known by name is every address the house's devices were given
 * for that name while the block stands; each is a rule of its own. */

// Blocked is one device kept from one far end: its addresses, and what to call it.
type Blocked struct {
	MAC   string
	What  string // the name, or the address, for the rule's label
	Addrs []string
}

// BlockedRules are the forward drops, one per device and address.
func BlockedRules(lan string, blocks []Blocked) []Rule {
	var out []Rule
	seen := map[string]bool{}
	n := map[string]int{}
	for _, b := range blocks {
		m := strings.ToLower(b.MAC)
		if !macRE.MatchString(m) {
			continue
		}
		addrs := append([]string{}, b.Addrs...)
		sort.Strings(addrs)
		for _, a := range addrs {
			ip, err := netip.ParseAddr(a)
			if err != nil || ip.Zone() != "" {
				continue
			}
			ip = ip.Unmap()
			key := m + " " + ip.String()
			if seen[key] {
				continue
			}
			seen[key] = true
			id := AutoPrefix + "blk_" + strings.ReplaceAll(m, ":", "") + "_" + strconv.Itoa(n[m])
			n[m]++
			label := "blocked for " + m + ": " + b.What
			if len(label) > 120 {
				label = label[:120]
			}
			out = append(out, Rule{
				ID: id, Action: "drop", Chain: "forward", Quick: true,
				In: lan, MAC: m, To: ip.String(), Label: strings.Map(noLineBreak, label),
			})
		}
	}
	return out
}

func noLineBreak(r rune) rune {
	if r == '\n' || r == '\r' {
		return ' '
	}
	return r
}

/* WithBlocked is the ruleset with BlockedRules first in its forward chain:
 * before the established rule could pass a connection already open. */
func (rs *Ruleset) WithBlocked(lan string, blocks []Blocked) *Ruleset {
	add := BlockedRules(lan, blocks)
	if rs == nil || len(add) == 0 {
		return rs
	}
	c := *rs
	c.Rules = append(append([]Rule{}, add...), rs.Rules...)
	return &c
}
