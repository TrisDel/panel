package dnsmasqconf

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

/* checkWithRealDnsmasq asks dnsmasq whether it would accept the file.
 *
 * `--test` checks the grammar and exits, which is what makes check/commit/
 * confirm possible for this daemon as it is for nftables. It does not catch
 * everything -- a config with both bind-interfaces and bind-dynamic passes
 * --test and then refuses to start -- so where a test cares about startup
 * it runs the daemon instead. Both failure modes have bitten this code.
 */
func checkWithRealDnsmasq(t *testing.T, body string) {
	t.Helper()
	bin, err := exec.LookPath("dnsmasq")
	if err != nil {
		t.Skip("dnsmasq not on PATH; cannot check the rendered config")
	}
	dir := t.TempDir()
	body = ownBlocklistDir(t, body)
	path := filepath.Join(dir, "dnsmasq.conf")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(bin, "-C", path, "--test").CombinedOutput()
	if err != nil {
		t.Fatalf("dnsmasq rejected the rendered config:\n%s\n--- config ---\n%s", out, body)
	}
}

/* ownBlocklistDir points a rendered config's conf-dir at a directory of the
 * test's own.
 *
 * Default() names /var/db/panel/blocklists, and dnsmasq refuses a conf-dir
 * that does not exist. These tests used to pass only because some OTHER
 * package's tests had created that real directory first -- they failed the
 * moment `make check` ran on a machine with no /var/db/panel, and only
 * then, which is the worst kind of dependency: on order and on history.
 * Found at 1.91.4, when a startup test that had never been able to fail
 * started working and failed on it.
 */
func ownBlocklistDir(t *testing.T, body string) string {
	t.Helper()
	return strings.ReplaceAll(body, "conf-dir=/var/db/panel/blocklists",
		"conf-dir="+t.TempDir())
}

func TestDefaultRendersAndDnsmasqAcceptsIt(t *testing.T) {
	c := Default("eth1", "192.168.50.1")
	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	checkWithRealDnsmasq(t, out)

	// The pool has to be in the LAN's own /24, or clients get addresses
	// they cannot use.
	if !strings.Contains(out, "dhcp-range=192.168.50.100,192.168.50.200,12h") {
		t.Fatalf("the derived pool is wrong:\n%s", out)
	}
	// And the appliance has to be handed out as router and resolver, which
	// is the whole point of it being one.
	if !strings.Contains(out, "option:router,192.168.50.1") {
		t.Fatalf("clients are not told to route through this machine:\n%s", out)
	}
	if !strings.Contains(out, "option:dns-server,192.168.50.1") {
		t.Fatalf("clients are not told to resolve through this machine:\n%s", out)
	}
}

func TestNamedUpstreamsGetNoResolv(t *testing.T) {
	/* The finding that prompted this package.
	 *
	 * Without no-resolv, dnsmasq uses the configured servers *and*
	 * everything in /etc/resolv.conf -- on an appliance, whatever the
	 * uplink's DHCP supplied. A daemon configured with two upstreams was
	 * observed using four, three inherited, with no way to tell which
	 * answered a given query.
	 */
	c := Default("eth1", "192.168.50.1")
	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "no-resolv") {
		t.Fatalf("upstreams are named but /etc/resolv.conf is still used:\n%s", out)
	}
	if !strings.Contains(out, "server=1.1.1.1") || !strings.Contains(out, "server=9.9.9.9") {
		t.Fatalf("the configured upstreams are missing:\n%s", out)
	}
	checkWithRealDnsmasq(t, out)
}

func TestNoUpstreamsMeansNoNoResolv(t *testing.T) {
	// Using the uplink's resolvers is a legitimate choice, and no-resolv
	// with no servers would leave dnsmasq with nowhere to ask at all.
	c := Default("eth1", "192.168.50.1")
	c.Upstreams = nil
	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "no-resolv") {
		t.Fatalf("no upstreams are configured, so resolv.conf must still be used:\n%s", out)
	}
	checkWithRealDnsmasq(t, out)
}

