package backup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func restoreSetup(t *testing.T) (Sources, RestoreConfig, *Contents) {
	t.Helper()
	d := t.TempDir()
	w := func(name, body string) string {
		p := filepath.Join(d, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	src := Sources{
		PanelConf:     w("panel.conf", "# mine\nlan_iface = eth1\nssh_port = 22\n"),
		FirewallModel: w("fw.json", `{"rules":[{"id":"now"}]}`),
		DHCPModel:     w("dhcp.json", `{"interface":"eth1"}`),
		WireGuardConf: w("wg0.conf", "[Interface]\nPrivateKey = NOW\n"),
	}
	c := &Contents{
		Host: "old-router", Panel: "1.60.0",
		PanelConf:     "# theirs\nlan_iface = eth9\nssh_port = 2222\n",
		FirewallModel: json.RawMessage(`{"rules":[{"id":"restored"}]}`),
		DHCPModel:     json.RawMessage(`{"interface":"eth9"}`),
		WireGuardConf: "[Interface]\nPrivateKey = RESTORED\n",
	}
	return src, RestoreConfig{WorkDir: filepath.Join(d, "work")}, c
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestARestoreWritesTheBackupAndKeepsWhatItReplaced(t *testing.T) {
	src, rc, c := restoreSetup(t)
	st, err := ApplyRestore(c, src, rc, "", "tester", 10*time.Minute, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, src.FirewallModel), "restored") {
		t.Error("the firewall model was not replaced")
	}
	if !strings.Contains(read(t, src.WireGuardConf), "RESTORED") {
		t.Error("the WireGuard configuration was not replaced")
	}
	if len(st.Wrote) != 4 {
		t.Errorf("the marker records %v as written", st.Wrote)
	}
	// And the snapshot holds what was there.
	if !strings.Contains(read(t, filepath.Join(rc.snapshotDir(), "firewall.json")), "now") {
		t.Error("the previous firewall model was not kept")
	}
}

func TestUndoingPutsEverythingBack(t *testing.T) {
	src, rc, c := restoreSetup(t)
	before := read(t, src.PanelConf)
	if _, err := ApplyRestore(c, src, rc, "", "tester", 10*time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	if err := UndoRestore(src, rc); err != nil {
		t.Fatal(err)
	}
	if read(t, src.PanelConf) != before {
		t.Error("panel.conf did not come back byte for byte")
	}
	if !strings.Contains(read(t, src.FirewallModel), "now") {
		t.Error("the firewall model did not come back")
	}
	if st, _ := ReadRestoreState(rc); st != nil {
		t.Error("the marker survived the undo, so something may undo it again")
	}
}

func TestUndoingRemovesWhatTheRestoreIntroduced(t *testing.T) {
	/* A file absent before the restore is absent from the snapshot, and
	 * "back to how it was" means removing it -- not leaving behind
	 * something the restore brought. */
	src, rc, c := restoreSetup(t)
	os.Remove(src.WireGuardConf)
	if _, err := ApplyRestore(c, src, rc, "", "tester", 10*time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(src.WireGuardConf); err != nil {
		t.Fatal("the restore did not write the VPN configuration")
	}
	if err := UndoRestore(src, rc); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(src.WireGuardConf); err == nil {
		t.Error("undoing left behind a file the restore introduced")
	}
}

func TestAnAbsentPartIsLeftAloneNotEmptied(t *testing.T) {
	/* A backup taken on a machine with no VPN must not delete the VPN on a
	 * machine that has one. */
	src, rc, c := restoreSetup(t)
	c.WireGuardConf = ""
	if _, err := ApplyRestore(c, src, rc, "", "tester", 10*time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, src.WireGuardConf), "NOW") {
		t.Error("a part absent from the backup overwrote this machine's copy")
	}
}

func TestTheInterfaceAnswerIsWrittenIn(t *testing.T) {
	// The answer to the question the preview asks.
	src, rc, c := restoreSetup(t)
	if _, err := ApplyRestore(c, src, rc, "eth2", "tester", 10*time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	got := read(t, src.PanelConf)
	if !strings.Contains(got, "lan_iface = eth2") {
		t.Fatalf("the chosen interface was not written: %q", got)
	}
	if strings.Contains(got, "eth9") {
		t.Error("the backup's own interface survived the remap")
	}
	/* Everything else byte for byte: panel.conf is somebody's file, and a
	 * restore that reformatted it would change things nobody asked about. */
	if !strings.Contains(got, "# theirs") || !strings.Contains(got, "ssh_port = 2222") {
		t.Errorf("the rest of the file did not survive: %q", got)
	}
}

func TestAMissingLanIfaceIsAppendedWithAReason(t *testing.T) {
	src, rc, c := restoreSetup(t)
	c.PanelConf = "ssh_port = 22\n"
	if _, err := ApplyRestore(c, src, rc, "eth2", "tester", 10*time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	got := read(t, src.PanelConf)
	if !strings.Contains(got, "lan_iface = eth2") {
		t.Fatalf("no interface was written: %q", got)
	}
	if !strings.Contains(got, "during a restore") {
		t.Errorf("the line appeared with no explanation: %q", got)
	}
}

func TestTwoRestoresAtOnceAreRefused(t *testing.T) {
	/* A restore started while another is unconfirmed would snapshot the
	 * half-restored machine as the thing to go back to, which makes the
	 * safety net a copy of the problem. */
	src, rc, c := restoreSetup(t)
	if _, err := ApplyRestore(c, src, rc, "", "tester", 10*time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyRestore(c, src, rc, "", "tester", 10*time.Minute, nil); err == nil {
		t.Fatal("a second restore started over an unconfirmed one")
	}
}

func TestConfirmingKeepsTheSnapshot(t *testing.T) {
	/* Symmetry with RollBack: "seems fine so far" turns out wrong a day
	 * later, so undoing a confirmed restore stays possible. */
	src, rc, c := restoreSetup(t)
	if _, err := ApplyRestore(c, src, rc, "", "tester", 10*time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	if err := ConfirmRestore(rc); err != nil {
		t.Fatal(err)
	}
	if st, _ := ReadRestoreState(rc); st != nil {
		t.Error("the marker survived confirmation")
	}
	if _, err := os.Stat(filepath.Join(rc.snapshotDir(), "panel.conf")); err != nil {
		t.Error("confirming threw away the snapshot, so nothing can undo it now")
	}
	if err := UndoRestore(src, rc); err != nil {
		t.Errorf("undoing a confirmed restore failed: %v", err)
	}
}

func TestOneBootDecidesNothingAndTwoUndoes(t *testing.T) {
	/* The restart that completes a restore is expected, so one boot is not
	 * evidence. A second with the marker still there means nobody was able
	 * to confirm -- which is what a restore that broke the panel looks
	 * like from outside. */
	src, rc, c := restoreSetup(t)
	if _, err := ApplyRestore(c, src, rc, "", "tester", 10*time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	undo, _, err := NoteRestoreBoot(rc)
	if err != nil {
		t.Fatal(err)
	}
	if undo {
		t.Fatal("the first boot after a restore decided to undo it")
	}
	undo, _, err = NoteRestoreBoot(rc)
	if err != nil {
		t.Fatal(err)
	}
	if !undo {
		t.Fatal("a second boot with the restore unconfirmed did not undo it")
	}
	_ = src
}

func TestAnUnreadableMarkerMeansSomethingIsOwed(t *testing.T) {
	_, rc, _ := restoreSetup(t)
	os.MkdirAll(rc.WorkDir, 0o700)
	os.WriteFile(rc.markerPath(), []byte("{not json"), 0o600)
	st, err := ReadRestoreState(rc)
	if err != nil || st == nil {
		t.Fatalf("an unreadable marker was read as no restore: %v %v", st, err)
	}
}

func TestTheSecondBootUndoesEvenWithoutAccounts(t *testing.T) {
	/* The boot check's two halves. The FILES come back without a database;
	 * the accounts cannot. A restore stops the panel starting because of
	 * panel.conf or a model, not because of the accounts table -- so
	 * putting the files back is the half that fixes the machine, and
	 * refusing it because the other half is unreachable would be declining
	 * the repair that works.
	 *
	 * Here the accounts snapshot is missing entirely, which is the worst
	 * case: the undo must still restore the files.
	 */
	src, rc, c := restoreSetup(t)
	if _, err := ApplyRestore(c, src, rc, "", "tester", 10*time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	os.Remove(filepath.Join(rc.snapshotDir(), "accounts.json"))

	if _, err := LoadAccountsSnapshot(rc); err == nil {
		t.Fatal("a missing accounts snapshot was read as an empty one")
	}
	NoteRestoreBoot(rc)
	undo, _, err := NoteRestoreBoot(rc)
	if err != nil || !undo {
		t.Fatalf("the second boot did not decide to undo: %v %v", undo, err)
	}
	if err := UndoRestore(src, rc); err != nil {
		t.Fatalf("the files could not be put back: %v", err)
	}
	if !strings.Contains(read(t, src.FirewallModel), "now") {
		t.Fatal("the files were not restored when the accounts were missing")
	}
}

func TestTheAccountsSnapshotRoundTrips(t *testing.T) {
	src, rc, c := restoreSetup(t)
	if _, err := ApplyRestore(c, src, rc, "", "tester", 10*time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	want := `[{"username":"robin","pw_hash":"x"}]`
	if err := SaveAccountsSnapshot(rc, []byte(want)); err != nil {
		t.Fatal(err)
	}
	got, err := LoadAccountsSnapshot(rc)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("the accounts snapshot came back as %q", got)
	}
	// An empty set is refused at save time: "there were no accounts" is
	// not a thing that can be true of a working appliance.
	if err := SaveAccountsSnapshot(rc, nil); err == nil {
		t.Fatal("an empty accounts snapshot was accepted")
	}
}
