package ifupdown

import "testing"

func TestAStanzaIsPutBackAsItWas(t *testing.T) {
	before := "auto lo\niface lo inet loopback\n\nauto eth1\niface eth1 inet dhcp\n    pre-up true\n\nauto eth0\niface eth0 inet dhcp\n"
	now := Parse(before)
	now.SetInterface(Interface{Name: "eth1", Auto: true, Family: "inet", Method: "static",
		Address: "192.168.50.1", Netmask: "255.255.255.0"})
	now.SetInterface(Interface{Name: "eth0", Auto: true, Family: "inet", Method: "static",
		Address: "192.168.1.5", Netmask: "255.255.255.0"}) // a later edit to another port
	now.ReplaceStanza("eth1", Parse(before).Stanza("eth1"))
	want := "auto lo\niface lo inet loopback\n\nauto eth1\niface eth1 inet dhcp\n    pre-up true\n\n" +
		"auto eth0\niface eth0 inet static\n\taddress 192.168.1.5\n\tnetmask 255.255.255.0\n"
	if got := now.Render(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestAStanzaThatWasNotThereIsRemoved(t *testing.T) {
	before := "auto lo\niface lo inet loopback\n\nauto eth0\niface eth0 inet dhcp\n"
	now := Parse(before)
	now.SetInterface(Interface{Name: "eth1", Auto: true, Family: "inet", Method: "static",
		Address: "192.168.50.1", Netmask: "255.255.255.0"})
	now.ReplaceStanza("eth1", Parse(before).Stanza("eth1"))
	if got := now.Render(); got != before {
		t.Errorf("got:\n%q\nwant:\n%q", got, before)
	}
}

func TestAnAutoLineNamingOthersKeepsThem(t *testing.T) {
	now := Parse("auto lo eth1 eth2\niface lo inet loopback\n\niface eth1 inet static\n    address 192.168.50.1\n\niface eth2 inet dhcp\n")
	now.ReplaceStanza("eth1", nil)
	want := "auto lo eth2\niface lo inet loopback\n\n\niface eth2 inet dhcp\n"
	if got := now.Render(); got != want {
		t.Errorf("got:\n%q\nwant:\n%q", got, want)
	}
	st := Parse("auto lo eth1\niface eth1 inet dhcp\n").Stanza("eth1")
	if len(st) != 2 || st[0].Raw != "auto eth1" {
		t.Errorf("%+v", st)
	}
}
