package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"panel/internal/backup"
	"panel/internal/conf"
	"panel/internal/store"
)

/* restoreCmd is the console's half of a restore.
 *
 * `boot-check` is the init script's hook. `status`, `confirm` and `revert`
 * were added at 1.72.0 because they were missing: `upgrade` has had all four
 * since it was built, and `restore` had only the hook -- so from a console
 * there was no way to ask whether a restore was pending, keep it, or undo
 * it. The page was the only route.
 *
 * That gap was found the hard way. The page's three controls were dead
 * (1.71.2), a restore sat unconfirmed, and there was no second way to reach
 * it: the only remaining option was to wait for the deadline and let the
 * machine undo it. A restore is exactly the operation whose recovery must
 * not depend on the panel's own interface working -- the same reasoning that
 * makes boot-check run before the database is opened.
 *
 * NONE of these talk to the broker. Like boot-check they read and write the
 * marker and snapshot directly, so they work on a machine where the panel is
 * not running, which is the machine most likely to need them.
 */
func restoreCmd(c *conf.Conf, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: panelctl restore <boot-check|status|confirm|revert>")
	}
	rc := backup.RestoreConfig{
		WorkDir: c.Str("restore_dir", "/var/db/panel/restore"),
	}
	switch args[0] {
	case "boot-check":
		return restoreBootCheck(c, rc)
	case "status":
		return restoreStatus(rc)
	case "confirm":
		return restoreConfirm(rc)
	case "revert":
		return restoreRevert(c, rc)
	default:
		return fmt.Errorf("unknown restore command %q", args[0])
	}
}

func restoreStatus(rc backup.RestoreConfig) error {
	st, err := backup.ReadRestoreState(rc)
	if err != nil {
		return err
	}
	defer printModulePlan(rc)
	if st == nil {
		fmt.Println("no restore is pending")
		/* Three situations look identical from the marker alone, and only
		 * one of them means there is something to undo.
		 *
		 * The first version of this printed "`revert` would undo that one"
		 * whenever a snapshot was present -- including immediately after a
		 * revert, when the snapshot IS what the machine is running and
		 * there is nothing left to go back to. That invites somebody to
		 * repeat a no-op and reads as though a restore were still hanging
		 * around. A snapshot being present and an undo being owed are
		 * different facts. */
		if at, was := backup.RevertedAt(rc); was {
			when := "earlier"
			if !at.IsZero() {
				when = at.Format("2006-01-02 15:04:05")
			}
			fmt.Printf("  the last restore was undone %s; nothing is left to undo\n", when)
			return nil
		}
		/* ConfirmRestore keeps the snapshot on purpose, so a restore
		 * confirmed in haste can still be undone a day later. Saying so is
		 * what makes that deliberate choice reachable. */
		if _, err := backup.LoadAccountsSnapshot(rc); err == nil {
			fmt.Println("  a snapshot from a kept restore is still here,")
			fmt.Println("  so `panelctl restore revert` would undo that one")
		}
		return nil
	}
	fmt.Printf("a restore from %s, applied %s by %s\n",
		st.From, st.StartedAt.Format("2006-01-02 15:04:05"), orUnknown(st.Actor))
	if len(st.Wrote) > 0 {
		fmt.Printf("  replaced: %s\n", strings.Join(st.Wrote, ", "))
	}
	/* WHAT ACTUALLY UNDOES IT, not what the marker's deadline suggests.
	 *
	 * The first version of this line, at 1.72.0, read "it will be undone
	 * after <deadline> or on the next boot". Both halves were wrong.
	 * `RestoreState.Deadline` is written and displayed and READ BY NOTHING
	 * -- there is no timer anywhere that acts on it -- and the boot rule
	 * undoes on the SECOND start, not the next one, because the restart a
	 * restore asks for is expected and decides nothing.
	 *
	 * So an unconfirmed restore persists indefinitely until the panel has
	 * started twice. Found on a real machine an hour past the deadline with
	 * the restore still pending. The deadline is reported as what it is --
	 * a recorded time nothing enforces -- rather than as a promise.
	 */
	fmt.Printf("  the panel has started %d time(s) since; it is undone on the second\n", st.Boots)
	fmt.Printf("  recorded deadline %s, which nothing enforces on its own\n",
		st.Deadline.Format("15:04:05"))
	fmt.Println("  `panelctl restore confirm` keeps it; `panelctl restore revert` undoes it now")
	return nil
}

