package main

import (
	"fmt"
	"os"
	"path/filepath"

	"panel/internal/conf"
	"panel/internal/upgrade"
)

/* The upgrade commands panelctl offers, and why they are here rather than
 * only in the panel.
 *
 * `boot-check` is the half of the rollback that cannot live inside the
 * panel. An upgrade replaces the panel; if the new version does not
 * start, there is nothing running to notice, nothing counting down and
 * nothing to put the old one back. So the init script asks this before
 * starting anything, and it decides from a marker on disk.
 *
 * The rule: a second boot with the marker still there means the first
 * boot did not go well enough for anybody to confirm. One boot is not
 * enough -- an upgrade ends in a restart, so the first is expected.
 */
func upgradeCmd(c *conf.Conf, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: panelctl upgrade <boot-check|status|confirm|revert>")
	}
	cfg := upgradeConfig(c)

	switch args[0] {
	case "boot-check":
		return bootCheck(cfg)
	case "status":
		return upgradeStatus(cfg)
	case "confirm":
		if err := upgrade.Confirm(cfg); err != nil {
			return err
		}
		fmt.Println("kept; nothing will undo this upgrade now")
		return nil
	case "revert":
		if err := upgrade.Revert(cfg); err != nil {
			return err
		}
		fmt.Println("the previous version is back; restart the panel")
		return nil
	default:
		return fmt.Errorf("unknown upgrade command %q", args[0])
	}
}

func upgradeConfig(c *conf.Conf) upgrade.Config {
	return upgrade.Config{
		SbinDir: c.Str("sbin_dir", "/usr/local/sbin"),
		/* The share root, not web_dir -- see the note in
		 * cmd/panel-brokerd. This one matters twice over: the boot check
		 * reverts through it, so getting it wrong would corrupt the tree
		 * while undoing an upgrade that had already gone badly. */
		ShareDir: filepath.Dir(c.Str("web_dir", "/usr/local/share/panel/web")),
		WorkDir:  c.Str("upgrade_dir", "/var/db/panel/upgrade"),
		Version:  version,
	}
}

/* bootCheck is called by the init script before the panel starts.
 *
 * Prints nothing and exits 0 when there is nothing to do, because it runs
 * on every boot and a line on every boot is a line nobody reads. It is
 * loud only when it acts.
 */
func bootCheck(cfg upgrade.Config) error {
	revert, st, err := upgrade.NoteBoot(cfg)
	if err != nil {
		/* Not fatal. A marker that cannot be read must not stop the
		 * machine from starting the panel -- that would turn a confused
		 * upgrade into no panel at all, which is worse than either
		 * outcome the check is choosing between. */
		fmt.Fprintf(os.Stderr, "panel: could not read the upgrade marker: %v\n", err)
		return nil
	}
	if st == nil {
		return nil
	}
	if !revert {
		fmt.Printf("panel: upgrade to %s is waiting to be confirmed "+
			"(boot %d; it will be undone on the next one)\n", st.Version, st.Boots)
		return nil
	}

	fmt.Printf("panel: upgrade to %s was not confirmed -- putting %s back\n",
		st.Version, st.From)
	if err := upgrade.Revert(cfg); err != nil {
		/* Also not fatal, and this is the worst case: the new version is
		 * in place, nobody confirmed it, and it cannot be undone. Said
		 * plainly, and the panel is still started -- a broken panel that
		 * says why beats no panel at all. */
		fmt.Fprintf(os.Stderr, "panel: the previous version could not be restored: %v\n", err)
		fmt.Fprintf(os.Stderr, "panel: a copy is in %s\n", filepath.Join(cfg.WorkDir, "previous"))
		return nil
	}
	fmt.Println("panel: the previous version is back")
	return nil
}

/* ON DISK, not "running".
 *
 * `cfg.Version` is the version stamped into THIS BINARY at build time, and
 * this binary is one of the files an upgrade replaces. So it reports what is
 * on disk, which is not what the panel process is running whenever the two
 * differ -- and they differ for the entire window between replacing the
 * files and restarting, which is exactly the window this command exists for.
 *
 * It said "running 1.72.5" on a machine whose panel was running 1.72.6,
 * moments after an unconfirmed upgrade was undone. The page had it right:
 * Running 1.72.6, on disk 1.72.5. Somebody reaching for the console to
 * settle a disagreement with the page got a confident wrong answer.
 *
 * It cannot learn the running version without asking the panel, and the
 * situation this runs in is a panel that may not be answering. So it says
 * what it knows and names the thing that knows the rest.
 */
func upgradeStatus(cfg upgrade.Config) error {
	st, err := upgrade.ReadState(cfg)
	if err != nil {
		return err
	}
	if st == nil {
		fmt.Printf("the files on disk are %s; no upgrade is pending\n", cfg.Version)
		fmt.Println("  what the panel PROCESS is running is not visible from here;")
		fmt.Println("  the page's Version card says both, and a restart makes them agree")
		return nil
	}
	fmt.Printf("upgrade to %s from %s, applied %s\n",
		st.Version, st.From, st.StartedAt.Format("2006-01-02 15:04:05"))
	fmt.Printf("  the files on disk are %s\n", cfg.Version)
	if st.Deadline.IsZero() {
		fmt.Printf("  not yet running; its %s to be kept start when the panel restarts into it\n", st.Window)
	} else {
		fmt.Printf("  not yet confirmed; it will be undone after %s or on the next boot\n",
			st.Deadline.Format("15:04:05"))
	}
	return nil
}
