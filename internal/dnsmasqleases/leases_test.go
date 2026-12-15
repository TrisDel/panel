package dnsmasqleases

import (
	"testing"
	"time"
)

// realFile is the exact content dnsmasq 2.91 round-tripped unchanged when
// started against it -- written, read by dnsmasq, and written back
// identical. Not composed from documentation.
const realFile = `1789014445 aa:bb:cc:dd:ee:01 10.99.0.101 laptop-1 01:aa:bb:cc:dd:ee:01
1789014445 aa:bb:cc:dd:ee:02 10.99.0.102 * *
`

func TestParseRealRoundTrippedFile(t *testing.T) {
	got := Parse(realFile)
	if len(got) != 2 {
		t.Fatalf("expected 2 leases, got %d: %+v", len(got), got)
	}

	// Sorted by expiry then address; both share an expiry here, so .101
	// comes first.
	a, b := got[0], got[1]

	if a.Address != "10.99.0.101" || a.MAC != "aa:bb:cc:dd:ee:01" {
		t.Fatalf("unexpected first lease: %+v", a)
	}
	if a.Hostname != "laptop-1" {
		t.Fatalf("expected the hostname read through, got %q", a.Hostname)
	}
	if a.ClientID != "01:aa:bb:cc:dd:ee:01" {
		t.Fatalf("expected the client id read through, got %q", a.ClientID)
	}
	if !a.Ends.Equal(time.Unix(1789014445, 0).UTC()) {
		t.Fatalf("unexpected expiry: %v", a.Ends)
	}

	// The "*" fields mean "the client offered nothing", and must read as
	// empty rather than as a literal asterisk -- a device displayed as
	// named "*" is the bug this checks for.
	if b.Hostname != "" {
		t.Fatalf("expected * hostname to parse as empty, got %q", b.Hostname)
	}
	if b.ClientID != "" {
		t.Fatalf("expected * client id to parse as empty, got %q", b.ClientID)
	}
}

func TestParseIPv6LeaseUsesIAIDNotMAC(t *testing.T) {
	// Confirmed against dnsmasq 2.91: an IPv6 lease carries a decimal IAID
	// where an IPv4 lease carries a MAC, and a duid header line may
	// precede the leases.
	const in = `duid 00:01:00:01:2d:5a:1b:9c:aa:bb:cc:dd:ee:ff
1789014458 123456 fd00::1234 phone-1 00:01:00:01:2d:5a:1b:9c:11:22:33:44:55:66
`
	got := Parse(in)
	if len(got) != 1 {
		t.Fatalf("expected the duid line skipped and 1 lease parsed, got %d: %+v", len(got), got)
	}
	l := got[0]
	if !l.IsV6() {
		t.Fatalf("expected an IPv6 lease, got %+v", l)
	}
	if l.IAID != "123456" {
		t.Fatalf("expected IAID 123456, got %q", l.IAID)
	}
	if l.MAC != "" {
		t.Fatalf("an IPv6 lease has no MAC in this field; got %q -- reading the IAID as a MAC would join wrongly against the neighbour table", l.MAC)
	}
	if l.Hostname != "phone-1" {
		t.Fatalf("expected hostname phone-1, got %q", l.Hostname)
	}
}

func TestParseMixedFamilies(t *testing.T) {
	const in = `duid 00:01:00:01:2d:5a:1b:9c:aa:bb:cc:dd:ee:ff
1789014458 123456 fd00::1234 phone-1 00:01:00:01:2d:5a:1b:9c:11:22:33:44:55:66
1789014458 aa:bb:cc:dd:ee:03 10.99.0.103 desktop-1 *
`
	got := Parse(in)
	if len(got) != 2 {
		t.Fatalf("expected 2 leases, got %d", len(got))
	}
	var v4, v6 int
	for _, l := range got {
		if l.IsV6() {
			v6++
			if l.MAC != "" {
				t.Errorf("v6 lease should carry no MAC: %+v", l)
			}
		} else {
			v4++
			if l.MAC == "" {
				t.Errorf("v4 lease should carry a MAC: %+v", l)
			}
		}
	}
	if v4 != 1 || v6 != 1 {
		t.Fatalf("expected one of each family, got v4=%d v6=%d", v4, v6)
	}
}

