package firstboot

import (
	"os"
	"path/filepath"
	"testing"
)

/* A fake /sys, so the exclusions can be tested without the hardware that
 * would produce them. Every kind of interface below has been seen on a
 * real machine this panel runs on: virtio NICs on the dev VM, ifb from the
 * traffic shaper, a wg0 tunnel, and lo.
 */
func fakeSys(t *testing.T, ifaces map[string]map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, attrs := range ifaces {
		base := filepath.Join(root, "class", "net", name)
		if err := os.MkdirAll(base, 0o755); err != nil {
			t.Fatal(err)
		}
		for k, v := range attrs {
			if k == "device" {
				// A symlink to anywhere: only its existence is read.
				if err := os.Symlink("../../../"+v, filepath.Join(base, "device")); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if err := os.WriteFile(filepath.Join(base, k), []byte(v+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	return root
}

func TestPortsFindsRealNicsAndSkipsTheRest(t *testing.T) {
	root := fakeSys(t, map[string]map[string]string{
		"eth0": {"type": "1", "carrier": "1", "device": "virtio5"},
		"eth1": {"type": "1", "carrier": "0", "device": "virtio6"},
		// Loopback: excluded by name and by type.
		"lo": {"type": "772", "carrier": "1"},
		// WireGuard: type 65534, and no device behind it.
		"wg0": {"type": "65534", "carrier": "1"},
		// The traffic shaper's own interfaces: Ethernet type, no device.
		"ifb0": {"type": "1", "carrier": "1"},
		// A bridge somebody made: same shape as ifb.
		"br0": {"type": "1", "carrier": "1"},
	})

	got, err := Ports(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d ports, want 2: %+v", len(got), got)
	}
	if got[0].Name != "eth0" || !got[0].Carrier {
		t.Errorf("eth0: %+v", got[0])
	}
	if got[1].Name != "eth1" || got[1].Carrier {
		t.Errorf("eth1: %+v", got[1])
	}
}

/* Carrier is unreadable while an interface is down -- the kernel returns
 * EINVAL rather than 0. Reported as no carrier, which is the honest
 * reading once the caller has brought the port up, and which must not be
 * an error: one unreadable port cannot stop the machine working out what
 * the others are.
 */
func TestAnUnreadableCarrierIsNotAnError(t *testing.T) {
	root := fakeSys(t, map[string]map[string]string{
		"eth0": {"type": "1", "device": "virtio5"}, // no carrier file at all
	})
	got, err := Ports(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Carrier {
		t.Errorf("%+v", got)
	}
}

// The kernel enumerates in whatever order it likes; the report must not.
func TestPortsAreSorted(t *testing.T) {
	root := fakeSys(t, map[string]map[string]string{
		"eth2": {"type": "1", "carrier": "1", "device": "a"},
		"eth0": {"type": "1", "carrier": "1", "device": "b"},
		"eth1": {"type": "1", "carrier": "1", "device": "c"},
	})
	got, _ := Ports(root)
	for i, want := range []string{"eth0", "eth1", "eth2"} {
		if got[i].Name != want {
			t.Errorf("position %d is %s, want %s", i, got[i].Name, want)
		}
	}
}

// Predictable names (enp3s0, enx001122334455) are what systemd-style
// naming gives on real hardware, and the appliance must not assume ethN.
func TestPredictableNamesAreAccepted(t *testing.T) {
	root := fakeSys(t, map[string]map[string]string{
		"enp3s0":          {"type": "1", "carrier": "1", "device": "pci0"},
		"enx001122334455": {"type": "1", "carrier": "0", "device": "usb1"},
	})
	got, err := Ports(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	// And they flow through to a decision without ethN anywhere.
	a := Decide([]Probe{
		{Name: got[0].Name, Carrier: true, Lease: true, Addr: "192.168.1.5"},
		{Name: got[1].Name, Carrier: true},
	})
	if a.WAN != "enp3s0" {
		t.Errorf("WAN = %q, want enp3s0", a.WAN)
	}
}

func TestNoSysfsIsAnError(t *testing.T) {
	if _, err := Ports(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Error("a missing /sys should be reported, not silently read as no ports")
	}
}

/* A port that is switched off is not a port with no cable.
 *
 * The kernel refuses to report carrier on an administratively down
 * interface, so the two look identical from the carrier file alone -- and
 * on a freshly booted machine every port is down. Reported as "nothing
 * plugged in", which is a claim about somebody's wiring, on a GK41 that had
 * both cables in.
 */
func TestAdminStateIsReadSeparatelyFromCarrier(t *testing.T) {
	root := fakeSys(t, map[string]map[string]string{
		// Switched on with a cable: 0x1003 is IFF_UP|BROADCAST|MULTICAST.
		"eth0": {"type": "1", "flags": "0x1003", "carrier": "1", "device": "a"},
		// Switched on, no cable.
		"eth1": {"type": "1", "flags": "0x1003", "carrier": "0", "device": "b"},
		// Switched OFF. carrier is unreadable here on a real machine.
		"eth2": {"type": "1", "flags": "0x1002", "device": "c"},
	})
	got, err := Ports(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []Port{
		{Name: "eth0", Up: true, Carrier: true},
		{Name: "eth1", Up: true, Carrier: false},
		{Name: "eth2", Up: false, Carrier: false},
	}
	for i, w := range want {
		if got[i] != w {
			t.Errorf("%s: got %+v, want %+v", w.Name, got[i], w)
		}
	}
}

// A missing or unparseable flags file reads as down rather than as an
// error: one odd port must not stop the others being worked out.
func TestUnreadableFlagsReadAsDown(t *testing.T) {
	root := fakeSys(t, map[string]map[string]string{
		"eth0": {"type": "1", "carrier": "1", "device": "a"},
		"eth1": {"type": "1", "flags": "nonsense", "carrier": "1", "device": "b"},
	})
	got, err := Ports(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range got {
		if p.Up {
			t.Errorf("%s reported up with no readable flags", p.Name)
		}
	}
}
