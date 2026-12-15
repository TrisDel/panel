package nftconf

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

/* The rules from the design mockup, rendered and checked by nft itself.
 *
 * Every feature added at 1.2.0 appears here because the mockup used all of
 * them: an interface column (iifname), a negated destination for the guest
 * VLAN, "self" for the machine's own addresses, a share (masquerade) and a
 * forward (dnat with a port change). Kept as one ruleset rather than split
 * per feature, because the thing worth knowing is that they compose --
 * nft rejected the first attempt over dnat's family in an inet table, which
 * only shows up when a nat rule and an inet table are in the same file.
 */
func TestTheMockupsRulesetLoads(t *testing.T) {
	rs := &Ruleset{
		Version: Version, TableName: "filter", ForwardPolicy: "drop",
		Rules: []Rule{
			{ID: "house_out", Action: "accept", Chain: "forward", In: "eth1",
				From: "10.0.0.0/24", Label: "Let the house out."},
			{ID: "guests", Action: "accept", Chain: "forward", In: "eth1.20",
				From: "10.0.20.0/24", To: "!10.0.0.0/8",
				Label: "Guests reach the internet, not the house."},
			{ID: "wg", Action: "accept", Chain: "input", In: "eth0", To: "self",
				Proto: "udp", Port: "51820", Label: "WireGuard."},
			{ID: "panel", Action: "accept", Chain: "input", In: "eth1",
				From: "10.0.0.0/24", To: "self", Proto: "tcp", Port: "443",
				Label: "Panel and SSH from the house."},
			{ID: "home_server", Action: "accept", Chain: "forward",
				To: "10.0.0.14", Label: "The forward below needs this."},
		},
		NAT: []NATRule{
			{ID: "share_uplink", Kind: "share", Out: "eth0", From: "10.0.0.0/8",
				Label: "Private addresses go out as the uplink address."},
			{ID: "home_server", Kind: "forward", In: "eth0", Proto: "tcp",
				Port: "443", To: "10.0.0.14", ToPort: "8443", Label: "Home server."},
		},
	}
	out, err := rs.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println(out)
	bin, err := exec.LookPath("nft")
	if err != nil {
		t.Skip("no nft")
	}
	path := filepath.Join(t.TempDir(), "r.nft")
	os.WriteFile(path, []byte(out), 0o600)
	if got, err := exec.Command(bin, "-c", "-f", path).CombinedOutput(); err != nil {
		t.Fatalf("nft rejected it:\n%s", got)
	}
}

func TestAForwardWithNothingAcceptingItIsRefused(t *testing.T) {
	rs := &Ruleset{
		Version: Version, TableName: "filter", ForwardPolicy: "drop",
		NAT: []NATRule{{ID: "oops", Kind: "forward", In: "eth0",
			Proto: "tcp", Port: "443", To: "10.0.0.14"}},
	}
	errs := rs.Validate()
	found := false
	for _, e := range errs {
		if s := e.Error(); len(s) > 0 && (containsStr(s, "rewrite the packet and then drop")) {
			found = true
		}
	}
	if !found {
		t.Fatalf("a dnat with no accepting filter rule should be reported, got %v", errs)
	}
}

func containsStr(h, n string) bool {
	for i := 0; i+len(n) <= len(h); i++ {
		if h[i:i+len(n)] == n {
			return true
		}
	}
	return false
}

/* Counters increment, checked against real traffic.
 *
 * The first version of this test defined only an output rule for port 443
 * and reported zero packets after a curl -- because the input chain is
 * `policy drop` and nothing accepted the replies, so the connection never
 * completed and the outbound rule was never reached. The counters were
 * fine; the ruleset was a machine with no internet.
 *
 * That is precisely why DayZero's first rule is `ct state
 * established,related`, and it is worth a test remembering: a ruleset that
 * permits outbound traffic and not its replies looks permissive and
 * functions as a blackhole.
 */
func TestCountersIncrementOnRealTraffic(t *testing.T) {
	if _, err := exec.LookPath("nft"); err != nil {
		t.Skip("no nft")
	}
	rs := &Ruleset{
		/* A table of its own (1.92.1). It was "filter" -- the name the
		 * broker's firewall tests load and replace, in parallel with
		 * this package under `go test ./...` -- so each could empty the
		 * other's counters mid-run, and did once the broker's tests
		 * loaded more often. */
		Version: Version, TableName: counterTestTable, ForwardPolicy: "accept",
		Rules: []Rule{
			{ID: "replies", Action: "accept", Chain: "input", Established: true,
				Label: "without this the machine has no internet"},
			{ID: "https_out", Action: "accept", Chain: "output",
				Proto: "tcp", Port: "443", Label: "outbound https"},
		},
	}
	out, err := rs.Render(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "r.nft")
	if err := os.WriteFile(path, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	/* The kernel's ruleset is shared, so this test has to leave it as it
	 * found it -- and start from a known state. A table left behind by an
	 * earlier run (or by the panel itself, which installs one at startup)
	 * makes `nft -f` append rather than replace, and the counter names
	 * then collide. Found by the suite failing only when run after
	 * something else had loaded a filter table. */
	exec.Command("nft", "delete", "table", "inet", counterTestTable).Run()
	if got, err := exec.Command("nft", "-f", path).CombinedOutput(); err != nil {
		t.Fatalf("load: %v: %s", err, got)
	}
	defer exec.Command("nft", "delete", "table", "inet", counterTestTable).Run()

	/* Traffic of its own (1.145.7): a connection to this machine's 443,
	 * which leaves by the output hook whether or not anything answers --
	 * no internet needed, and none to be had in testns's namespace. */
	exec.Command("curl", "-s", "--max-time", "3", "https://127.0.0.1", "-o", os.DevNull).Run()

	raw, err := exec.Command("nft", "-j", "list", "counters", "table", "inet", counterTestTable).Output()
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Nftables []struct {
			Counter *struct {
				Name    string `json:"name"`
				Packets uint64 `json:"packets"`
			} `json:"counter"`
		} `json:"nftables"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}

	hits := map[string]uint64{}
	for _, o := range parsed.Nftables {
		if o.Counter == nil {
			continue
		}
		id, ok := RuleIDFromCounter(o.Counter.Name)
		if !ok {
			t.Errorf("counter %q did not map back to a rule id", o.Counter.Name)
			continue
		}
		hits[id] = o.Counter.Packets
	}

	if len(hits) != 2 {
		t.Fatalf("expected a counter per rule, got %d: %v", len(hits), hits)
	}
	if hits["https_out"] == 0 {
		t.Errorf("the outbound rule matched nothing despite real https traffic: %v", hits)
	}
}

// counterTestTable is the kernel table TestCountersIncrementOnRealTraffic
// loads: nobody else's.
const counterTestTable = "panel_counter_test"