/* printModulePlan says where switching the restore's modules is
 * (1.146.0, decision 225): the broker does it after the restart, and back
 * after an undo, so it can lag the files by a while -- an install. */
func printModulePlan(rc backup.RestoreConfig) {
	p, err := backup.LoadModulePlan(rc)
	if err != nil {
		fmt.Printf("  modules: %v\n", err)
		return
	}
	if p == nil {
		return
	}
	say := map[string]string{
		backup.PlanApply:    "the panel switches them when it next starts",
		backup.PlanApplying: "the panel is switching them as the backup has them",
		backup.PlanApplied:  "switched as the backup has them",
		backup.PlanUndo:     "the panel is switching them back as they were",
		backup.PlanUndone:   "back as they were before the restore",
	}[p.State]
	if say == "" {
		say = p.State
	}
	fmt.Printf("  modules: %s\n", say)
	ids := make([]string, 0, len(p.Problems))
	for id := range p.Problems {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		fmt.Printf("    %s: %s\n", id, p.Problems[id])
	}
}

func orUnknown(s string) string {
	if s == "" {
		return "an unrecorded actor"
	}
	return s
}

func restoreConfirm(rc backup.RestoreConfig) error {
	st, err := backup.ReadRestoreState(rc)
	if err != nil {
		return err
	}
	if st == nil {
		/* Not an error. Somebody reaching for this has just been told a
		 * restore might revert itself; "there is nothing to confirm" is the
		 * answer they need, and a non-zero exit would read as a failure to
		 * confirm rather than as nothing to do. */
		fmt.Println("no restore is pending, so there is nothing to confirm")
		return nil
	}
	if err := backup.ConfirmRestore(rc); err != nil {
		return err
	}
	fmt.Printf("kept; the restore from %s will not be undone\n", st.From)
	/* CHECKED, not asserted. ConfirmRestore keeps the snapshot on purpose,
	 * so this is usually true -- but "usually" is what makes a sentence a
	 * claim rather than a report, and somebody deciding whether they can
	 * still change their mind should not be told they can when the snapshot
	 * has gone. */
	if _, err := backup.LoadAccountsSnapshot(rc); err == nil {
		fmt.Println("the snapshot from before it is still here, so it can still be reverted")
	} else {
		fmt.Println("there is no snapshot to go back to now, so this cannot be reverted")
	}
	return nil
}

/* revert is the undo, available whether or not a restore is still pending.
 *
 * No marker with a snapshot present is the confirmed-then-regretted case
 * that ConfirmRestore keeps the snapshot for, so this does not refuse it --
 * it says which of the two situations it is acting on.
 */
func restoreRevert(c *conf.Conf, rc backup.RestoreConfig) error {
	st, err := backup.ReadRestoreState(rc)
	if err != nil {
		return err
	}
	if st != nil {
		fmt.Printf("undoing the restore from %s\n", st.From)
	} else {
		fmt.Println("no restore is pending; going back to the snapshot from the last one")
	}
	return undoBothHalves(c, rc)
}

/* restoreBootCheck runs before the database is opened, like the upgrade
 * check, and for the same reason: the situation it exists for is a panel
 * that will not start, which may well be a panel that cannot open its
 * database. Requiring the database first would make the recovery depend on
 * the thing being recovered from.
 */
func restoreBootCheck(c *conf.Conf, rc backup.RestoreConfig) error {
	undo, st, err := backup.NoteRestoreBoot(rc)
	if err != nil {
		return err
	}
	if st == nil {
		return nil // No restore is pending; nothing to decide.
	}
	if !undo {
		/* The first boot after a restore is the one the restore asked
		 * for. It decides nothing. */
		fmt.Fprintf(os.Stderr, "panelctl: a restore from %s is waiting to be "+
			"confirmed; this boot was expected\n", st.From)
		return nil
	}

	fmt.Fprintf(os.Stderr, "panelctl: a restore from %s was never confirmed "+
		"and this is the second boot, so it is being undone\n", st.From)
	return undoBothHalves(c, rc)
}

