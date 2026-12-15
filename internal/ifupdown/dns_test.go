package ifupdown

import (
	"strings"
	"testing"
)

/* A static interface's DNS servers (1.131.0, decision 176): written as
 * dns-nameservers, which openresolv's ifup hook gives resolvconf; read
 * back; replaced, not doubled; gone when emptied. On a DHCP stanza a line
 * somebody wrote is theirs: counted as a setting the panel does not show,
 * and kept. */
func TestAStaticInterfacesDNSServers(t *testing.T) {
	f := Parse("auto lo\niface lo inet loopback\n\nauto eth0\niface eth0 inet dhcp\n")
	if err := f.SetInterface(Interface{Name: "eth0", Auto: true, Family: "inet", Method: "static",
		Address: "192.168.1.5/24", Gateway: "192.168.1.1", DNS: []string{"192.168.1.1", "2606:4700:4700::1111"}}); err != nil {
		t.Fatal(err)
	}
	want := "auto lo\niface lo inet loopback\n\nauto eth0\niface eth0 inet static\n\taddress 192.168.1.5/24\n\tgateway 192.168.1.1\n" +
		"\tdns-nameservers 192.168.1.1 2606:4700:4700::1111\n"
	if got := f.Render(); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	got := Parse(f.Render()).Interfaces()
	if len(got) != 2 || strings.Join(got[1].DNS, " ") != "192.168.1.1 2606:4700:4700::1111" || got[1].Extra != 0 {
		t.Errorf("read back: %+v", got)
	}
	// Changed: replaced in place, not a second line.
	f.SetInterface(Interface{Name: "eth0", Auto: true, Family: "inet", Method: "static",
		Address: "192.168.1.5/24", Gateway: "192.168.1.1", DNS: []string{"9.9.9.9"}})
	if r := f.Render(); strings.Count(r, "dns-nameservers") != 1 || !strings.Contains(r, "\tdns-nameservers 9.9.9.9\n") {
		t.Errorf("changed:\n%s", r)
	}
	// Emptied: gone.
	f.SetInterface(Interface{Name: "eth0", Auto: true, Family: "inet", Method: "static", Address: "192.168.1.5/24"})
	if r := f.Render(); strings.Contains(r, "dns-nameservers") {
		t.Errorf("emptied:\n%s", r)
	}
	// Somebody's own on a DHCP stanza: shown as theirs, kept through an edit.
	d := Parse("auto eth1\niface eth1 inet dhcp\n\tdns-nameservers 1.1.1.1\n")
	if i := d.Interfaces()[0]; len(i.DNS) != 0 || i.Extra != 1 {
		t.Errorf("on DHCP: %+v", i)
	}
	d.SetInterface(Interface{Name: "eth1", Auto: false, Family: "inet", Method: "dhcp"})
	if r := d.Render(); !strings.Contains(r, "\tdns-nameservers 1.1.1.1\n") {
		t.Errorf("a DHCP stanza's own line was dropped:\n%s", r)
	}
	// What a DNS server may be: an address, three at most.
	for _, bad := range [][]string{{"1.1.1.1", "8.8.8.8", "9.9.9.9", "1.0.0.1"}, {"dns.example"}, {"1.1.1.1\n\tup rm -rf /"}, {""}} {
		err := Parse("").SetInterface(Interface{Name: "eth0", Family: "inet", Method: "static", Address: "10.0.0.2/24", DNS: bad})
		if err == nil {
			t.Errorf("%q taken", bad)
		}
	}
}