func TestTheConfigActuallyStarts(t *testing.T) {
	/* --test is not enough, and this test exists because of a real
	 * mistake: a config with both bind-interfaces and bind-dynamic passes
	 * --test and then the daemon exits with "cannot set --bind-interfaces
	 * and --bind-dynamic". Grammar and startup are different questions.
	 */
	bin, err := exec.LookPath("dnsmasq")
	if err != nil {
		t.Skip("no dnsmasq")
	}
	c := Default("lo", "127.0.0.1")
	// Moved off the real ports and paths so this cannot disturb the
	// machine running the tests.
	c.DHCPFrom, c.DHCPTo = "127.0.0.50", "127.0.0.60"
	dir := t.TempDir()
	c.LogFacility = filepath.Join(dir, "dns.log")

	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "dnsmasq.conf")
	body := ownBlocklistDir(t, out) + "\nport=15399\npid-file=" + filepath.Join(dir, "pid") +
		"\ndhcp-leasefile=" + filepath.Join(dir, "leases") + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	if out, exited := runsFor(t, bin, path, 1500*time.Millisecond); exited {
		t.Fatalf("dnsmasq accepted the config and then refused to start:\n%s\n%s", out, body)
	}
}

/* runsFor starts dnsmasq on a config and reports whether it exited within
 * d, with what it said.
 *
 * The check this replaces read cmd.ProcessState after a sleep -- which Go
 * only fills in after Wait(), so it was always nil and the test could never
 * fail. Found at 1.91.4 while writing the test below, which was meant to
 * fail on bind-interfaces and did not until this was fixed.
 */
func runsFor(t *testing.T, bin, path string, d time.Duration) (string, bool) {
	t.Helper()
	var out strings.Builder
	cmd := exec.Command(bin, "-C", path, "-d")
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	select {
	case <-done:
		return out.String(), true
	case <-time.After(d):
		cmd.Process.Kill()
		<-done
		return out.String(), false
	}
}

/* THE LAN INTERFACE MAY NOT EXIST YET WHEN DNSMASQ STARTS.
 *
 * Found on the first appliance installed from the live image (1.91.3):
 *
 *	dnsmasq[389]: unknown interface enp2s0
 *	dnsmasq[389]: FAILED to start up
 *
 * at boot, and then started fine by hand a minute later. With
 * bind-interfaces a named interface that is not there is fatal, so the LAN
 * had no DHCP until somebody pressed a button. bind-dynamic warns and binds
 * the interface when it appears. The daemon has to STAY UP here -- the
 * question the boot asked.
 */
func TestTheConfigStartsBeforeTheLanInterfaceExists(t *testing.T) {
	bin, err := exec.LookPath("dnsmasq")
	if err != nil {
		t.Skip("no dnsmasq")
	}
	if os.Geteuid() != 0 {
		t.Skip("dnsmasq needs root to start; not run")
	}
	c := Default("pnl-notyet0", "192.168.50.1")
	dir := t.TempDir()
	c.LogFacility = filepath.Join(dir, "dns.log")
	c.BlocklistDir = dir
	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "dnsmasq.conf")
	body := out + "\nport=15398\npid-file=" + filepath.Join(dir, "pid") +
		"\ndhcp-leasefile=" + filepath.Join(dir, "leases") + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if said, exited := runsFor(t, bin, path, 1500*time.Millisecond); exited {
		t.Fatalf("dnsmasq refused to start because the LAN interface is not up "+
			"yet -- the boot race:\n%s", said)
	}
}

func TestAReversedPoolIsRefused(t *testing.T) {
	// dnsmasq refuses this at startup, by which point the LAN has no DHCP
	// -- a much worse way to find out than a message on a form.
	c := Default("eth1", "192.168.50.1")
	c.DHCPFrom, c.DHCPTo = "192.168.50.200", "192.168.50.100"
	if errs := c.Validate(); len(errs) == 0 {
		t.Fatal("a backwards pool was accepted")
	}
}

func TestTwoStaticLeasesForOneMACAreRefused(t *testing.T) {
	/* dnsmasq takes the first and ignores the rest, so the second entry
	 * looks configured and does nothing. Refusing it is better than
	 * silently dropping it.
	 */
	c := Default("eth1", "192.168.50.1")
	c.StaticLeases = []StaticLease{
		{MAC: "aa:bb:cc:dd:ee:01", Address: "192.168.50.10"},
		{MAC: "AA:BB:CC:DD:EE:01", Address: "192.168.50.11"},
	}
	errs := c.Validate()
	if len(errs) == 0 {
		t.Fatal("a duplicate hardware address was accepted")
	}
	// Case must not be a way around it: dnsmasq compares these
	// case-insensitively.
	var found bool
	for _, e := range errs {
		if strings.Contains(e.Reason, "already has a static lease") {
			found = true
		}
	}
	if !found {
		t.Fatalf("refused, but not for the duplicate: %v", errs)
	}
}

