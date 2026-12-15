package firstboot

import (
	"strings"
	"testing"
)

/* Every branch, because none of them can be reached from a desk.
 *
 * This runs at first boot on hardware with no keyboard and no shell. If a
 * branch is wrong the machine is unreachable and the only remedy is a
 * screen and a cable, so the branches are enumerated here rather than
 * reasoned about.
 */

func TestOnePortWithALeaseIsTheUplinkAndHasNoLan(t *testing.T) {
	got := Decide([]Probe{
		{Name: "eth0", Carrier: true, Lease: true, Addr: "192.168.1.44"},
	})
	if got.WAN != "eth0" {
		t.Errorf("WAN = %q, want eth0", got.WAN)
	}
	if got.LAN != "" {
		t.Errorf("LAN = %q; a single port machine has no house side", got.LAN)
	}
	if got.ServeDHCP {
		t.Error("would serve DHCP on the only link, which is the network it " +
			"just got its own address from")
	}
	if got.NeedsAHuman {
		t.Error("this case is not ambiguous")
	}
}

func TestTheLeasedPortIsTheUplinkAndTheOtherIsTheHouse(t *testing.T) {
	got := Decide([]Probe{
		{Name: "eth1", Carrier: true},
		{Name: "eth0", Carrier: true, Lease: true, Addr: "10.0.2.15"},
	})
	if got.WAN != "eth0" || got.LAN != "eth1" {
		t.Fatalf("WAN/LAN = %q/%q, want eth0/eth1", got.WAN, got.LAN)
	}
	if !got.ServeDHCP {
		t.Error("this is the one case with enough evidence to hand out leases")
	}
	if !strings.Contains(got.Why, "10.0.2.15") {
		t.Errorf("the reason does not say what address it got: %q", got.Why)
	}
}

// A private address on the WAN is the expected case behind a home router,
// and a public one is the expected case at the edge. The signal is the
// lease, so both must land the same way.
func TestAPublicLeaseIsAlsoTheUplink(t *testing.T) {
	got := Decide([]Probe{
		{Name: "eth0", Carrier: true, Lease: true, Addr: "203.0.113.9"},
		{Name: "eth1", Carrier: true},
	})
	if got.WAN != "eth0" || got.LAN != "eth1" {
		t.Errorf("WAN/LAN = %q/%q, want eth0/eth1", got.WAN, got.LAN)
	}
}

/* The dangerous one.
 *
 * Both ports plugged into the same switch is what happens on a test bench,
 * and picking one at random has a losing side: a DHCP server on the
 * network that already has one. The failure lands on everything else in
 * the house, and whoever debugs it has no reason to suspect the appliance
 * somebody just powered on.
 */
func TestTwoLeasesIsAmbiguousAndAssignsNothing(t *testing.T) {
	got := Decide([]Probe{
		{Name: "eth0", Carrier: true, Lease: true, Addr: "192.168.1.44"},
		{Name: "eth1", Carrier: true, Lease: true, Addr: "192.168.1.45"},
	})
	if !got.NeedsAHuman {
		t.Error("two leases must not be resolved by guessing")
	}
	if got.WAN != "" || got.LAN != "" {
		t.Errorf("assigned %q/%q from a coin toss", got.WAN, got.LAN)
	}
	if got.ServeDHCP {
		t.Fatal("would serve DHCP on a network that demonstrably already has a server")
	}
	for _, want := range []string{"eth0", "eth1"} {
		if !strings.Contains(got.Why, want) {
			t.Errorf("the reason does not name %s: %q", want, got.Why)
		}
	}
}

/* No lease anywhere: there is no uplink to find, and the only useful
 * outcome is being reachable so somebody can say what the machine is for.
 */
func TestNoLeaseAnywhereStillComesUpReachable(t *testing.T) {
	got := Decide([]Probe{
		{Name: "eth0", Carrier: true},
		{Name: "eth1", Carrier: true},
	})
	if got.LAN != "eth0" {
		t.Errorf("LAN = %q, want eth0 so the panel can be opened", got.LAN)
	}
	if got.WAN != "" {
		t.Errorf("WAN = %q, but nothing answered DHCP", got.WAN)
	}
	if got.ServeDHCP {
		t.Error("nothing is known about that network; a silent DHCP server " +
			"is not evidence there is no DHCP server")
	}
	if len(got.Spare) != 1 || got.Spare[0] != "eth1" {
		t.Errorf("spare = %v, want [eth1]", got.Spare)
	}
	/* And it says so (1.91.5). On a VM the port given the house side here
	 * was the uplink, whose DHCP had not answered, and the console showed
	 * it as a decision. */
	if !got.Guessed {
		t.Error("a role given on no evidence is not marked as a guess")
	}
	if !strings.Contains(got.Why, "guess") {
		t.Errorf("the reason does not say it is a guess: %q", got.Why)
	}
}

/* Only that branch is a guess. Every other outcome rests on something that
 * was observed -- a lease, or nothing plugged in -- and calling it a guess
 * would teach people to ignore the word. */
