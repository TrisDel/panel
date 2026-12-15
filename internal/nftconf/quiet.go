package nftconf

/* HostQuiet is an account kept off the network's multicast and broadcast
 * (1.128.3, decision 165): an app that searches the network and cannot be
 * told not to -- Plex's UPnP search, which it sends every ten seconds or
 * so whatever its settings say. What it sends to a multicast group or to
 * the broadcast address is dropped before it leaves the machine. Packets
 * to a single address, and replies, are not touched. */
type HostQuiet struct {
	Module, Name, UID string
}

/* QuietRules are the output-chain drops for each account: IPv4
 * multicast, IPv6 multicast, and the IPv4 broadcast address. Quick,
 * unlogged (the search is every few seconds), and by account number. */
func QuietRules(qs []HostQuiet) []Rule {
	var out []Rule
	seen := map[string]bool{}
	for _, q := range qs {
		if q.UID == "" || seen[q.UID] {
			continue
		}
		seen[q.UID] = true
		for _, d := range []struct{ suffix, to, what string }{
			{"m4", "224.0.0.0/4", "multicast"},
			{"m6", "ff00::/8", "IPv6 multicast"},
			{"b4", "255.255.255.255", "broadcast"},
		} {
			out = append(out, Rule{
				ID: AutoPrefix + "quiet_" + q.UID + "_" + d.suffix, Action: "drop", Chain: "output", Quick: true,
				UID: q.UID, To: d.to,
				Label: q.Name + "'s " + d.what + ", kept off the network (" + q.Module + " module): it searches the network otherwise",
			})
		}
	}
	return out
}

/* WithQuiet is the ruleset with QuietRules first: before anything in the
 * output chain, the panel's or the person's, could accept the packet. */
func (rs *Ruleset) WithQuiet(qs []HostQuiet) *Ruleset {
	add := QuietRules(qs)
	if rs == nil || len(add) == 0 {
		return rs
	}
	c := *rs
	c.Rules = append(append([]Rule{}, add...), rs.Rules...)
	return &c
}
