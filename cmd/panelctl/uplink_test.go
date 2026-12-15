package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/conf"
	"panel/internal/firstboot"
)

/* Bringing the ports up (`panelctl ifaces up`, 1.98.0) writes
 * /etc/network/interfaces -- the operator's
 * file, and on an appliance the one whose absence removes every remote way
 * of fixing anything. So these are mostly about what must NOT change.
 *
 * It goes through internal/ifupdown, the same package the panel's own
 * network page writes through, rather than appending to the file. The live
 * image therefore exercises the path the panel uses when it manages the
 * machine for real, instead of a parallel one that can drift.
 */
func uplinkFixture(t *testing.T, interfaces string) (*conf.Conf, string) {
	t.Helper()
	dir := t.TempDir()
	ifPath := filepath.Join(dir, "interfaces")
	if err := os.WriteFile(ifPath, []byte(interfaces), 0o644); err != nil {
		t.Fatal(err)
	}
	confPath := filepath.Join(dir, "panel.conf")
	body := "interfaces_conf = " + ifPath + "\n"
	if err := os.WriteFile(confPath, []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
	c, err := conf.Load(confPath)
	if err != nil {
		t.Fatal(err)
	}
	return c, ifPath
}

// A PATH holding stub ifup/ifdown that record what they were asked to do.
func stubIfupdown(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(bin, "calls.log")
	for _, name := range []string{"ifup", "ifdown"} {
		script := "#!/bin/sh\necho \"" + name + " $*\" >> " + log + "\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return log
}

func TestEveryPortBecomesAHotplugDHCPClientAndIsBroughtUp(t *testing.T) {
	c, ifPath := uplinkFixture(t, "auto lo\niface lo inet loopback\n")
	log := stubIfupdown(t)

	if err := upEveryPort(c, []string{"enp2s0", "enp3s0"}); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, ifPath)
	for _, want := range []string{"allow-hotplug enp2s0\niface enp2s0 inet dhcp",
		"allow-hotplug enp3s0\niface enp3s0 inet dhcp"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q from:\n%s", want, got)
		}
	}
	// Not `auto`: a port with no cable must not hold the boot.
	if strings.Contains(got, "auto enp") {
		t.Errorf("a port is auto:\n%s", got)
	}
	calls := readFile(t, log)
	for _, want := range []string{"ifup enp2s0", "ifup enp3s0"} {
		if !strings.Contains(calls, want) {
			t.Errorf("%s was not run: %q", want, calls)
		}
	}
}

/* THE REST OF THE FILE SURVIVES, and a port it already names is left as it
 * is: run again from the console, this must not turn a LAN port set up by
 * switching Router on back into a DHCP client. */
func TestPortsTheFileNamesAreLeftAlone(t *testing.T) {
	original := `# The operator's own note, which must survive.
auto lo
iface lo inet loopback

auto eth9
iface eth9 inet static
    address 192.168.50.1
    netmask 255.255.255.0
    some-directive-we-do-not-model yes
`
	c, ifPath := uplinkFixture(t, original)
	stubIfupdown(t)
	if err := upEveryPort(c, []string{"eth9", "enp3s0"}); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, ifPath)
	if !strings.HasPrefix(got, original) {
		t.Errorf("the file as it was is not kept:\n%s", got)
	}
	if strings.Contains(got, "iface eth9 inet dhcp") {
		t.Errorf("the static port was made a DHCP client:\n%s", got)
	}
	if !strings.Contains(got, "iface enp3s0 inet dhcp") {
		t.Errorf("the new port was not added:\n%s", got)
	}
}

// Twice leaves one stanza per port, and nothing written the second time.
func TestBringingThePortsUpTwiceLeavesOneStanza(t *testing.T) {
	c, ifPath := uplinkFixture(t, "auto lo\niface lo inet loopback\n")
	stubIfupdown(t)
	for i := 0; i < 2; i++ {
		if err := upEveryPort(c, []string{"enp3s0"}); err != nil {
			t.Fatal(err)
		}
	}
	got := readFile(t, ifPath)
	if n := strings.Count(got, "iface enp3s0"); n != 1 {
		t.Errorf("%d stanzas for enp3s0:\n%s", n, got)
	}
}

func TestAMissingIfupIsReported(t *testing.T) {
	c, _ := uplinkFixture(t, "auto lo\niface lo inet loopback\n")
	t.Setenv("PATH", t.TempDir())
	if err := upEveryPort(c, []string{"enp3s0"}); err == nil || !strings.Contains(err.Error(), "ifup") {
		t.Errorf("a missing ifup was not reported: %v", err)
	}
}

func TestARefusedInterfaceNameWritesNothing(t *testing.T) {
	c, ifPath := uplinkFixture(t, "auto lo\niface lo inet loopback\n")
	stubIfupdown(t)
	if err := upEveryPort(c, []string{"not a name"}); err == nil {
		t.Fatal("a name with spaces was accepted")
	}
	if got := readFile(t, ifPath); got != "auto lo\niface lo inet loopback\n" {
		t.Errorf("the file was changed:\n%s", got)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

/* A port named only on a line naming several ("auto lo eth0 eth1") gets
 * its stanza and the line is left as it is; one with only an inet6 stanza
 * gets an IPv4 one (review, 1.98.0). */
func TestAPortOnASharedAutoLineGetsOnlyItsStanza(t *testing.T) {
	original := "auto lo eth0 eth1\niface lo inet loopback\n\niface eth0 inet dhcp\n\niface eth2 inet6 auto\n"
	c, ifPath := uplinkFixture(t, original)
	stubIfupdown(t)
	if err := upEveryPort(c, []string{"eth0", "eth1", "eth2"}); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, ifPath)
	if !strings.HasPrefix(got, original) {
		t.Errorf("the file as it was is not kept:\n%s", got)
	}
	want := original + "\niface eth1 inet dhcp\n\nallow-hotplug eth2\niface eth2 inet dhcp\n"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestWiFiIsNotMadeADHCPClient(t *testing.T) {
	sys := t.TempDir()
	os.MkdirAll(filepath.Join(sys, "class/net/wlan0/phy80211"), 0o755)
	os.MkdirAll(filepath.Join(sys, "class/net/eth0"), 0o755)
	got := wiredPorts(sys, []firstboot.Port{{Name: "eth0"}, {Name: "wlan0"}})
	if len(got) != 1 || got[0] != "eth0" {
		t.Errorf("wired ports: %v", got)
	}
}
