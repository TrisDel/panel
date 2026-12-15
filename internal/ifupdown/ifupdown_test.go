package ifupdown

import (
	"strings"
	"testing"
)

/* A real /etc/network/interfaces, with the awkward parts a
 * hand-written one has: a comment, an option the panel has never heard of,
 * and an interface that is not managed by the panel at all.
 */
const realFile = `# /etc/network/interfaces

auto lo
iface lo inet loopback

auto eth0
iface eth0 inet dhcp

auto eth1
iface eth1 inet static
	address 192.168.50.1
	netmask 255.255.255.0
	pre-up /usr/local/sbin/warm-the-switch

iface eth2 inet manual
`

func TestARoundTripChangesNothing(t *testing.T) {
	/* The commit path compares a candidate against what is installed, so
	 * a file that differed on a round trip would reconfigure the network
	 * on every poll.
	 */
	got := Parse(realFile).Render()
	if got != realFile {
		t.Fatalf("the file changed by being read and written:\n--- want ---\n%s\n--- got ---\n%s",
			realFile, got)
	}
}

func TestAnUnknownOptionSurvives(t *testing.T) {
	/* The reason the model is lines rather than fields. `pre-up` is
	 * somebody's, the panel has never heard of it, and dropping it while
	 * changing an address is how a panel silently removes the line
	 * holding the network up.
	 */
	f := Parse(realFile)
	if err := f.SetInterface(Interface{
		Name: "eth1", Auto: true, Family: "inet", Method: "static",
		Address: "10.0.0.1", Netmask: "255.255.255.0",
	}); err != nil {
		t.Fatal(err)
	}
	out := f.Render()
	if !strings.Contains(out, "pre-up /usr/local/sbin/warm-the-switch") {
		t.Fatalf("an option the panel does not understand was dropped:\n%s", out)
	}
	if !strings.Contains(out, "address 10.0.0.1") {
		t.Fatalf("the address was not changed:\n%s", out)
	}
	if strings.Contains(out, "192.168.50.1") {
		t.Fatalf("the old address is still there:\n%s", out)
	}
}

func TestOtherInterfacesAreUntouched(t *testing.T) {
	f := Parse(realFile)
	f.SetInterface(Interface{
		Name: "eth1", Auto: true, Family: "inet", Method: "dhcp",
	})
	out := f.Render()
	for _, want := range []string{
		"iface lo inet loopback", "iface eth0 inet dhcp", "iface eth2 inet manual",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("changing eth1 disturbed %q:\n%s", want, out)
		}
	}
	/* Switching to DHCP must take the static options with it -- an
	 * address left behind under a dhcp stanza is a line ifupdown ignores
	 * and a person reading the file misreads. */
	if strings.Contains(out, "address 192.168.50.1") {
		t.Errorf("the static address survived a switch to DHCP:\n%s", out)
	}
}

func TestReadingTheStanzas(t *testing.T) {
	got := Parse(realFile).Interfaces()
	if len(got) != 4 {
		t.Fatalf("expected four interfaces, got %d: %+v", len(got), got)
	}
	var eth1 *Interface
	for i := range got {
		if got[i].Name == "eth1" {
			eth1 = &got[i]
		}
	}
	if eth1 == nil {
		t.Fatal("eth1 was not read")
	}
	if eth1.Address != "192.168.50.1" || eth1.Netmask != "255.255.255.0" {
		t.Fatalf("eth1 read wrong: %+v", eth1)
	}
	if !eth1.Auto {
		t.Error("eth1 has an auto line and was not reported as automatic")
	}
	/* The count of options the form does not show. A page that hides a
	 * pre-up should say so rather than let somebody believe they are
	 * looking at the whole stanza. */
	if eth1.Extra != 1 {
		t.Errorf("expected one unshown option, got %d", eth1.Extra)
	}
}

func TestANewInterfaceIsAppended(t *testing.T) {
	// An interface the kernel has and the file does not is exactly what
	// somebody configuring a spare port is looking at.
	f := Parse(realFile)
	if err := f.SetInterface(Interface{
		Name: "eth3", Auto: true, Family: "inet", Method: "static",
		Address: "10.9.0.1/24",
	}); err != nil {
		t.Fatal(err)
	}
	out := f.Render()
	if !strings.Contains(out, "auto eth3") || !strings.Contains(out, "iface eth3 inet static") {
		t.Fatalf("the new stanza is missing:\n%s", out)
	}
}

func TestAStaticInterfaceNeedsAnAddress(t *testing.T) {
	f := Parse(realFile)
	if err := f.SetInterface(Interface{
		Name: "eth1", Family: "inet", Method: "static",
	}); err == nil {
		t.Fatal("a static interface with no address was accepted")
	}
	// And an address with no prefix needs a netmask, which is the form
	// ifupdown has taken for twenty years.
	if err := f.SetInterface(Interface{
		Name: "eth1", Family: "inet", Method: "static", Address: "10.0.0.1",
	}); err == nil {
		t.Fatal("an address with neither prefix nor netmask was accepted")
	}
	// Both forms are current and a person will type whichever they know.
	if err := f.SetInterface(Interface{
		Name: "eth1", Family: "inet", Method: "static", Address: "10.0.0.1/24",
	}); err != nil {
		t.Fatalf("a CIDR address was refused: %v", err)
	}
}

func TestEvaluateSeesTheCallerStaying(t *testing.T) {
	f := Parse(realFile)
	d := f.Evaluate("192.168.50.133:54321")
	if d.Strands {
		t.Fatalf("a caller on eth1's own network was reported as stranded: %+v", d)
	}
	if !d.Certain {
		t.Errorf("a static address covering the caller is a certain answer: %+v", d)
	}
}

func TestEvaluateSeesTheCallerLeaving(t *testing.T) {
	/* The case the rollback timer exists for: an address change that
	 * moves the machine off the network the caller is on.
	 */
	f := Parse("auto eth1\niface eth1 inet static\n\taddress 10.9.9.1\n\tnetmask 255.255.255.0\n")
	d := f.Evaluate("192.168.50.133:54321")
	if !d.Strands {
		t.Fatalf("a caller on a network no interface serves was not reported: %+v", d)
	}
	if !d.Certain {
		t.Errorf("with only static addresses the answer is certain: %+v", d)
	}
}

func TestDHCPMakesTheAnswerUncertain(t *testing.T) {
	/* An interface that takes its address from DHCP has no address in the
	 * file, so what it will be reachable on is not something this can
	 * read. Saying "I cannot tell" is the honest answer and is why
	 * Certain exists at all.
	 */
	f := Parse("auto eth0\niface eth0 inet dhcp\n")
	d := f.Evaluate("192.168.50.133:54321")
	if d.Certain {
		t.Fatalf("a DHCP interface cannot give a certain answer: %+v", d)
	}
	if d.Strands {
		t.Errorf("uncertain must not mean stranded -- the commit would be refused: %+v", d)
	}
}

func TestAnUnknownCallerIsUncertainNotStranded(t *testing.T) {
	// Over a unix socket there is no address. Refusing every change from
	// a caller whose address is unknown would make the panel unusable.
	d := Parse(realFile).Evaluate("")
	if d.Certain {
		t.Error("an unknown caller cannot give a certain answer")
	}
	if d.Strands {
		t.Error("an unknown caller must not be reported as stranded")
	}
}

func TestLoopbackIsNeverStranded(t *testing.T) {
	d := Parse(realFile).Evaluate("127.0.0.1:8443")
	if d.Strands {
		t.Error("a request from the machine itself cannot be cut off by an interface change")
	}
}
