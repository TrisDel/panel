package main

import (
	"fmt"
	"log"
	"os"
	"os/user"
	"strconv"
	"syscall"

	"panel/internal/conf"
)

/* Making the panel's own files right, at every start.
 *
 * # WHY THIS EXISTS
 *
 * The installer sets ownership and modes correctly. Then things happen:
 * `panelctl` run as root creates a file the unprivileged panel must write,
 * an operator copies a configuration in, an image is installed by copying a
 * running system. Each leaves a file the panel cannot use, and the failure
 * arrives later and somewhere else --
 *
 *	panel-api: fatal: open /etc/panel/panel.conf: permission denied
 *	panel-api: create session: attempt to write a readonly database
 *
 * -- one of which stops the panel entirely and one of which serves the
 * login page and then refuses the password, which reads as a wrong
 * password and is not one.
 *
 * Both were found on an installed appliance by an operator who then had to
 * be told which chown to run. **That is the panel's job, not theirs.** It
 * runs as root at start, it knows which account it drops to, and it knows
 * where its files are.
 *
 * # WHAT IT WILL NOT DO
 *
 * It does not create anything, does not recurse into directories it was not
 * told about, and touches only paths named in the configuration. Every
 * change is logged with what it was and what it became, because a program
 * that silently rewrites permissions is worse than one that fails.
 *
 * A failure here is a warning, not a stop: the panel may still work, and a
 * refusal to start would turn a cosmetic problem into an outage.
 */

type pathRule struct {
	path  string
	owner string // "panel" or "root"
	mode  os.FileMode
	what  string
}

func ensureOwnPaths(c *conf.Conf, panelUser, panelGroup string, lg *log.Logger) {
	if os.Geteuid() != 0 {
		return // nothing to fix and no way to fix it
	}
	uid, gid, err := panelIDs(panelUser, panelGroup)
	if err != nil {
		lg.Printf("WARNING: cannot check the panel's own files: %v", err)
		return
	}

	/* FILES ONLY. NEVER DIRECTORIES.
	 *
	 * The first version of this also fixed the directories holding the
	 * configuration and the database, and `make smoke` went red with
	 * masterd refusing to start: it had chowned the test tree to the panel
	 * group and tightened it to 0750, and then could not enter its own
	 * directory to read the TLS key.
	 *
	 * The test failure is the small half. The large half is that a
	 * directory is inferred -- `filepath.Dir(c.Path())` -- and an operator
	 * running `panel-masterd -f /etc/panel.conf` would have had the WHOLE
	 * OF /etc chowned to the panel group and stripped of its world bits,
	 * by a process running as root.
	 *
	 * The panel does not own the directories it is installed into; the
	 * installer places them and an operator may have their own reasons for
	 * how they look. What the panel owns is the files it created or must
	 * write, each named here explicitly, none of them derived.
	 */
	db := c.Str("db", "/var/db/panel/panel.db")
	rules := []pathRule{
		/* The configuration: root-owned so the panel cannot rewrite its own
		 * settings, group-readable so it can read them. That split is the
		 * point, and a rewrite that loses the group breaks it. */
		{c.Path(), "root", 0o640, "the configuration"},

		/* The database: the panel writes sessions, audit entries and
		 * settings here on every request. Three files, created at
		 * different moments by whichever process got there first. */
		{db, "panel", 0o640, "the database"},
		{db + "-wal", "panel", 0o640, "the database write-ahead log"},
		{db + "-shm", "panel", 0o640, "the database index"},
	}

	for _, r := range rules {
		fixOne(r, uid, gid, lg)
	}
}

func fixOne(r pathRule, panelUID, panelGID int, lg *log.Logger) {
	fi, err := os.Lstat(r.path)
	if err != nil {
		return // not there is not this function's business
	}
	/* A directory reached here would be a bug in the rules above, and the
	 * consequence of chowning one is large enough to check for rather than
	 * rely on. */
	if fi.IsDir() {
		lg.Printf("WARNING: %s (%s) is a directory and was left alone",
			r.what, r.path)
		return
	}
	// A symlink is followed by nothing here: chowning through one is how a
	// privileged process is talked into changing a file it never meant to.
	if fi.Mode()&os.ModeSymlink != 0 {
		lg.Printf("WARNING: %s (%s) is a symlink and was left alone",
			r.what, r.path)
		return
	}

	wantUID, wantGID := 0, panelGID
	if r.owner == "panel" {
		wantUID = panelUID
	}

	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		if int(st.Uid) != wantUID || int(st.Gid) != wantGID {
			if err := os.Chown(r.path, wantUID, wantGID); err != nil {
				lg.Printf("WARNING: %s (%s) is owned %d:%d and should be "+
					"%d:%d, and could not be changed: %v",
					r.what, r.path, st.Uid, st.Gid, wantUID, wantGID, err)
				return
			}
			lg.Printf("fixed the owner of %s (%s): %d:%d -> %d:%d",
				r.what, r.path, st.Uid, st.Gid, wantUID, wantGID)
		}
	}

	/* Modes are only ever TIGHTENED here, never loosened.
	 *
	 * An operator who deliberately made something more restrictive should
	 * keep it; one whose file is more permissive than intended -- 0644 on a
	 * database holding password hashes, which is what SQLite creates --
	 * should not. So the rule is: clear any bit the rule does not allow,
	 * and add none.
	 */
	have := fi.Mode().Perm()
	want := have & r.mode
	if want != have {
		if err := os.Chmod(r.path, want); err != nil {
			lg.Printf("WARNING: %s (%s) is %v, wanted no more than %v, and "+
				"could not be changed: %v", r.what, r.path, have, r.mode, err)
			return
		}
		lg.Printf("tightened the mode of %s (%s): %v -> %v",
			r.what, r.path, have, want)
	}
}

/* panelIDs is the uid of the panel account and the gid of the panel GROUP.
 *
 * Deliberately not the account's primary gid, which is what lookupIDs in
 * ids.go returns: panel_user and panel_group are configured separately and
 * an installation may put the panel account in a shared group. The group
 * that must be able to read the configuration is panel_group.
 */
func panelIDs(panelUser, panelGroup string) (int, int, error) {
	uid, _, err := lookupIDs(panelUser)
	if err != nil {
		return 0, 0, err
	}
	g, err := user.LookupGroup(panelGroup)
	if err != nil {
		return 0, 0, fmt.Errorf("group %q: %w", panelGroup, err)
	}
	gid, err := strconv.Atoi(g.Gid)
	if err != nil {
		return 0, 0, err
	}
	return uid, gid, nil
}