func TestStaticLeasesRenderStably(t *testing.T) {
	/* The commit path compares a candidate against what is installed, so a
	 * file that differed only in ordering would reload dnsmasq on every
	 * poll -- and a reload drops the cache, which is the thing clients are
	 * pointed here for.
	 */
	c := Default("eth1", "192.168.50.1")
	c.StaticLeases = []StaticLease{
		{MAC: "bb:bb:cc:dd:ee:02", Address: "192.168.50.11", Name: "second"},
		{MAC: "aa:bb:cc:dd:ee:01", Address: "192.168.50.10", Name: "first"},
	}
	a, err := c.Render(time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	c.StaticLeases[0], c.StaticLeases[1] = c.StaticLeases[1], c.StaticLeases[0]
	b, err := c.Render(time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatal("the same leases in a different order rendered differently")
	}
	checkWithRealDnsmasq(t, a)
}

func TestCacheSizeZeroMeansDefaultNotDisabled(t *testing.T) {
	/* cache-size=0 disables the cache in dnsmasq. An unset field must not
	 * mean that: somebody who has never touched the setting has not asked
	 * for an uncached resolver, and caching is most of the reason clients
	 * are pointed at this machine.
	 */
	c := Default("eth1", "192.168.50.1")
	c.CacheSize = 0
	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	/* Checked line by line, ignoring comments.
	 *
	 * A substring match caught the renderer's own explanatory comment,
	 * which mentions cache-size=0 in order to say why zero is not written
	 * out. The test was wrong, not the output -- but a test that fails on
	 * a comment would also pass if the comment were removed and the bug
	 * introduced, so it needed fixing rather than loosening.
	 */
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if strings.Contains(line, "cache-size") {
			t.Fatalf("an unset cache size wrote a directive: %q", line)
		}
	}
	checkWithRealDnsmasq(t, out)
}

func TestUpstreamWithAPort(t *testing.T) {
	c := Default("eth1", "192.168.50.1")
	c.Upstreams = []string{"10.0.0.53#5353"}
	if errs := c.Validate(); len(errs) > 0 {
		t.Fatalf("address#port is dnsmasq's own syntax: %v", errs)
	}
	c.Upstreams = []string{"10.0.0.53#not-a-port"}
	if errs := c.Validate(); len(errs) == 0 {
		t.Fatal("a nonsense port was accepted")
	}
}

func TestServingEveryInterfaceIsNotPossible(t *testing.T) {
	// An empty interface would leave dnsmasq listening everywhere, which
	// on an appliance is a DHCP server and an open resolver on the uplink.
	c := Default("", "192.168.50.1")
	if errs := c.Validate(); len(errs) == 0 {
		t.Fatal("a config with no interface was accepted")
	}
}

func TestLocalNamesRenderAndDnsmasqAcceptsThem(t *testing.T) {
	c := Default("eth1", "192.168.50.1")
	c.LocalNames = []LocalName{
		{Name: "nas.lan", Address: "10.0.0.14"},
		{Name: "printer.lan", Address: "10.0.0.22"},
	}
	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "address=/nas.lan/10.0.0.14") {
		t.Fatalf("the local name did not render:\n%s", out)
	}
	checkWithRealDnsmasq(t, out)
}

func TestLocalNamesRenderStably(t *testing.T) {
	/* Same reasoning as the static leases: the commit path compares a
	 * candidate against what is installed, and a file differing only in
	 * ordering would restart dnsmasq on every poll -- which drops the
	 * cache clients are pointed here for.
	 */
	c := Default("eth1", "192.168.50.1")
	c.LocalNames = []LocalName{
		{Name: "printer.lan", Address: "10.0.0.22"},
		{Name: "nas.lan", Address: "10.0.0.14"},
	}
	a, _ := c.Render(time.Unix(0, 0))
	c.LocalNames[0], c.LocalNames[1] = c.LocalNames[1], c.LocalNames[0]
	b, _ := c.Render(time.Unix(0, 0))
	if a != b {
		t.Fatal("the same names in a different order rendered differently")
	}
}

