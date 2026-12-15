// Package durable writes files that survive losing power.
//
// # WHY THIS IS A PACKAGE AND NOT A HELPER
//
// The reasoning lived in internal/broker/server/durable.go and was used by
// the firewall, DHCP and DNS commits and by nothing else. The two files it
// mattered most for were written elsewhere and did not use it:
//
//	internal/upgrade/upgrade.go   the unconfirmed-upgrade marker
//	internal/backup/restore.go    the unconfirmed-restore marker
//
// Both did os.WriteFile followed by os.Rename -- exactly the two mistakes
// the original comment names. A rule explained where it is obeyed does not
// reach the place that needed it, which is the same fault as errorText at
// 1.71.3, one level down.
//
// # WHAT LOSING THESE COSTS
//
// The marker is the ONLY thing that makes an unconfirmed upgrade or restore
// revert. It is written, and then there is a ten-minute window in which
// somebody is expected to decide. A machine that loses power inside that
// window and comes back with the marker missing has silently KEPT a change
// nobody approved -- boot-check finds nothing pending and does nothing.
//
// That is the same safety net that failed at 1.72.2, reached by a different
// road: there the boot-check was never installed, here the thing it looks
// for evaporates. A router in a cupboard losing power mid-upgrade is not a
// rare event; it is the event the confirm window exists for.
package durable

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

/* WriteFile writes a file so that a power cut leaves either the old
 * contents or the new ones, never a name pointing at nothing.
 *
 * rename(2) is atomic but NOT durable: it replaces the name immediately as
 * far as any process is concerned, and the directory entry may still be in
 * memory when the power goes. And a file written without being synced can
 * exist, have the right name, and contain nothing -- which is worse than
 * missing, because a truncated JSON marker reads as corruption rather than
 * as absence.
 *
 * So: contents synced before the rename, directory synced after it.
 */
func WriteFile(path string, body []byte, mode os.FileMode) error {
	/* WHO COULD READ THE OLD FILE MUST STILL BE ABLE TO.
	 *
	 * This writes a NEW file and renames it over the old one, so the
	 * result carries the identity of whoever is running -- root:root --
	 * and not the ownership the file had. A replacement that silently
	 * narrows access is a replacement that breaks something, and it broke
	 * the panel:
	 *
	 *	panel-api: fatal: open /etc/panel/panel.conf: permission denied
	 *
	 * panel.conf is installed root:_panel 0640 so panel-api, which runs as
	 * _panel, can read it. `ifaces detect --apply` rewrote it through here
	 * as root, the group became root, and the panel could no longer read
	 * its own configuration. Every process kept running except the one
	 * that serves the web interface -- so the machine looked healthy and
	 * answered nothing.
	 *
	 * The existing owner and mode win over the ones passed in. A caller
	 * asking for 0640 is stating a default for a file that does not exist
	 * yet, not an instruction to change one that does.
	 */
	keepUID, keepGID := -1, -1
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			keepUID, keepGID = int(st.Uid), int(st.Gid)
		}
	}

	/* A dotfile (1.106.0): in a directory a daemon reads whole -- dnsmasq's
	 * /etc/dnsmasq.d -- "panel.conf.tmp" left by a crash is read as
	 * configuration, and dnsmasq refuses the repeated settings at boot.
	 * dnsmasq, like most, skips names starting with a dot. */
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(body); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	/* Before the rename, so the file is never briefly readable by the
	 * wrong people under its final name. Chown needs the descriptor's
	 * file, and a failure here is fatal rather than ignored: carrying on
	 * would install exactly the silent narrowing this exists to prevent. */
	if keepUID >= 0 {
		if err := os.Chown(tmp, keepUID, keepGID); err != nil {
			f.Close()
			os.Remove(tmp)
			return fmt.Errorf("keeping the ownership of %s: %w", path, err)
		}
	}
	if err := os.Chmod(tmp, mode); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("keeping the mode of %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return SyncDir(filepath.Dir(path))
}

/* SyncDir forces a directory entry to disk.
 *
 * Needed after any rename that creates or replaces a name. Opening a
 * directory read-only and syncing it is the portable way; the error is
 * returned rather than ignored, because a directory that will not sync is
 * a disk in trouble and the caller should hear about it while it still has
 * somewhere to say so.
 */
func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