/* The undo itself, shared by boot-check and revert rather than written
 * twice.
 *
 * Undoing a restore has two halves and only one is free of the database.
 * The FILES come back without it; the ACCOUNTS cannot. So this does the
 * files first and unconditionally, then tries the accounts, reporting
 * loudly when it managed only half.
 *
 * HALF IS WORTH DOING. A restore stops the panel starting because of
 * panel.conf or a model, not because of the accounts table, so putting the
 * files back is the half that fixes the machine. Leaving the files broken
 * because the accounts could not be reached would be refusing the repair
 * that works.
 */
func undoBothHalves(c *conf.Conf, rc backup.RestoreConfig) error {
	accounts, accErr := backup.LoadAccountsSnapshot(rc)
	if err := backup.UndoRestore(sourcesFromConf(c), rc); err != nil {
		return fmt.Errorf("putting the files back: %w", err)
	}
	fmt.Fprintln(os.Stderr, "panelctl: the configuration files are back as "+
		"they were before the restore")

	if accErr != nil {
		return fmt.Errorf("the files were put back but the accounts from "+
			"before the restore could not be read, so they are still the "+
			"restored ones: %w", accErr)
	}
	// The accounts, and since 1.203.0 the household's records beside them.
	users, records, err := store.ParseBackupBlob(accounts)
	if err != nil {
		return fmt.Errorf("the files were put back but the saved accounts "+
			"could not be read: %w", err)
	}

	dbPath := c.Str("db", "/var/db/panel/panel.db")
	st2, err := store.Open(dbPath)
	if err != nil {
		/* The half that matters is done. Said as an error so the output
		 * carries it and somebody sees it, but the files are already back
		 * and the panel should start. */
		return fmt.Errorf("the files were put back but the database could "+
			"not be opened, so the accounts are still the ones from the "+
			"backup: %w", err)
	}
	defer st2.Close()

	if err := st2.ReplaceUsersFromBackup(context.Background(), users); err != nil {
		return fmt.Errorf("the files were put back but the accounts were "+
			"not: %w", err)
	}
	if err := st2.ReplaceRecordsFromBackup(context.Background(), records); err != nil {
		return fmt.Errorf("the files and the accounts were put back but the "+
			"household's records were not: %w", err)
	}
	fmt.Fprintln(os.Stderr, "panelctl: the accounts are back as they were too")
	/* Both halves are done, so the snapshot is now what the machine is
	 * running rather than something to go back to. Recorded only here --
	 * every earlier return left real work outstanding. A failure to write
	 * the note is not a failure of the undo, which has already happened. */
	if err := backup.MarkReverted(rc); err != nil {
		fmt.Fprintf(os.Stderr, "panelctl: the undo is complete but it could "+
			"not be noted, so `restore status` will still offer to revert: %v\n", err)
	}
	return nil
}

/* sourcesFromConf builds the same paths the broker uses.
 *
 * Duplicated from the broker deliberately: this runs when the broker is
 * not running -- that is the entire point -- so it cannot ask. The keys and
 * their defaults are the ones in panel.conf, read the same way, so the two
 * agree by reading the same file rather than by one trusting the other.
 */
func sourcesFromConf(c *conf.Conf) backup.Sources {
	wgDir := c.Str("wg_dir", "/etc/wireguard")
	wgIface := c.Str("wg_iface", "wg0")
	return backup.Sources{
		PanelConf:     c.Path(),
		FirewallModel: filepath.Join(c.Str("fw_state_dir", "/var/db/panel/fw"), "model.json"),
		DHCPModel:     filepath.Join(c.Str("dhcp_state_dir", "/var/db/panel/dhcp"), "model.json"),
		WireGuardConf: filepath.Join(wgDir, wgIface+".conf"),
		// The household's and the devices' files (1.203.0), as the broker has them.
		State: backup.StatePaths(backup.StateDirs{Firewall: c.Str("fw_state_dir", "/var/db/panel/fw"),
			DHCP: c.Str("dhcp_state_dir", "/var/db/panel/dhcp"), WG: c.Str("wg_state_dir", "/var/db/panel/wg"),
			Split: c.Str("split_state_dir", "/var/db/panel/split")}),
	}
}
