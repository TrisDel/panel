package nftacct

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRenderIsStableForTheSameSet(t *testing.T) {
	// The daemon reloads this whenever the device list changes. A ruleset
	// that differed only by ordering would reload on every poll and reset
	// every counter each time -- the figures would never accumulate and
	// nothing would look obviously broken.
	now := time.Unix(0, 0).UTC()
	a, err := Render([]string{"192.168.50.11", "192.168.50.10"}, now)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Render([]string{"192.168.50.10", "192.168.50.11", "192.168.50.10"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatal("the same set of addresses must render identically regardless of order or repeats")
	}
}

func TestRenderRejectsAnythingThatIsNotAnAddress(t *testing.T) {
	// This string becomes part of a ruleset loaded into the kernel.
	for _, bad := range []string{
		"192.168.50.1; drop",
		"not-an-address",
		"192.168.50.999",
		"192.168.50.10 counter",
	} {
		if _, err := Render([]string{bad}, time.Now()); err == nil {
			t.Errorf("expected %q to be rejected", bad)
		}
	}
}

func TestRenderDeletesTheTableFirst(t *testing.T) {
	// `nft -f` appends to a table that already exists. Without the
	// add-then-delete pair, every reload would stack another copy of every
	// rule and the counters would multiply.
	out, err := Render([]string{"192.168.50.10"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "delete table inet "+TableName) {
		t.Fatalf("expected the table to be replaced rather than added to:\n%s", out)
	}
}

func TestRenderCountsBothDirectionsTheRightWayRound(t *testing.T) {
	// saddr is what the device sent; daddr is what it received. Inverted,
	// every figure on the page is wrong in a way that still looks
	// plausible, which is the worst kind of wrong.
	out, err := Render([]string{"192.168.50.10"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `ip saddr 192.168.50.10 counter name "panel_192_168_50_10_out"`) {
		t.Fatalf("upload should be counted on saddr:\n%s", out)
	}
	if !strings.Contains(out, `ip daddr 192.168.50.10 counter name "panel_192_168_50_10_in"`) {
		t.Fatalf("download should be counted on daddr:\n%s", out)
	}
}

func TestRenderUsesIP6ForV6Addresses(t *testing.T) {
	out, err := Render([]string{"fd00::10"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "ip6 saddr fd00::10") {
		t.Fatalf("a v6 address needs an ip6 match, not ip:\n%s", out)
	}
}

func TestRenderNeverFilters(t *testing.T) {
	// This table exists to count. A policy of anything but accept would
	// silently turn the accounting into a firewall.
	out, err := Render([]string{"192.168.50.10"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "policy accept;") {
		t.Fatalf("the accounting chain must accept everything:\n%s", out)
	}
	if strings.Contains(out, "drop") || strings.Contains(out, "reject") {
		t.Fatalf("the accounting ruleset must not contain a verdict:\n%s", out)
	}
}

func TestParsePairsCountersWithAddresses(t *testing.T) {
	// Real `nft -j list counters` output, in the shape captured from
	// nftables 1.0.9.
	const out = `{"nftables":[
	  {"metainfo":{"version":"1.0.9"}},
	  {"counter":{"family":"inet","name":"panel_192_168_50_10_out","table":"panel_acct","handle":2,"packets":38,"bytes":2780}},
	  {"counter":{"family":"inet","name":"panel_192_168_50_10_in","table":"panel_acct","handle":3,"packets":43,"bytes":586844}}
	]}`
	rep, err := Parse(out, []string{"192.168.50.10"}, time.Unix(0, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Devices) != 1 {
		t.Fatalf("expected one device, got %d", len(rep.Devices))
	}
	d := rep.Devices[0]
	if d.BytesOut != 2780 || d.PacketsOut != 38 {
		t.Fatalf("upload figures wrong: %+v", d)
	}
	if d.BytesIn != 586844 || d.PacketsIn != 43 {
		t.Fatalf("download figures wrong: %+v", d)
	}
}

func TestParseIgnoresOtherTables(t *testing.T) {
	// A counter belonging to somebody else's table must not be read as a
	// device's traffic.
	const out = `{"nftables":[
	  {"counter":{"family":"inet","name":"panel_192_168_50_10_out","table":"someone_else","packets":99,"bytes":9999}}
	]}`
	rep, err := Parse(out, []string{"192.168.50.10"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Devices[0].BytesOut != 0 {
		t.Fatalf("a counter from another table must not be counted: %+v", rep.Devices[0])
	}
}

func TestParseReportsZeroForADeviceWithNoCounterYet(t *testing.T) {
	// A device that has just appeared has no counter until the ruleset is
	// reloaded. It should read as zero, not be missing from the list.
	rep, err := Parse(`{"nftables":[]}`, []string{"192.168.50.10"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Devices) != 1 || rep.Devices[0].BytesIn != 0 {
		t.Fatalf("expected the device present with zero traffic, got %+v", rep.Devices)
	}
}

func TestParseOrdersBusiestFirst(t *testing.T) {
	const out = `{"nftables":[
	  {"counter":{"name":"panel_192_168_50_10_in","table":"panel_acct","packets":1,"bytes":100}},
	  {"counter":{"name":"panel_192_168_50_11_in","table":"panel_acct","packets":1,"bytes":9000}}
	]}`
	rep, err := Parse(out, []string{"192.168.50.10", "192.168.50.11"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Devices[0].Address != "192.168.50.11" {
		t.Fatalf("expected the busiest device first, got %+v", rep.Devices)
	}
}

func TestParseDevicesIsAListNotNull(t *testing.T) {
	rep, err := Parse(`{"nftables":[]}`, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Devices == nil {
		t.Fatal("Devices must serialise as [] rather than null")
	}
}

// --- against the real nft binary ----------------------------------------

// TestRenderedRulesetLoadsIntoTheKernel is the test that matters: the
// generated ruleset is checked by nft itself rather than by this package's
// idea of the grammar. Skips where nft is absent rather than pretending
// the check ran.
func TestRenderedRulesetLoadsIntoTheKernel(t *testing.T) {
	bin, err := exec.LookPath("nft")
	if err != nil {
		t.Skip("nft not on PATH; cannot check against the real grammar")
	}

	out, err := Render([]string{"192.168.50.10", "192.168.50.11", "fd00::10"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "acct.nft")
	if err := os.WriteFile(path, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}

	// -c checks without loading, so this is safe to run anywhere and does
	// not disturb the machine's own ruleset.
	if got, err := exec.Command(bin, "-c", "-f", path).CombinedOutput(); err != nil {
		t.Fatalf("nft rejected the rendered ruleset:\n%s\n--- ruleset ---\n%s", got, out)
	}
}