func TestTwoAddressesForOneNameAreRefused(t *testing.T) {
	// dnsmasq answers with whichever it read last, which is not a choice
	// anybody made.
	c := Default("eth1", "192.168.50.1")
	c.LocalNames = []LocalName{
		{Name: "nas.lan", Address: "10.0.0.14"},
		{Name: "NAS.LAN", Address: "10.0.0.15"},
	}
	if errs := c.Validate(); len(errs) == 0 {
		t.Fatal("a duplicate name was accepted")
	}
}

func TestAMalformedLocalNameIsRefused(t *testing.T) {
	/* dnsmasq does not catch this: `address=/nonsense/` is valid syntax
	 * that answers for a name nobody will ask for, so a bad entry would
	 * install cleanly and silently do nothing.
	 */
	c := Default("eth1", "192.168.50.1")
	c.LocalNames = []LocalName{{Name: "not a name", Address: "10.0.0.14"}}
	if errs := c.Validate(); len(errs) == 0 {
		t.Fatal("a name with a space was accepted")
	}
	c.LocalNames = []LocalName{{Name: "nas.lan", Address: "not-an-address"}}
	if errs := c.Validate(); len(errs) == 0 {
		t.Fatal("a name with no valid address was accepted")
	}
}

func TestLocalServiceIsOnByDefault(t *testing.T) {
	/* An open resolver is found and abused within hours of being
	 * reachable. A configuration with no opinion must not be one -- and
	 * every configuration written before this field existed has no
	 * opinion.
	 */
	c := Default("eth1", "192.168.50.1")
	if !c.AnswersLocallyOnly() {
		t.Fatal("a config with no opinion should answer locally only")
	}
	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "local-service") {
		t.Fatalf("queries from the uplink are not refused:\n%s", out)
	}
	checkWithRealDnsmasq(t, out)
}

func TestLocalServiceCanBeTurnedOff(t *testing.T) {
	// A deployment that genuinely wants to answer more than its own
	// networks can say so; it just cannot happen by omission.
	off := false
	c := Default("eth1", "192.168.50.1")
	c.LocalOnly = &off
	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "local-service") {
		t.Fatalf("it was turned off and is still there:\n%s", out)
	}
	checkWithRealDnsmasq(t, out)
}

func TestTheBlocklistFileIsRead(t *testing.T) {
	/* One servers-file (1.126.0), not conf-dir: dnsmasq re-reads a
	 * servers-file on SIGHUP and does not re-read conf-dir, so with
	 * conf-dir a list switched off stayed blocked until a restart. */
	c := Default("eth1", "192.168.50.1")
	c.BlocklistFile = filepath.Join(t.TempDir(), ".panel-blocked.servers")
	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "\nservers-file="+c.BlocklistFile+"\n") {
		t.Fatalf("the blocked names are not read from their file:\n%s", out)
	}
	if strings.Contains(out, "conf-dir=") {
		t.Fatalf("the lists are still read as configuration, which a reload does not re-read:\n%s", out)
	}
	// A file not yet written is no lists: dnsmasq starts.
	checkWithRealDnsmasq(t, out)
	if Default("", "").BlocklistFile != "/etc/dnsmasq.d/.panel-blocked.servers" {
		t.Error("the default file is not a dot file beside the settings, which conf-dir skips")
	}
	c.BlocklistFile = "/etc/x\nlog-queries"
	if _, err := c.Render(time.Now()); err == nil {
		t.Error("a file name carrying a directive was rendered")
	}
}

func TestNoBlocklistFileMeansNoDirective(t *testing.T) {
	c := Default("eth1", "192.168.50.1")
	c.BlocklistFile = ""
	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "servers-file=") {
		t.Fatalf("a directive points at nothing:\n%s", out)
	}
	checkWithRealDnsmasq(t, out)
}

func TestQueryLoggingIsOffUnlessAsked(t *testing.T) {
	/* It writes a line or three per lookup and keeps a record of every
	 * name every device asked for. Neither is something a default should
	 * decide.
	 */
	c := Default("eth1", "192.168.50.1")
	if c.LogQueries {
		t.Fatal("a fresh appliance logs every lookup")
	}
	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "log-queries") {
			t.Fatalf("log-queries was written without being asked for:\n%s", out)
		}
	}
}

