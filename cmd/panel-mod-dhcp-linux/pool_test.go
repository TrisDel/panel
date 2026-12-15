package main

import "testing"

func TestPoolSizeIsWhatSomebodyWouldCount(t *testing.T) {
	/* The figure appears beside the range it describes, so it has to be
	 * the arithmetic a person reading both would do. .100 to .190 is 91
	 * addresses -- inclusive of both ends -- not 90.
	 */
	for _, c := range []struct {
		from, to string
		want     int
	}{
		{"10.0.0.100", "10.0.0.190", 91},
		{"192.168.50.100", "192.168.50.200", 101},
		{"10.0.0.5", "10.0.0.5", 1},
		// Across an octet boundary, where a naive last-octet subtraction
		// would give a negative.
		{"10.0.0.250", "10.0.1.10", 17},
		// Reversed and malformed: 0 rather than a negative, which would
		// make the occupancy figure nonsense. dnsmasqconf refuses these,
		// but this reads whatever is stored.
		{"10.0.0.200", "10.0.0.100", 0},
		{"not-an-address", "10.0.0.1", 0},
		{"", "", 0},
	} {
		if got := poolSize(c.from, c.to); got != c.want {
			t.Errorf("poolSize(%q, %q) = %d, want %d", c.from, c.to, got, c.want)
		}
	}
}

func TestInPool(t *testing.T) {
	const from, to = "10.0.0.100", "10.0.0.200"
	for _, c := range []struct {
		addr string
		want bool
	}{
		{"10.0.0.150", true},
		// Both ends are in the pool; an off-by-one here would misreport
		// occupancy by two on every network.
		{"10.0.0.100", true},
		{"10.0.0.200", true},
		{"10.0.0.99", false},
		{"10.0.0.201", false},
		// A reservation outside the range, which is the ordinary case for
		// a device with a fixed address.
		{"10.0.0.14", false},
		// IPv6 leases share the file and are not in an IPv4 pool.
		{"fe80::1", false},
		{"", false},
	} {
		if got := inPool(c.addr, from, to); got != c.want {
			t.Errorf("inPool(%q) = %v, want %v", c.addr, got, c.want)
		}
	}
}
