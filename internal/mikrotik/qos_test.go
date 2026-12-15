package mikrotik_test

import (
	"testing"

	"panel/internal/mikrotik"
)

/* The Wi-Fi queues follow the panel's marks while it marks (1.227.0), go
 * back when it stops, and an owner's own setting is left as it was. */
func TestTheWiFiQueuesFollowThePanelsMarks(t *testing.T) {
	f, c := netBench(t)
	// The owner set it on wifi2 already.
	f.Set("/interface/wifi", "wifi2", "configuration.qos-classifier", mikrotik.QoSByMark)
	got, err := c.SyncQoS(ctx(t), "wifi", true, nil)
	if err != nil || len(got) != 1 || got[0] != "wifi1" {
		t.Fatalf("on: %v %v", got, err)
	}
	for _, r := range []string{"wifi1", "wifi2"} {
		if v := f.Row("/interface/wifi", r)["configuration.qos-classifier"]; v != mikrotik.QoSByMark {
			t.Errorf("%s: %q", r, v)
		}
	}
	if again, _ := c.SyncQoS(ctx(t), "wifi", true, got); len(again) != 0 {
		t.Errorf("changed again: %v", again)
	}
	back, err := c.SyncQoS(ctx(t), "wifi", false, got)
	if err != nil || len(back) != 1 || back[0] != "wifi1" {
		t.Fatalf("off: %v %v", back, err)
	}
	if v := f.Row("/interface/wifi", "wifi1")["configuration.qos-classifier"]; v != mikrotik.QoSByPriority {
		t.Errorf("wifi1 not put back: %q", v)
	}
	if v := f.Row("/interface/wifi", "wifi2")["configuration.qos-classifier"]; v != mikrotik.QoSByMark {
		t.Errorf("the owner's own setting was undone: %q", v)
	}
	if _, err := c.SyncQoS(ctx(t), "wireless", true, nil); err == nil {
		t.Error("the old package was changed")
	}
}
