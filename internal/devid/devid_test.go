package devid

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

/* The values below are what real clients sent to dnsmasq 2.91 on the veth
 * lab, captured through dhcp-script (1.91.8). Where a rule is marked
 * "measured", this is the measurement. */
func TestWhatRealClientsSentIsRecognised(t *testing.T) {
	for _, c := range []struct {
		name string
		seen Seen
		want string
	}{
		{"busybox udhcpc", Seen{Options: "1,3,6,12,15,28,42", Vendor: "udhcp 1.36.1", Hostname: "espthing"},
			"Embedded Linux device"},
		{"ISC dhclient", Seen{Options: "1,28,2,3,15,6,119,12,44,47,26,121,42", Hostname: "vm"},
			"Linux machine"},
		{"dhcpcd 10.0.6", Seen{Options: "1,121,3,6,12,15,26,28,33,51,54,58,59,119"},
			"Linux machine"},
		// The operator's laptop, Ubuntu's dhcpcd 10.3.0 (1.91.9): the same
		// first nine options, then a different tail.
		{"dhcpcd 10.3.0", Seen{Options: "1,121,3,6,12,15,26,28,33,42,54,119", Hostname: "star"},
			"Linux machine"},
	} {
		if got, _ := Classify(c.seen, ""); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestTheStrongerSignalWins(t *testing.T) {
	// The vendor class is the client saying what it is; a hostname is a
	// name somebody may have changed. When they disagree, the first wins.
	got, basis := Classify(Seen{Vendor: "MSFT 5.0", Hostname: "iPhone-of-Sam"}, "")
	if got != "Windows PC" || !strings.Contains(basis, "vendor class") {
		t.Errorf("got %q from %q", got, basis)
	}
	got, basis = Classify(Seen{Hostname: "Sams-iPhone", Options: "1,121,3,6,15,108,114,119,252,95,44,46"}, "")
	if got != "iPhone" || !strings.Contains(basis, "name") {
		t.Errorf("got %q from %q", got, basis)
	}
	got, _ = Classify(Seen{Options: "1,121,3,6,15,108,114,119,252,95,44,46"}, "")
	if got != "Apple device" {
		t.Errorf("an Apple request pattern with no name: %q", got)
	}
	got, basis = Classify(Seen{}, "Raspberry Pi Trading")
	if got != "Raspberry Pi" || !strings.Contains(basis, "maker") {
		t.Errorf("got %q from %q", got, basis)
	}
}

func TestAnUnknownDeviceIsNotGuessedAt(t *testing.T) {
	for _, s := range []Seen{
		{},
		{Hostname: "switch"},
		{Hostname: "echo-server"},
		{Options: "1,3,6"},
		{Vendor: "something nobody has seen"},
	} {
		if got, basis := Classify(s, "Some Maker"); got != "" || basis != "" {
			t.Errorf("%+v was guessed as %q (%s)", s, got, basis)
		}
	}
}

func TestMakersAreShortened(t *testing.T) {
	for in, want := range map[string]string{
		"Apple, Inc.":                   "Apple",
		"Samsung Electronics Co.,Ltd":   "Samsung",
		"TP-LINK TECHNOLOGIES CO.,LTD.": "TP-Link",
		"Raspberry Pi Trading Ltd":      "Raspberry Pi Trading",
		"Espressif Inc.":                "Espressif",
		"Sony Corporation":              "Sony",
		"AVM GmbH":                      "AVM",
		"Intel Corporate":               "Intel Corporate",
		"HP Inc.":                       "HP",
	} {
		if got := ShortMaker(in); got != want {
			t.Errorf("ShortMaker(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestARandomisedAddressHasNoMaker(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "oui.csv"), []byte(
		"Registry,Assignment,Organization Name,Organization Address\n"+
			"MA-L,DCA632,Raspberry Pi Trading Ltd,\"Maurice Wilkes Building, Cambridge GB\"\n"+
			// A prefix that, read without the private bit, collides.
			"MA-L,DAA632,Somebody Else Ltd,Nowhere\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "oui36.csv"), []byte(
		"Registry,Assignment,Organization Name,Organization Address\n"+
			"MA-S,DCA632ABC,A Smaller Registrant GmbH,Somewhere\n"), 0o644)
	id := &Identifier{OUIDir: dir, SeenDir: t.TempDir()}

	if got := id.Identify("dc:a6:32:01:02:03", ""); got.Maker != "Raspberry Pi Trading" || got.PrivateMAC {
		t.Errorf("a registered address: %+v", got)
	}
	if got := id.Identify("dc:a6:32:ab:c1:23", ""); got.Maker != "A Smaller Registrant" {
		t.Errorf("the longest registration should win: %+v", got)
	}
	if got := id.Identify("52:54:00:12:34:56", ""); got.Kind != "QEMU/KVM virtual interface" || !got.PrivateMAC {
		t.Errorf("a QEMU/KVM address: %+v", got)
	}
	got := id.Identify("da:a6:32:01:02:03", "")
	if !got.PrivateMAC || got.Maker != "" {
		t.Errorf("a locally administered address was given a maker: %+v", got)
	}
}

func TestWhatTheScriptWroteIsRead(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "d6-84-c4-b0-fe-3d"), []byte(
		"options=1,3,6,12,15,28,42\nvendor=udhcp 1.36.1\nhostname=espthing\nseen=1790497376\n"), 0o644)
	id := &Identifier{OUIDir: t.TempDir(), SeenDir: dir}
	got := id.Identify("D6:84:C4:B0:FE:3D", "")
	if got.Kind != "Embedded Linux device" || !got.PrivateMAC {
		t.Errorf("%+v", got)
	}
	// The lease file's name is used when the device's record has none.
	got = id.Identify("02:00:00:00:00:01", "DESKTOP-4F7Q2ZB")
	if got.Kind != "Windows PC" {
		t.Errorf("the lease's hostname was not used: %+v", got)
	}
	// Not a MAC: never becomes a path.
	if _, err := ReadSeen(dir, "../../etc/passwd"); err == nil {
		t.Error("a path was read as a MAC")
	}
}

/* The registry held small (1.189.0): the longest registration first --
 * MA-S over MA-M over MA-L -- in any case and with any separator, each
 * maker's name kept once however many prefixes it has; and a lookup makes
 * no strings, since it runs for every device on every pulse. */
func TestTheRegistryIsHeldSmallAndAnswersTheSame(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "oui.csv"), []byte(
		"Registry,Assignment,Organization Name,Organization Address\n"+
			"MA-L,F0D5BF,\"Apple, Inc.\",x\n"+
			"MA-L,A4C361,\"Apple, Inc.\",x\n"+
			"MA-L,001122,CIMSYS Inc,x\n"+
			"MA-L,70B3D5,IEEE Registration Authority,x\n"+
			"MA-L,AABBCC,Private,x\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "mam.csv"), []byte(
		"Registry,Assignment,Organization Name,Organization Address\n"+
			"MA-M,0011223,Smaller Maker GmbH,x\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "oui36.csv"), []byte(
		"Registry,Assignment,Organization Name,Organization Address\n"+
			"MA-S,70B3D5F2C,Smallest Maker Ltd,x\n"), 0o644)
	id := &Identifier{OUIDir: dir, SeenDir: t.TempDir()}
	for mac, want := range map[string]string{
		"f0:d5:bf:12:34:56": "Apple", "A4-C3-61-00-00-01": "Apple", "a4c3.6100.0001": "Apple",
		"00:11:22:33:44:55": "Smaller Maker", "00:11:22:43:44:55": "Cimsys",
		"70:b3:d5:f2:c1:23": "Smallest Maker", "70:b3:d5:f2:d1:23": "IEEE Registration Authority",
		"aa:bb:cc:00:00:01": "", "00:11:22:33:44": "", "00:11:22:33:44:55:66": "", "zz:11:22:33:44:55": "",
	} {
		if got := id.Maker(mac); got != want {
			t.Errorf("Maker(%q) = %q, want %q", mac, got, want)
		}
	}
	if len(id.reg.names) != 5 {
		t.Errorf("%d names kept for 5 makers: %v", len(id.reg.names), id.reg.names)
	}
	if n := testing.AllocsPerRun(100, func() { id.Maker("f0:d5:bf:12:34:56") }); n != 0 {
		t.Errorf("a lookup makes %v allocations", n)
	}
}
