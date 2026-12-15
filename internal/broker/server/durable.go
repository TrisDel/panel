package server

import (
	"os"
	"panel/internal/durable"
)

/* Surviving a power cut.
 *
 * A machine in a cupboard loses power, and what matters afterwards is whether
 * the disk is in a state fsck(8) can preen without asking. Soft updates keep
 * the filesystem's own structures ordered for that; what they do not do is
 * decide when this program's data reaches the platter.
 *
 * Two things are easy to get wrong here and both were:
 *
 * rename(2) is atomic but not durable. It replaces the name immediately as far
 * as any process is concerned, and the directory entry may still be in memory
 * when the power goes. The file's contents can be safely on disk and the name
 * still point at the old one -- or at nothing.
 *
 * And a file written without being synced can exist, have the right name, and
 * contain nothing. That is worse than a file that is obviously missing: a
 * truncated JSON model or an empty rollback snapshot reads as corruption rather
 * than as absence, and the panel would be unable to undo a change it had just
 * made.
 *
 * So: contents synced before the rename, directory synced after it. The cost is
 * a few milliseconds on operations that already run pfctl or restart a daemon.
 */

// writeFileSync writes a file and forces its contents to disk before returning.
//
// The caller still has to sync the directory if the name is new; syncDir does
// that, and installFile does both.
func writeFileSync(path string, body []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(body); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// syncDir forces a directory's entries out, which is what makes a new or
// renamed name survive a power cut rather than merely exist in memory.
//
// A failure here is reported rather than ignored: on a filesystem that cannot
// do it the caller should know the promise was not kept.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		d.Close()
		return err
	}
	return d.Close()
}

// installFile writes body to a temporary name beside path, syncs it, renames it
// into place and syncs the directory.
//
// The whole sequence, because doing three of the four steps leaves exactly the
// hole this is meant to close.
func installFile(path string, body []byte, mode os.FileMode) error {
	/* ONE IMPLEMENTATION, in internal/durable.
	 *
	 * This was a second copy of the same idea and it had the same fault:
	 * writing a new file and renaming it over the old one takes the
	 * identity of whoever is running, so a replacement can silently narrow
	 * who may read the result. That locked panel-api out of panel.conf on
	 * a real appliance -- root:_panel became root:root and the one process
	 * serving the web interface could no longer start.
	 *
	 * That was fixed in internal/durable. Fixing it there and leaving this
	 * copy alone is the mistake this file has recorded several times, so
	 * this delegates instead of repeating the logic.
	 */
	return durable.WriteFile(path, body, mode)
}
