package server

import "testing"

// The band polls .pending every five seconds on every page. If that is
// written to the trail per call it is ~17,000 entries a day saying nothing
// happened, which is what buries the commits worth reading.
func TestPolledReadsAreSummarised(t *testing.T) {
	reg := NewRegistry()
	dir := t.TempDir()
	if err := RegisterFirewallVerbs(reg, FirewallConfig{
		ConfPath: dir + "/nftables.conf",
		StateDir: dir + "/state",
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fw.ruleset.pending", "fw.ruleset.live"} {
		v, ok := reg.Lookup(name)
		if !ok {
			t.Fatalf("%s missing", name)
		}
		if !v.HighVolume {
			t.Errorf("%s is polled every few seconds and is not summarised", name)
		}
	}
	// And the converse: a commit must never be summarised away.
	for _, name := range []string{"fw.ruleset.commit", "fw.ruleset.confirm", "fw.ruleset.rollback"} {
		v, _ := reg.Lookup(name)
		if v.HighVolume {
			t.Errorf("%s changes the machine and must be recorded per call", name)
		}
	}
}