func TestParseSkipsMalformedLinesRatherThanFailing(t *testing.T) {
	// A lease file is written by a running daemon and can be read
	// mid-write. One torn line must not blank the page.
	const in = `1789014445 aa:bb:cc:dd:ee:01 10.99.0.101 laptop-1 *
this line is nonsense
1789014
1789014445 aa:bb:cc:dd:ee:02 10.99.0.102 laptop-2 *
`
	got := Parse(in)
	if len(got) != 2 {
		t.Fatalf("expected the two good lines parsed and the rest skipped, got %d: %+v", len(got), got)
	}
}

func TestParseEmpty(t *testing.T) {
	if got := Parse(""); len(got) != 0 {
		t.Fatalf("expected no leases from an empty file, got %+v", got)
	}
	// dnsmasq writes an empty file when every lease has expired --
	// confirmed against 2.91, which discarded past-dated entries on read.
	if got := Parse("\n\n"); len(got) != 0 {
		t.Fatalf("expected no leases from a blank file, got %+v", got)
	}
}

func TestParseOrdersBySoonestExpiry(t *testing.T) {
	const in = `1789014500 aa:bb:cc:dd:ee:03 10.99.0.103 c *
1789014100 aa:bb:cc:dd:ee:01 10.99.0.101 a *
1789014300 aa:bb:cc:dd:ee:02 10.99.0.102 b *
`
	got := Parse(in)
	if len(got) != 3 {
		t.Fatalf("expected 3 leases, got %d", len(got))
	}
	if got[0].Hostname != "a" || got[1].Hostname != "b" || got[2].Hostname != "c" {
		t.Fatalf("expected soonest-expiry-first order, got %q %q %q",
			got[0].Hostname, got[1].Hostname, got[2].Hostname)
	}
}

func TestParseLowercasesMAC(t *testing.T) {
	const in = "1789014445 AA:BB:CC:DD:EE:01 10.99.0.101 laptop-1 *\n"
	got := Parse(in)
	if len(got) != 1 || got[0].MAC != "aa:bb:cc:dd:ee:01" {
		t.Fatalf("expected the MAC lowercased for joining, got %+v", got)
	}
}

func TestByMACJoinsOnHardwareAddress(t *testing.T) {
	leases := Parse(realFile)
	byMAC := ByMAC(leases)
	if len(byMAC) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(byMAC))
	}
	l, ok := byMAC["aa:bb:cc:dd:ee:01"]
	if !ok {
		t.Fatal("expected a lookup by lowercased MAC to hit")
	}
	if l.Hostname != "laptop-1" {
		t.Fatalf("expected laptop-1, got %q", l.Hostname)
	}
}

func TestByMACExcludesV6Leases(t *testing.T) {
	const in = `1789014458 123456 fd00::1234 phone-1 *
1789014458 aa:bb:cc:dd:ee:03 10.99.0.103 desktop-1 *
`
	byMAC := ByMAC(Parse(in))
	if len(byMAC) != 1 {
		t.Fatalf("expected only the v4 lease indexed, got %d: %+v", len(byMAC), byMAC)
	}
	if _, ok := byMAC["123456"]; ok {
		t.Fatal("an IAID must not be indexed as if it were a MAC")
	}
}

func TestByMACKeepsLatestExpiryWhenMACRepeats(t *testing.T) {
	// The same device holding two addresses. The later expiry is the more
	// recently renewed, so its name is the more current one.
	const in = `1789014100 aa:bb:cc:dd:ee:01 10.99.0.101 old-name *
1789014900 aa:bb:cc:dd:ee:01 10.99.0.150 new-name *
`
	byMAC := ByMAC(Parse(in))
	if len(byMAC) != 1 {
		t.Fatalf("expected one entry for one MAC, got %d", len(byMAC))
	}
	if byMAC["aa:bb:cc:dd:ee:01"].Hostname != "new-name" {
		t.Fatalf("expected the later-expiring lease to win, got %+v", byMAC["aa:bb:cc:dd:ee:01"])
	}
}
