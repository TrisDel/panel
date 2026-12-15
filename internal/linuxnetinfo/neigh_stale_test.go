package linuxnetinfo

import "testing"

// A STALE entry long unconfirmed is a device that has gone (1.199.9).
func TestStaleLongAgoIsGone(t *testing.T) {
	out := `[{"dst":"192.168.1.20","dev":"eth1","lladdr":"aa:00:00:00:00:20","used":3600,"confirmed":3600,"updated":3600,"state":["STALE"]},
	{"dst":"192.168.1.21","dev":"eth1","lladdr":"aa:00:00:00:00:21","used":30,"confirmed":30,"updated":30,"state":["STALE"]},
	{"dst":"192.168.1.22","dev":"eth1","lladdr":"aa:00:00:00:00:22","state":["STALE"]},
	{"dst":"192.168.1.23","dev":"eth1","lladdr":"aa:00:00:00:00:23","confirmed":4000,"state":["REACHABLE"]}]`
	list, err := ParseNeighShow(out)
	if err != nil {
		t.Fatal(err)
	}
	want := []bool{false, true, true, true}
	for i, n := range list {
		if n.Present() != want[i] {
			t.Errorf("%s %s confirmed %d: present %v", n.Addr, n.State, n.ConfirmedSec, n.Present())
		}
	}
	if list[2].ConfirmedSec != -1 || list[2].NeedsProbe() || !list[0].NeedsProbe() || list[1].NeedsProbe() {
		t.Errorf("probe: %+v", list)
	}
}
