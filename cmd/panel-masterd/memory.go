package main

import "strings"

/* Memory limits for the children (1.188.0).
 *
 * Each child is a Go program, and Go's collector lets a heap grow to about
 * twice what is live before it runs. Nothing told any of them how much
 * memory the machine could spare, so a moment that needed a lot -- the DNS
 * log read whole, every connection listed -- left a heap twice that size
 * behind, and on a 1 GB router the next moment could be the kernel killing
 * something. GOMEMLIMIT is a SOFT limit: near it the collector runs more
 * often (spending at most half a core), and nothing is ever killed for
 * crossing it. Set for each child by what it holds:
 *
 *   api        the address-owner table (tens of MB), the Home cards, every
 *              page's requests
 *   mod-net    the device-maker table, the names from DNS answers, the
 *              connection counts
 *   the rest   small: a module's own state
 *
 * The master's own is the unit's (etc/panel.service), and each child's
 * here, appended after the master's environment so it is the one used. */
var memLimits = map[string]string{
	"api":      "256MiB",
	"mod-net":  "128MiB",
	"brokerd":  "64MiB",
	"installd": "64MiB",
}

// memLimitModule is a module's that is not named above.
const memLimitModule = "64MiB"

// memEnv is what a child is told of its limit, by its name in the group.
func memEnv(child string) []string {
	v, ok := memLimits[child]
	if !ok && strings.HasPrefix(child, "mod-") {
		v, ok = memLimitModule, true
	}
	if !ok {
		return nil
	}
	return []string{"GOMEMLIMIT=" + v}
}