func TestQueryLoggingRendersWhenAsked(t *testing.T) {
	// And dnsmasq has to accept it -- this is the only source for the
	// blocked counter, so a directive it refuses would be a figure that
	// never appears.
	c := Default("eth1", "192.168.50.1")
	c.LogQueries = true
	/* conf-dir points at a directory that does not exist under a test, and
	 * dnsmasq refuses to start rather than ignore it -- which is correct
	 * of dnsmasq and nothing to do with what this test is about. Cleared
	 * so the check is of the directive being added. */
	c.BlocklistDir = ""
	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "log-queries" {
			found = true
		}
	}
	if !found {
		t.Fatalf("it was asked for and not written:\n%s", out)
	}
	checkWithRealDnsmasq(t, out)
}

/* The device script's lines are accepted by a real dnsmasq, and it starts
 * with them (1.91.8). A config dnsmasq refuses at start is a LAN with no
 * DHCP, which is too much to pay for a label under a device's name. */
func TestTheDeviceScriptRendersAndDnsmasqStartsWithIt(t *testing.T) {
	bin, err := exec.LookPath("dnsmasq")
	if err != nil {
		t.Skip("no dnsmasq")
	}
	c := Default("lo", "127.0.0.1")
	c.DHCPFrom, c.DHCPTo = "127.0.0.50", "127.0.0.60"
	dir := t.TempDir()
	c.LogFacility = filepath.Join(dir, "dns.log")
	c.DeviceScript = filepath.Join(dir, "panel-dhcp-device")
	c.DeviceScriptUser = "root"
	os.WriteFile(c.DeviceScript, []byte("#!/bin/sh\nexit 0\n"), 0o755)

	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\ndhcp-script=" + c.DeviceScript + "\n",
		"\ndhcp-scriptuser=root\n", "\nscript-on-renewal\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", strings.TrimSpace(want), out)
		}
	}
	path := filepath.Join(dir, "dnsmasq.conf")
	body := ownBlocklistDir(t, out) + "\nport=15398\npid-file=" + filepath.Join(dir, "pid") +
		"\ndhcp-leasefile=" + filepath.Join(dir, "leases") + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if said, exited := runsFor(t, bin, path, 1500*time.Millisecond); exited {
		t.Fatalf("dnsmasq refused to start with the device script:\n%s\n%s", said, body)
	}
}

func TestNoDeviceScriptMeansNoLines(t *testing.T) {
	out, err := Default("eth1", "192.168.50.1").Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"dhcp-script", "dhcp-scriptuser", "script-on-renewal"} {
		if strings.Contains(out, s) {
			t.Errorf("%s rendered with no script set", s)
		}
	}
}

func TestADeviceScriptPathCannotAddLines(t *testing.T) {
	for _, c := range []struct{ script, user string }{
		{"/usr/local/sbin/x\nserver=6.6.6.6", ""},
		{"relative/path", ""},
		{"/usr/local/sbin/panel-dhcp-device", "root\ndhcp-range=1.2.3.4,1.2.3.5"},
		{"/usr/local/sbin/panel-dhcp-device", "Not An Account"},
	} {
		cfg := Default("eth1", "192.168.50.1")
		cfg.DeviceScript, cfg.DeviceScriptUser = c.script, c.user
		if _, err := cfg.Render(time.Now()); err == nil {
			t.Errorf("rendered with script %q and user %q", c.script, c.user)
		}
	}
}

/* "panel" and the hostname answer with the LAN interface's address, and
 * beat /etc/hosts -- on a real dnsmasq (1.91.15). The hosts file here maps
 * the name to 127.0.1.1, as stock Debian's does for the machine's own
 * hostname; the directive must win, or a device on the LAN is sent to its
 * own loopback. The interface is lo, so the right answer is 127.0.0.1. */
