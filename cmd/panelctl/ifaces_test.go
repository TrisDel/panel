package main

import "testing"

/* udhcpc's own output, as busybox 1.37 prints it. Recorded rather than
 * invented: the format is the contract between this and a program nobody
 * here controls, and a parser tested against made-up strings is a parser
 * tested against its author's memory.
 */
func TestLeaseAddressReadsUdhcpcOutput(t *testing.T) {
	cases := []struct {
		name, out, want string
	}{
		/* The message busybox 1.37 actually prints, read out of the
		 * shipped binary rather than remembered. LOWER CASE -- the first
		 * version of this test asserted "" here, which recorded the
		 * parser's bug as the expected answer and passed. */
		{"an ordinary lease, as busybox 1.37 prints it",
			"udhcpc: started, v1.37.0\nudhcpc: broadcasting discover\n" +
				"udhcpc: broadcasting select for 192.168.1.44, server 192.168.1.1\n" +
				"udhcpc: lease of 192.168.1.44 obtained from 192.168.1.1, lease time 86400\n",
			"192.168.1.44"},
		{"capitalised, as older builds print it",
			"udhcpc: Lease of 10.0.2.15 obtained, lease time 86400\n",
			"10.0.2.15"},
		/* dhclient, which is the client on Debian and says it differently.
		 * Both are read because both are reachable: busybox's udhcpc is
		 * the probe's fallback. */
		/* dhcpcd -T, which prints the lease as shell variables. Recorded
		 * from a real dnsmasq over a veth pair, not invented. */
		{"dhcpcd -T",
			"new_domain_name_servers='10.55.0.1'\n" +
				"new_ip_address='10.55.0.67'\n" +
				"new_routers='10.55.0.1'\n",
			"10.55.0.67"},
		{"dhclient",
			"Listening on LPF/enp3s0/84:47:09:0b:75:20\n" +
				"DHCPACK of 192.168.1.111 from 192.168.1.1\n" +
				"bound to 192.168.1.111 -- renewal in 42184 seconds.\n",
			"192.168.1.111"},
		{"no lease line at all",
			"udhcpc: started, v1.37.0\nudhcpc: no lease, failing\n",
			""},
		{"empty output",
			"", ""},
	}
	for _, c := range cases {
		if got := leaseAddress(c.out); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
