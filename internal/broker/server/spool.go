package server

import (
	"os"

	"panel/internal/installer"
)

/* openSpool opens an upload the web tier left in the spool; see
 * installer.OpenSpool, where it moved at 1.104.0 -- the installer reads
 * the uploads now, and the broker only looks whether one is there. */
func openSpool(path string, owner int) (*os.File, error) { return installer.OpenSpool(path, owner) }

// SpoolUID is the uid of the account that writes uploads, or -1.
func SpoolUID(name string) int { return installer.SpoolUID(name) }