func TestTheMachineAnswersToItsNamesOnTheLAN(t *testing.T) {
	bin, err := exec.LookPath("dnsmasq")
	if err != nil {
		t.Skip("no dnsmasq")
	}
	c := Default("lo", "127.0.0.1")
	c.DHCPFrom, c.DHCPTo = "127.0.0.50", "127.0.0.60"
	c.Upstreams = nil
	dir := t.TempDir()
	c.LogFacility = filepath.Join(dir, "dns.log")
	c.SelfNames = []string{"panel", "testbox"}
	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\ninterface-name=panel,lo\n", "\ninterface-name=testbox,lo\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", strings.TrimSpace(want), out)
		}
	}
	hosts := filepath.Join(dir, "hosts")
	os.WriteFile(hosts, []byte("127.0.1.1 testbox\n"), 0o644)
	path := filepath.Join(dir, "dnsmasq.conf")
	body := ownBlocklistDir(t, out) + "\nport=15397\nlisten-address=127.0.0.1\nno-hosts\naddn-hosts=" + hosts +
		"\npid-file=" + filepath.Join(dir, "pid") + "\ndhcp-leasefile=" + filepath.Join(dir, "leases") + "\n"
	os.WriteFile(path, []byte(body), 0o600)

	cmd := exec.Command(bin, "-C", path, "-k")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", "127.0.0.1:15397")
	}}
	var got map[string][]string
	for i := 0; i < 30; i++ {
		got = map[string][]string{}
		for _, n := range []string{"panel.", "testbox."} {
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			addrs, _ := r.LookupHost(ctx, n)
			cancel()
			got[n] = addrs
		}
		if len(got["panel."]) > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, n := range []string{"panel.", "testbox."} {
		for _, a := range got[n] {
			if a == "127.0.1.1" {
				t.Fatalf("%s answered 127.0.1.1 from the hosts file: %v", n, got)
			}
		}
		if !contains(got[n], "127.0.0.1") {
			t.Fatalf("%s did not answer with the interface's address: %v", n, got)
		}
	}
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func TestASelfNameThatIsNotALabelIsRefused(t *testing.T) {
	for _, n := range []string{"panel\nserver=6.6.6.6", "two.labels", "", "-bad"} {
		c := Default("eth1", "192.168.50.1")
		c.SelfNames = []string{n}
		if _, err := c.Render(time.Now()); err == nil {
			t.Errorf("rendered with self name %q", n)
		}
	}
}

/* The cache's two additions (1.123.0, the operator's answers): HTTPS and
 * SVCB lookups cached where this dnsmasq can (cache-rr; 2.90), and every
 * answer kept at least a minute unless the settings say otherwise. A
 * model from before has no minimum and gets the default; 0 is off. */
func TestCacheRRAndMinCacheTTL(t *testing.T) {
	render := func(c *Config) string {
		t.Helper()
		out, err := c.Render(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	c := Default("eth1", "192.168.50.1")
	out := render(c)
	if !strings.Contains(out, "\nmin-cache-ttl=60\n") {
		t.Errorf("a model with no minimum did not get 60 s:\n%s", out)
	}
	if strings.Contains(out, "cache-rr") {
		t.Error("cache-rr was written for a dnsmasq not known to take it")
	}

	c.CacheRR = true
	out = render(c)
	if !strings.Contains(out, "\ncache-rr=SVCB,HTTPS\n") {
		t.Errorf("cache-rr missing where dnsmasq takes it:\n%s", out)
	}
	checkWithRealDnsmasq(t, out)

	for _, n := range []int{0, 300, MaxMinCacheTTL} {
		v := n
		c.MinCacheTTL = &v
		out = render(c)
		has := strings.Contains(out, "min-cache-ttl=")
		if (n == 0) == has {
			t.Errorf("min_cache_ttl %d: min-cache-ttl written %v:\n%s", n, has, out)
		}
		if n > 0 && !strings.Contains(out, fmt.Sprintf("\nmin-cache-ttl=%d\n", n)) {
			t.Errorf("min_cache_ttl %d not written as it is", n)
		}
		checkWithRealDnsmasq(t, out)
	}
	for _, n := range []int{-1, MaxMinCacheTTL + 1} {
		v := n
		c.MinCacheTTL = &v
		if _, err := c.Render(time.Now()); err == nil || !strings.Contains(err.Error(), "min_cache_ttl") {
			t.Errorf("min_cache_ttl %d accepted (%v)", n, err)
		}
	}

	// Stored: absent stays absent, 0 stays 0; CacheRR is never stored.
	c.MinCacheTTL = nil
	b, _ := json.Marshal(c)
	if strings.Contains(string(b), "min_cache_ttl") || strings.Contains(strings.ToLower(string(b)), "cacherr") {
		t.Errorf("stored: %s", b)
	}
	zero := 0
	c.MinCacheTTL = &zero
	b, _ = json.Marshal(c)
	var back Config
	json.Unmarshal(b, &back)
	if back.MinCacheTTL == nil || *back.MinCacheTTL != 0 || back.MinCacheTTLSeconds() != 0 {
		t.Errorf("off (0) did not survive being stored: %s", b)
	}
}

/* fast-dns-retry (1.126.0): written where the broker says dnsmasq takes
 * it, at FastRetryMs, and taken by the real dnsmasq; not otherwise. */
func TestFastRetryRendersWhereTaken(t *testing.T) {
	c := Default("eth1", "192.168.50.1")
	c.BlocklistFile = ""
	c.FastRetry = true
	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "\nfast-dns-retry=500\n") {
		t.Fatalf("not written:\n%s", out)
	}
	checkWithRealDnsmasq(t, out)
	c.FastRetry = false
	out, _ = c.Render(time.Now())
	if strings.Contains(out, "fast-dns-retry") {
		t.Fatalf("written for a dnsmasq that does not take it:\n%s", out)
	}
}

/* Encrypted DNS (1.127.0): every upstream lookup to dnscrypt-proxy on
 * 127.0.2.1, no plain server and nothing from resolv.conf in the file
 * (the fallback goes in the blocked names' file, by the broker); and the
 * real dnsmasq takes it. */
func TestEncryptedSendsEverythingToTheForwarder(t *testing.T) {
	c := Default("eth1", "192.168.50.1")
	c.BlocklistFile = filepath.Join(t.TempDir(), ".panel-blocked.servers")
	c.Encrypted = true
	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var servers []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "server=") {
			servers = append(servers, l)
		}
	}
	if strings.Join(servers, ",") != "server=127.0.2.1" || !strings.Contains(out, "\nno-resolv\n") {
		t.Fatalf("servers %v:\n%s", servers, out)
	}
	checkWithRealDnsmasq(t, out)
	if f := c.Fallback(); strings.Join(f, ",") != "1.1.1.1,9.9.9.9" {
		t.Errorf("fallback %v", f)
	}
	c.Upstreams = nil
	if f := c.Fallback(); strings.Join(f, ",") != "1.1.1.1,9.9.9.9" {
		t.Errorf("fallback with no upstreams of its own %v", f)
	}
	c.Upstreams = []string{"1.0.0.1"}
	if f := c.Fallback(); strings.Join(f, ",") != "1.0.0.1" {
		t.Errorf("fallback %v", f)
	}
	c.BlocklistFile = ""
	if _, err := c.Render(time.Now()); err == nil {
		t.Error("encrypted with nowhere for its fallback")
	}
}

