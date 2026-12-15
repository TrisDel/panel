package api

import (
	"fmt"
	"testing"
	"time"
)

/* What the relay's sign-ins keep is aged and bounded (1.188.0): failures
 * an hour old are forgotten, a block is remembered for a week after it
 * ends (so the next is longer) and then forgotten, and neither map grows
 * past relayKeepMost however many addresses guess -- the oldest go first. */
func TestTheRelaysFailuresAreAgedAndBounded(t *testing.T) {
	now := time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)
	rs := &relayState{fails: map[string][]time.Time{}, blocks: map[string]relayBlock{}}
	rs.fails["203.0.113.1"] = []time.Time{now.Add(-2 * time.Hour), now.Add(-61 * time.Minute)}
	rs.fails["203.0.113.2"] = []time.Time{now.Add(-2 * time.Hour), now.Add(-5 * time.Minute)}
	rs.blocks["198.51.100.1"] = relayBlock{until: now.Add(-8 * 24 * time.Hour), times: 3}
	rs.blocks["198.51.100.2"] = relayBlock{until: now.Add(-2 * 24 * time.Hour), times: 2}
	rs.blocks["198.51.100.3"] = relayBlock{until: now.Add(time.Hour), times: 1}
	rs.pruneLocked(now)
	if _, ok := rs.fails["203.0.113.1"]; ok || len(rs.fails) != 1 {
		t.Errorf("failures kept: %v", rs.fails)
	}
	if _, ok := rs.blocks["198.51.100.1"]; ok || len(rs.blocks) != 2 {
		t.Errorf("blocks kept: %v", rs.blocks)
	}

	// At the most, the oldest goes to make room.
	rs = &relayState{fails: map[string][]time.Time{}, blocks: map[string]relayBlock{}}
	for i := 0; i < relayKeepMost; i++ {
		at := now.Add(-time.Duration(relayKeepMost-i) * 300 * time.Millisecond) // within the hour; 0 the oldest
		rs.fails[fmt.Sprintf("10.%d.%d.%d", i>>16, (i>>8)&255, i&255)] = []time.Time{at}
		rs.blocks[fmt.Sprintf("10.%d.%d.%d", i>>16, (i>>8)&255, i&255)] = relayBlock{until: now.Add(time.Duration(i) * time.Second), times: 1}
	}
	rs.roomLocked(now)
	if len(rs.fails) != relayKeepMost-1 || len(rs.blocks) != relayKeepMost-1 {
		t.Fatalf("room made: %d failures, %d blocks; want %d each", len(rs.fails), len(rs.blocks), relayKeepMost-1)
	}
	if _, ok := rs.fails["10.0.0.0"]; ok {
		t.Error("the failure longest ago is still kept")
	}
	if _, ok := rs.blocks["10.0.0.0"]; ok {
		t.Error("the block ending soonest is still kept")
	}
}
