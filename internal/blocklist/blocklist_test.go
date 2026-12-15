package blocklist

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

/* An excerpt in the shape real lists come in: the Steven Black hosts file
 * and OISD's plain-domain file are the two most widely used, and between
 * them they cover both formats, the header comments, the localhost block
 * that hosts files carry, and blank lines.
 */
const hostsFormat = `# Title: Some blocklist
# This file is a hosts file.
#
127.0.0.1 localhost
127.0.0.1 localhost.localdomain
::1 localhost
0.0.0.0 broadcasthost

0.0.0.0 ads.example.com
0.0.0.0 tracker.example.net  # trailing comment
127.0.0.1 analytics.example.org
`

const plainFormat = `! Some other list
# comment
ads.example.com
metrics.example.io

tracker.example.net
`

func TestHostsFormat(t *testing.T) {
	got := Parse(strings.NewReader(hostsFormat))
	want := []string{"ads.example.com", "analytics.example.org", "tracker.example.net"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestLocalhostIsNotBlocked(t *testing.T) {
	/* Hosts-format lists carry localhost lines because the files were
	 * meant to be appended to /etc/hosts. Turning those into
	 * `address=/localhost/` would leave the machine unable to resolve its
	 * own loopback name -- a self-inflicted outage from a list that was
	 * only being polite.
	 */
	for _, d := range Parse(strings.NewReader(hostsFormat)) {
		if strings.Contains(d, "localhost") || d == "broadcasthost" {
			t.Fatalf("%q was taken as a name to block", d)
		}
	}
}

func TestPlainFormat(t *testing.T) {
	got := Parse(strings.NewReader(plainFormat))
	want := []string{"ads.example.com", "metrics.example.io", "tracker.example.net"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestNothingThatIsNotADomainGetsThrough(t *testing.T) {
	/* This is the security-relevant test.
	 *
	 * These lines come from a file downloaded from somewhere else and end
	 * up in a configuration this machine's resolver reads. `address=/X/`
	 * takes everything up to the next slash as the name, so a line
	 * containing a slash could close the directive and open another --
	 * dnsmasq's parser is not a boundary and must not be treated as one.
	 */
	const nasty = `evil.com/address=/wanted.example.com/1.2.3.4
name with spaces
../../etc/passwd
example.com;rm -rf /
-leading-hyphen.com
trailing-hyphen-.com
.leading.dot
just-a-word
1.2.3.4
`
	for _, d := range Parse(strings.NewReader(nasty)) {
		if strings.ContainsAny(d, "/ ;$&|<>`\n\t") {
			t.Fatalf("%q would become part of a directive", d)
		}
		if strings.HasPrefix(d, "-") || strings.HasSuffix(d, "-") {
			t.Fatalf("%q is not a legal name", d)
		}
	}
	/* And specifically: the injection line must not survive in any form.
	 * It contains a legal-looking domain, so a lax parser would keep the
	 * first part and drop the rest -- which is the dangerous outcome, not
	 * the safe one.
	 */
	for _, d := range Parse(strings.NewReader(nasty)) {
		if strings.Contains(d, "wanted.example.com") || d == "evil.com" {
			t.Fatalf("the injection line produced %q", d)
		}
	}
}

func TestDuplicatesAcrossListsCollapse(t *testing.T) {
	// Two ad-blocking lists share most of their entries. dnsmasq tolerates
	// duplicate directives, but a file three times longer than it needs to
	// be is slower to load and harder to read.
	a := Parse(strings.NewReader(hostsFormat))
	b := Parse(strings.NewReader(plainFormat))
	merged := Merge(a, b)
	seen := map[string]bool{}
	for _, d := range merged {
		if seen[d] {
			t.Fatalf("%q appears twice after merging", d)
		}
		seen[d] = true
	}
	// ads.example.com and tracker.example.net are in both.
	if len(merged) != 4 {
		t.Fatalf("expected 4 distinct names, got %d: %v", len(merged), merged)
	}
}

func TestRenderIsStable(t *testing.T) {
	/* The commit path compares a candidate against what is installed. A
	 * file that differed only in ordering would restart dnsmasq every time
	 * a list was re-fetched, and a restart drops the cache.
	 */
	a := Render("test", Parse(strings.NewReader(hostsFormat)))
	b := Render("test", Parse(strings.NewReader(hostsFormat)))
	if a != b {
		t.Fatal("the same list rendered differently twice")
	}
}

func TestDnsmasqAcceptsWhatIsRendered(t *testing.T) {
	// The claim that matters: this is a file dnsmasq will read.
	if _, err := exec.LookPath("dnsmasq"); err != nil {
		t.Skip("dnsmasq not on PATH")
	}
	body := Render("test", Parse(strings.NewReader(hostsFormat)))

	dir := t.TempDir()
	listPath := filepath.Join(dir, "list.conf")
	if err := os.WriteFile(listPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	main := "port=15399\ninterface=lo\nbind-interfaces\nconf-file=" + listPath + "\n"
	mainPath := filepath.Join(dir, "dnsmasq.conf")
	if err := os.WriteFile(mainPath, []byte(main), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("dnsmasq", "--test", "-C", mainPath).CombinedOutput(); err != nil {
		t.Fatalf("dnsmasq rejected the rendered list:\n%s\n--- list ---\n%s", out, body)
	}
}

func TestAnEmptyListIsNotAnError(t *testing.T) {
	// A list that fetched successfully and contained nothing usable is a
	// real state -- an upstream serving an error page with a 200, most
	// often. Zero domains, not a crash.
	got := Parse(strings.NewReader("# nothing but a comment\n\n"))
	if len(got) != 0 {
		t.Fatalf("expected nothing, got %v", got)
	}
	if !strings.Contains(Render("empty", got), "0 names") {
		t.Fatal("an empty list should render a header saying so")
	}
}