/* The home's domain (1.138.0, decision 197): handed out as the devices'
 * domain and search domain; a one-word local name, and this machine's
 * own names, answered under it too, as a device's search asks; a dotted
 * local name only as it is; a name under it that nobody gave not sent
 * upstream. A real dnsmasq answers. Absent is home.arpa, "" is none, and
 * a domain that is not one is refused. */
func TestTheHomeDomainIsSearchedAndAnswered(t *testing.T) {
	bin, err := exec.LookPath("dnsmasq")
	if err != nil {
		t.Skip("no dnsmasq")
	}
	c := Default("lo", "127.0.0.1")
	c.DHCPFrom, c.DHCPTo = "127.0.0.50", "127.0.0.60"
	// An upstream that would answer anything: what it says must not be heard for the home's names.
	up, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	asked := make(chan string, 16)
	go func() {
		buf := make([]byte, 1500)
		for {
			n, _, err := up.ReadFrom(buf)
			if err != nil {
				return
			}
			asked <- string(buf[12:n])
		}
	}()
	c.Upstreams = []string{"127.0.0.1#" + strings.TrimPrefix(up.LocalAddr().String(), "127.0.0.1:")}
	c.LocalNames = []LocalName{{Name: "media", Address: "192.168.10.210"}, {Name: "nas.lan", Address: "192.168.10.14"}}
	c.SelfNames = []string{"panel"}
	dir := t.TempDir()
	c.LogFacility = filepath.Join(dir, "dns.log")
	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\ndomain=home.arpa\n", "\ndhcp-option=option:domain-search,home.arpa\n", "\nlocal=/home.arpa/\n",
		"\naddress=/media/192.168.10.210\n", "\naddress=/media.home.arpa/192.168.10.210\n", "\ninterface-name=panel.home.arpa,lo\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", strings.TrimSpace(want), out)
		}
	}
	if strings.Contains(out, "nas.lan.home.arpa") {
		t.Errorf("a dotted name put under the home's domain:\n%s", out)
	}
	path := filepath.Join(dir, "dnsmasq.conf")
	body := ownBlocklistDir(t, out) + "\nport=15398\nlisten-address=127.0.0.1\nno-hosts\n" +
		"pid-file=" + filepath.Join(dir, "pid") + "\ndhcp-leasefile=" + filepath.Join(dir, "leases") + "\n"
	os.WriteFile(path, []byte(body), 0o600)
	cmd := exec.Command(bin, "-C", path, "-k")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	r := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp", "127.0.0.1:15398")
	}}
	look := func(n string) []string {
		for i := 0; i < 30; i++ {
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			addrs, err := r.LookupHost(ctx, n)
			cancel()
			if err == nil || !strings.Contains(err.Error(), "refused") && !strings.Contains(err.Error(), "timeout") {
				return addrs
			}
			time.Sleep(100 * time.Millisecond)
		}
		return nil
	}
	if got := look("media.home.arpa."); !contains(got, "192.168.10.210") {
		t.Errorf("media.home.arpa: %v", got)
	}
	if got := look("media."); !contains(got, "192.168.10.210") {
		t.Errorf("media: %v", got)
	}
	if got := look("panel.home.arpa."); !contains(got, "127.0.0.1") {
		t.Errorf("panel.home.arpa: %v", got)
	}
	if got := look("nobody.home.arpa."); len(got) != 0 {
		t.Errorf("a name under the home's domain nobody gave: %v", got)
	}
	select {
	case q := <-asked:
		if strings.Contains(q, "home") {
			t.Errorf("a name under the home's domain went upstream")
		}
	case <-time.After(200 * time.Millisecond):
	}

	// None.
	none := ""
	c.Domain = &none
	out, _ = c.Render(time.Now())
	if strings.Contains(out, "domain=") || strings.Contains(out, "home.arpa") || strings.Contains(out, "local=/") {
		t.Errorf("with no domain:\n%s", out)
	}
	// Another.
	lan := "Lan."
	c.Domain = &lan
	out, _ = c.Render(time.Now())
	if !strings.Contains(out, "\ndomain=lan\n") || !strings.Contains(out, "\naddress=/media.lan/192.168.10.210\n") {
		t.Errorf("with lan:\n%s", out)
	}
	for _, bad := range []string{"home arpa", "-x.arpa", "a..b", "home.arpa\nserver=6.6.6.6", strings.Repeat("a.", 120) + "b"} {
		b := bad
		c.Domain = &b
		if _, err := c.Render(time.Now()); err == nil {
			t.Errorf("rendered with domain %q", bad)
		}
	}
}

