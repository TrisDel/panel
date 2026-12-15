package nftconf

import (
	"testing"

	"panel/internal/testns"
)

/* In namespaces of their own (1.145.7): these load rulesets with the real
 * nft and, where unshare -n was not to be had, deleted the machine's own
 * "inet filter" and "inet nat" to start clean. */
func TestMain(m *testing.M) { testns.Main(m) }
