package backup

import (
	"encoding/json"
	"strings"
	"testing"
)

func kinds(diffs []Difference) string {
	var k []string
	for _, d := range diffs {
		k = append(k, d.Kind)
	}
	return strings.Join(k, ",")
}

func findKind(diffs []Difference, kind string) *Difference {
	for i := range diffs {
		if diffs[i].Kind == kind {
			return &diffs[i]
		}
	}
	return nil
}

func sameMachine() (*Contents, Machine) {
	c := &Contents{
		Panel: "1.65.1", Host: "panel-dev",
		PanelConf: "lan_iface = eth1\nssh_port = 22\n",
		Accounts:  json.RawMessage(`[{"username":"robin"}]`),
	}
	m := Machine{
		Panel: "1.65.1", Host: "panel-dev",
		Interfaces: []string{"eth0", "eth1", "lo"},
		LanIface:   "eth1",
		Accounts:   []string{"robin"},
	}
	return c, m
}

func TestRestoringOntoItselfReportsOnlyWhatChanges(t *testing.T) {
	c, m := sameMachine()
	diffs := Compare(c, m)
	// The one account exists in both, so it is replaced -- which is worth
	// saying, since its password becomes the one in the backup.
	if d := findKind(diffs, "accounts"); d == nil {
		t.Fatalf("replacing an existing account was not reported: %v", kinds(diffs))
	}
	for _, unexpected := range []string{"host", "version", "interface", "incomplete"} {
		if findKind(diffs, unexpected) != nil {
			t.Errorf("restoring onto the same machine reported %q", unexpected)
		}
	}
	if NeedsChoice(diffs) {
		t.Error("restoring onto the same machine asked a question")
	}
}

func TestAMissingInterfaceAsksRatherThanRefusing(t *testing.T) {
	/* `lan_iface = eth1` restored onto a box whose LAN is eth2 is the
	 * 1.55.9 gap arriving deliberately: DHCP stops, the firewall omits the
	 * five rules that name it, and nothing says why.
	 *
	 * The decision was to REPORT and ASK -- not refuse, which would make
	 * replacement hardware unrestorable, and not guess, which costs
	 * somebody their network when it is wrong.
	 */
	c, m := sameMachine()
	c.Host = "old-router"
	m.Interfaces = []string{"eth0", "eth2", "lo"}
	m.LanIface = "eth2"

	diffs := Compare(c, m)
	d := findKind(diffs, "interface")
	if d == nil {
		t.Fatalf("a LAN interface that does not exist here was not reported: %v",
			kinds(diffs))
	}
	if !d.NeedsChoice {
		t.Error("it was reported without asking, so a restore could proceed blind")
	}
	if len(d.Options) == 0 || !contains(d.Options, "eth2") {
		t.Errorf("no usable interfaces were offered: %v", d.Options)
	}
	if !NeedsChoice(diffs) {
		t.Error("NeedsChoice did not notice the question")
	}
	// And the different machine is said first, because it changes what
	// everything else in the list means.
	if diffs[0].Kind != "host" {
		t.Errorf("the different machine was not reported first: %v", kinds(diffs))
	}
}

func TestAnInterfaceThatExistsButDiffersIsANoteNotAQuestion(t *testing.T) {
	// Both exist, so this is a change somebody may well intend -- worth
	// saying, not worth blocking.
	c, m := sameMachine()
	m.LanIface = "eth0"
	diffs := Compare(c, m)
	d := findKind(diffs, "interface")
	if d == nil {
		t.Fatal("a changed LAN interface was not reported")
	}
	if d.NeedsChoice {
		t.Error("a change between two interfaces that both exist asked a question")
	}
}

func TestAccountsAreNamedNotCounted(t *testing.T) {
	/* "3 accounts will be replaced" is a number somebody accepts.
	 * "robin will be replaced and alice will be removed" is a sentence
	 * they check. */
	c, m := sameMachine()
	c.Accounts = json.RawMessage(`[{"username":"robin"},{"username":"bob"}]`)
	m.Accounts = []string{"robin", "alice"}

	diffs := Compare(c, m)
	var replaced, removed *Difference
	for i := range diffs {
		if diffs[i].Kind != "accounts" {
			continue
		}
		if strings.Contains(diffs[i].What, "replaced") {
			replaced = &diffs[i]
		}
		if strings.Contains(diffs[i].What, "removed") {
			removed = &diffs[i]
		}
	}
	if replaced == nil || !strings.Contains(replaced.Detail, "robin") {
		t.Errorf("the replaced account was not named: %+v", replaced)
	}
	if removed == nil || !strings.Contains(removed.Detail, "alice") {
		t.Errorf("the removed account was not named: %+v", removed)
	}
}

func TestABackupWithNoAccountsIsCalledOut(t *testing.T) {
	// Restoring it leaves an appliance nobody can sign in to, which is a
	// reason to stop rather than something to notice in passing.
	c, m := sameMachine()
	c.Accounts = json.RawMessage(`[]`)
	/* Searched across ALL the account differences, not just the first.
	 * There are two here -- the existing account is removed, AND there is
	 * nobody left -- and a helper that takes the first found the wrong
	 * one. The check was right; the way this test looked was not. */
	diffs := Compare(c, m)
	found := false
	for _, d := range diffs {
		if d.Kind == "accounts" && strings.Contains(d.Detail, "no way") {
			found = true
		}
	}
	if !found {
		t.Fatalf("an account-less backup was not called out: %v", diffs)
	}
}

func TestWhatTheArchiveCouldNotReadIsSurfaced(t *testing.T) {
	/* A backup missing the VPN configuration looks exactly like a backup
	 * of a machine that had none, and only the archive knows which. */
	c, m := sameMachine()
	c.Missing = map[string]string{
		"WireGuard configuration": "no such file or directory",
	}
	diffs := Compare(c, m)
	d := findKind(diffs, "incomplete")
	if d == nil || !strings.Contains(d.What, "WireGuard") {
		t.Fatalf("the archive's own record of what it missed was dropped: %v", diffs)
	}
}

func TestAnUnreadableBackupIsOneClearDifference(t *testing.T) {
	diffs := Compare(nil, Machine{})
	if len(diffs) != 1 || diffs[0].Kind != "unreadable" {
		t.Fatalf("a nil backup produced %v", diffs)
	}
}

func TestTheConfParserTakesOnlyWhatItUnderstands(t *testing.T) {
	/* Deliberately small: this needs one key, and pulling in the config
	 * loader would give the preview the same failure mode as the thing it
	 * previews. A line it cannot read yields "", which reports nothing
	 * rather than something wrong. */
	if got := lanIfaceOf("# lan_iface = commented\nlan_iface = eth3\n"); got != "eth3" {
		t.Errorf("lan_iface: %q", got)
	}
	if got := lanIfaceOf("lan_addr = 192.168.50.1\n"); got != "" {
		t.Errorf("a different key was read as lan_iface: %q", got)
	}
	if got := lanIfaceOf("nonsense without an equals sign\n"); got != "" {
		t.Errorf("an unparseable line produced %q", got)
	}
}
