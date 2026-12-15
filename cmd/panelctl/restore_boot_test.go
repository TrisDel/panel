package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/backup"
	"panel/internal/conf"
	"panel/internal/store"
)

/* The console half of a restore, which did not exist until 1.72.0.
 *
 * `upgrade` has had status, confirm and revert since it was built; `restore`
 * had only the init script's boot-check, so a machine whose panel could not
 * be used -- which is the machine a restore is most likely to have created
 * -- had no way to see a pending restore, keep it, or undo it.
 *
 * These exercise the paths against a real marker and a real snapshot rather
 * than asserting that the functions exist. The half that matters is the
 * revert: it has to put the FILES back even when the accounts cannot be.
 */

// A conf pointing at a temp tree, with the marker and snapshot the real
// restore path writes.
func restoreFixture(t *testing.T) (*conf.Conf, backup.RestoreConfig, string) {
	t.Helper()
	dir := t.TempDir()
	for _, sub := range []string{"restore/snapshot", "fw", "dhcp", "wg"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	confPath := filepath.Join(dir, "panel.conf")
	body := "db = " + filepath.Join(dir, "panel.db") + "\n" +
		"restore_dir = " + filepath.Join(dir, "restore") + "\n" +
		"fw_state_dir = " + filepath.Join(dir, "fw") + "\n" +
		"dhcp_state_dir = " + filepath.Join(dir, "dhcp") + "\n" +
		"wg_dir = " + filepath.Join(dir, "wg") + "\n" +
		"wg_iface = wg0\n"
	if err := os.WriteFile(confPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := conf.Load(confPath)
	if err != nil {
		t.Fatal(err)
	}
	rc := backup.RestoreConfig{WorkDir: filepath.Join(dir, "restore")}
	return c, rc, dir
}

func writeMarker(t *testing.T, rc backup.RestoreConfig) {
	t.Helper()
	marker := `{"from":"panel-dev","started_at":"2026-09-17T11:53:00Z",` +
		`"deadline":"2026-09-17T12:03:00Z","actor":"admin","boots":1,` +
		`"wrote":["panel.conf"]}`
	if err := os.WriteFile(filepath.Join(rc.WorkDir, "restore.json"),
		[]byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreStatusReadsAPendingRestore(t *testing.T) {
	_, rc, _ := restoreFixture(t)

	// Nothing pending is not an error: it is the answer.
	if err := restoreStatus(rc); err != nil {
		t.Fatalf("status with nothing pending: %v", err)
	}

	writeMarker(t, rc)
	if err := restoreStatus(rc); err != nil {
		t.Fatalf("status with a restore pending: %v", err)
	}
	st, err := backup.ReadRestoreState(rc)
	if err != nil || st == nil {
		t.Fatalf("status must not consume the marker: %v %v", st, err)
	}
}

func TestRestoreConfirmKeepsItAndIsSafeToRepeat(t *testing.T) {
	_, rc, _ := restoreFixture(t)
	writeMarker(t, rc)

	if err := restoreConfirm(rc); err != nil {
		t.Fatal(err)
	}
	st, err := backup.ReadRestoreState(rc)
	if err != nil {
		t.Fatal(err)
	}
	if st != nil {
		t.Error("the marker is still there after confirm, so it would still revert")
	}
	/* Confirming when there is nothing pending answers rather than fails.
	 * Somebody reaching for this has just been told a restore might undo
	 * itself; a non-zero exit would read as a failure to confirm. */
	if err := restoreConfirm(rc); err != nil {
		t.Errorf("confirming with nothing pending should not be an error: %v", err)
	}
}

/* The one that matters: the files come back even when the accounts cannot.
 *
 * An empty account set is refused by ReplaceUsersFromBackup on purpose -- it
 * would leave a machine nobody can sign in to -- so this is also the
 * "accounts half is unreachable" case, and the files must still be restored.
 */
func TestRestoreRevertPutsFilesBackEvenWhenAccountsCannot(t *testing.T) {
	c, rc, dir := restoreFixture(t)
	writeMarker(t, rc)

	snap := filepath.Join(rc.WorkDir, "snapshot")
	if err := os.WriteFile(filepath.Join(snap, "firewall.json"),
		[]byte(`{"rules":["from before the restore"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snap, "accounts.json"), []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(dir, "fw", "model.json")
	if err := os.WriteFile(live, []byte(`{"rules":["the restored one"]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	err := restoreRevert(c, rc)
	if err == nil {
		t.Fatal("an unreachable accounts half must be reported, not swallowed")
	}

	got, readErr := os.ReadFile(live)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(got) != `{"rules":["from before the restore"]}` {
		t.Errorf("the files were not put back: %s", got)
	}
}

// And the whole way through, with accounts that can be written.
func TestRestoreRevertPutsBothHalvesBack(t *testing.T) {
	c, rc, dir := restoreFixture(t)
	writeMarker(t, rc)
	ctx := context.Background()

	st, err := store.Open(filepath.Join(dir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUser(ctx, "robin", "Robin",
		"a-long-enough-passphrase", []string{"admin"}); err != nil {
		t.Fatal(err)
	}
	users, err := st.ExportUsersForBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()

	blob, err := json.Marshal(users)
	if err != nil {
		t.Fatal(err)
	}
	snap := filepath.Join(rc.WorkDir, "snapshot")
	if err := os.WriteFile(filepath.Join(snap, "accounts.json"), blob, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snap, "firewall.json"),
		[]byte(`{"rules":["from before the restore"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fw", "model.json"),
		[]byte(`{"rules":["the restored one"]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := restoreRevert(c, rc); err != nil {
		t.Fatalf("revert: %v", err)
	}

	st2, err := store.Open(filepath.Join(dir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	back, err := st2.ExportUsersForBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(back) != 1 || back[0].Username != "robin" {
		t.Errorf("the accounts were not put back: %+v", back)
	}
}

/* Status must tell three situations apart that look identical from the
 * marker alone: a restore pending, a kept restore whose snapshot could
 * still be undone, and a restore that has ALREADY been undone.
 *
 * The third was reported as the second. Immediately after a successful
 * revert, status said a snapshot was here and `revert` would undo it --
 * about a machine where the snapshot IS what is running and there is
 * nothing left to go back to. Seen on a real machine one command after
 * the revert that had just worked.
 */
func TestStatusDoesNotOfferToUndoARevertThatAlreadyHappened(t *testing.T) {
	c, rc, dir := restoreFixture(t)
	writeMarker(t, rc)
	ctx := context.Background()

	st, err := store.Open(filepath.Join(dir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateUser(ctx, "robin", "", "a-long-enough-passphrase",
		[]string{"admin"}); err != nil {
		t.Fatal(err)
	}
	users, err := st.ExportUsersForBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	blob, err := json.Marshal(users)
	if err != nil {
		t.Fatal(err)
	}
	snap := filepath.Join(rc.WorkDir, "snapshot")
	if err := os.WriteFile(filepath.Join(snap, "accounts.json"), blob, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snap, "firewall.json"),
		[]byte(`{"rules":["before"]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Before the revert an undo is genuinely owed.
	if _, was := backup.RevertedAt(rc); was {
		t.Fatal("nothing has been reverted yet")
	}
	if err := restoreRevert(c, rc); err != nil {
		t.Fatal(err)
	}
	// After it, there is nothing left to undo and that has to be visible.
	if _, was := backup.RevertedAt(rc); !was {
		t.Error("a completed revert was not recorded, so status would keep " +
			"offering to undo a restore that is already undone")
	}
}

/* A files-only undo is NOT a completed one.
 *
 * Recording it as finished would tell somebody the machine is back when
 * the accounts are still the backup's -- the half-and-half state the undo
 * path exists to avoid.
 */
func TestAHalfUndoIsNotRecordedAsFinished(t *testing.T) {
	c, rc, dir := restoreFixture(t)
	writeMarker(t, rc)

	snap := filepath.Join(rc.WorkDir, "snapshot")
	// An empty account set is refused, so the accounts half cannot complete.
	if err := os.WriteFile(filepath.Join(snap, "accounts.json"), []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snap, "firewall.json"),
		[]byte(`{"rules":["before"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fw", "model.json"),
		[]byte(`{"rules":["restored"]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := restoreRevert(c, rc); err == nil {
		t.Fatal("a half undo must be reported")
	}
	if _, was := backup.RevertedAt(rc); was {
		t.Error("a files-only undo was recorded as a completed one")
	}
}

// stdoutOf runs fn and returns what it printed.
func stdoutOf(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	was := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	fn()
	os.Stdout = was
	w.Close()
	return <-done
}

/* Status says where switching the restore's modules is, and what would
 * not switch (1.146.0, decision 225), pending or kept. */
func TestStatusSaysWhereTheModulesAre(t *testing.T) {
	_, rc, _ := restoreFixture(t)
	writeMarker(t, rc)
	p := &backup.ModulePlan{Want: map[string]bool{"wifi": true}, Before: map[string]bool{"wifi": false},
		State: backup.PlanApplied, Problems: map[string]string{"wifi": "not switched: there is no radio"}}
	if err := backup.SaveModulePlan(rc, p); err != nil {
		t.Fatal(err)
	}
	out := stdoutOf(t, func() { restoreStatus(rc) })
	if !strings.Contains(out, "modules: switched as the backup has them") ||
		!strings.Contains(out, "wifi: not switched: there is no radio") {
		t.Errorf("pending:\n%s", out)
	}
	restoreConfirm(rc)
	p.State, p.Problems = backup.PlanUndo, nil
	backup.SaveModulePlan(rc, p)
	if out = stdoutOf(t, func() { restoreStatus(rc) }); !strings.Contains(out, "switching them back as they were") {
		t.Errorf("kept, then undone:\n%s", out)
	}
}

/* The automatic undo at boot, with the accounts in their 1.203.0 shape --
 * {"users", "records"} -- puts the household's records back too: a
 * restore nobody kept leaves no stranger's names or people behind, and a
 * schedule left by the restore goes. */
func TestRestoreRevertPutsTheHouseholdBack(t *testing.T) {
	c, rc, dir := restoreFixture(t)
	writeMarker(t, rc)
	ctx := context.Background()
	st, err := store.Open(filepath.Join(dir, "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	st.CreateUser(ctx, "robin", "Robin", "a-long-enough-passphrase", []string{"admin"})
	st.AddPerson(ctx, "Mine", "blue", "")
	users, _ := st.ExportUsersForBackup(ctx)
	records, _ := st.ExportRecordsForBackup(ctx)
	// What the restore brought, to be taken away again.
	st.RemovePerson(ctx, 1)
	st.AddPerson(ctx, "Theirs", "teal", "")
	st.HouseholdSet(ctx, "schedule.person.2", "x")
	st.Close()
	blob, _ := json.Marshal(map[string]any{"users": users, "records": records})
	if err := os.WriteFile(filepath.Join(rc.WorkDir, "snapshot", "accounts.json"), blob, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := restoreRevert(c, rc); err != nil {
		t.Fatalf("revert: %v", err)
	}
	st2, _ := store.Open(filepath.Join(dir, "panel.db"))
	defer st2.Close()
	people, _ := st2.People(ctx)
	left, _ := st2.HouseholdGet(ctx, "schedule.person.2")
	if len(people) != 1 || people[0].Name != "Mine" || left != "" {
		t.Errorf("the household not put back: %+v %q", people, left)
	}
}