/* Behind Unbound (1.201.0): on its own port and loopback, asking nobody,
 * no blocked names, no lookups logged -- and it still starts, and answers
 * the home's names there. */
func TestBehindUnbound(t *testing.T) {
	c := Default("lo", "127.0.0.1")
	c.DHCPFrom, c.DHCPTo = "127.0.0.50", "127.0.0.60"
	c.Encrypted, c.LogQueries, c.FastRetry, c.BackPort = true, true, true, 15398
	c.LocalNames = []LocalName{{Name: "nas", Address: "127.0.0.14"}}
	dir := t.TempDir()
	c.LogFacility = filepath.Join(dir, "dns.log")
	out, err := c.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"port=15398\n", "listen-address=127.0.0.1\n", "no-resolv\n", "dhcp-option=option:dns-server,127.0.0.1"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, not := range []string{"server=", "servers-file", "log-queries", "fast-dns-retry"} {
		if strings.Contains(out, not) {
			t.Errorf("%q behind Unbound:\n%s", not, out)
		}
	}
	bin, err := exec.LookPath("dnsmasq")
	if err != nil {
		t.Skip("no dnsmasq")
	}
	path := filepath.Join(dir, "dnsmasq.conf")
	body := out + "\npid-file=" + filepath.Join(dir, "pid") + "\ndhcp-leasefile=" + filepath.Join(dir, "leases") + "\n"
	os.WriteFile(path, []byte(body), 0o600)
	if said, exited := runsFor(t, bin, path, 1500*time.Millisecond); exited {
		t.Fatalf("dnsmasq behind Unbound would not start:\n%s\n%s", said, body)
	}
}