func TestOnlyTheNoLeaseFallbackIsAGuess(t *testing.T) {
	cases := map[string][]Probe{
		"one port, leased":   {{Name: "eth0", Carrier: true, Lease: true, Addr: "10.0.0.5"}},
		"leased plus house":  {{Name: "eth0", Carrier: true, Lease: true, Addr: "10.0.0.5"}, {Name: "eth1", Carrier: true}},
		"two leases":         {{Name: "eth0", Carrier: true, Lease: true}, {Name: "eth1", Carrier: true, Lease: true}},
		"nothing plugged in": {{Name: "eth0"}, {Name: "eth1"}},
		"no ports":           {},
	}
	for name, probes := range cases {
		if Decide(probes).Guessed {
			t.Errorf("%s: marked as a guess, but it was observed", name)
		}
	}
}

func TestNothingPluggedInAsksForHelp(t *testing.T) {
	got := Decide([]Probe{
		{Name: "eth0"},
		{Name: "eth1"},
	})
	if !got.NeedsAHuman {
		t.Error("a machine with no cables cannot be configured by guessing")
	}
	if got.WAN != "" || got.LAN != "" || got.ServeDHCP {
		t.Errorf("assigned something from nothing: %+v", got)
	}
	if !strings.Contains(got.Why, "eth0") || !strings.Contains(got.Why, "eth1") {
		t.Errorf("the reason should name the dark ports: %q", got.Why)
	}
}

// A port with no cable is not a candidate for anything, and saying so is
// how somebody works out which socket to use.
func TestDarkPortsAreReportedNotAssigned(t *testing.T) {
	got := Decide([]Probe{
		{Name: "eth0", Carrier: true, Lease: true, Addr: "192.168.1.44"},
		{Name: "eth1", Carrier: true},
		{Name: "eth2"},
	})
	if got.WAN != "eth0" || got.LAN != "eth1" {
		t.Fatalf("WAN/LAN = %q/%q", got.WAN, got.LAN)
	}
	for _, s := range got.Spare {
		if s == "eth2" {
			t.Error("a port with no carrier was offered as a spare LAN port")
		}
	}
	if !strings.Contains(got.Why, "eth2") {
		t.Errorf("the reason should mention the unplugged port: %q", got.Why)
	}
}

// The order probes arrive in is whatever the kernel enumerated, and the
// answer must not depend on it.
func TestTheAnswerDoesNotDependOnProbeOrder(t *testing.T) {
	a := Decide([]Probe{
		{Name: "eth0", Carrier: true, Lease: true, Addr: "10.0.0.2"},
		{Name: "eth1", Carrier: true},
		{Name: "eth2", Carrier: true},
	})
	b := Decide([]Probe{
		{Name: "eth2", Carrier: true},
		{Name: "eth1", Carrier: true},
		{Name: "eth0", Carrier: true, Lease: true, Addr: "10.0.0.2"},
	})
	if a.WAN != b.WAN || a.LAN != b.LAN || a.Why != b.Why {
		t.Errorf("order changed the answer:\n  %+v\n  %+v", a, b)
	}
}

// Nothing at all: no ports. A machine with no network hardware is a real
// thing to boot an image on by mistake.
func TestNoPortsAtAll(t *testing.T) {
	got := Decide(nil)
	if !got.NeedsAHuman || got.ServeDHCP {
		t.Errorf("%+v", got)
	}
}

/* The sentence is read off a console by somebody standing at a router, so
 * it has to be a sentence. This catches the dangling fragments that come
 * from building it by concatenation -- an empty list leaving " and no
 * carrier on ." behind.
 */
func TestTheReasonIsAWholeSentence(t *testing.T) {
	cases := [][]Probe{
		nil,
		{{Name: "eth0", Carrier: true, Lease: true, Addr: "192.168.1.44"}},
		{{Name: "eth0", Carrier: true, Lease: true}, {Name: "eth1", Carrier: true}},
		{{Name: "eth0", Carrier: true}, {Name: "eth1", Carrier: true}},
		{{Name: "eth0"}, {Name: "eth1"}},
		{{Name: "eth0", Carrier: true, Lease: true}, {Name: "eth1", Carrier: true, Lease: true}},
	}
	for _, probes := range cases {
		why := Decide(probes).Why
		if why == "" {
			t.Errorf("%v: no reason given", probes)
			continue
		}
		/* Every clause has to be joined to the next by punctuation, not by
		 * a bare space. "unused: eth2 Nothing plugged into eth3." shipped
		 * because nothing checked for a capital letter arriving mid-
		 * sentence. */
		for _, word := range []string{"Nothing plugged into", "Also connected"} {
			if i := strings.Index(why, word); i > 0 && why[i-1] != ' ' {
				t.Errorf("%v: %q is not separated from what precedes it: %q", probes, word, why)
			} else if i > 1 && why[i-2] != '.' {
				t.Errorf("%v: %q follows a clause with no full stop: %q", probes, word, why)
			}
		}
		if !strings.HasSuffix(why, ".") {
			t.Errorf("%v: does not end in a full stop: %q", probes, why)
		}
		/* ".." was missing from this list and shipped: the concatenated
		 * form ended a clause with a full stop and then added another.
		 * Reading the code did not show it; printing the strings did. */
		for _, bad := range []string{" .", "  ", ", .", "..", " ,"} {
			if strings.Contains(why, bad) {
				t.Errorf("%v: dangling fragment %q in %q", probes, bad, why)
			}
		}
	}
}
