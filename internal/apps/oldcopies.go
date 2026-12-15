package apps

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

/* The old copies (1.115.0, design/appliances.md decision 98): when an
 * app's folder or its own data moves to a disk, what was copied stays
 * where it was until it is removed. The installer, which moved it, keeps
 * the list -- in DataRoot, which only it writes -- and removes only what
 * is on it; the broker reads it for the page. */

// OldCopy is one copy left behind by a move.
type OldCopy struct {
	App string `json:"app"`
	// Folder is the folder's id, or "" for the app's own data.
	Folder  string    `json:"folder,omitempty"`
	Path    string    `json:"path"`     // where the copy is
	MovedTo string    `json:"moved_to"` // where it went
	Files   int64     `json:"files"`
	Bytes   int64     `json:"bytes"`
	At      time.Time `json:"at"`
}

// OldCopiesFile is where the list is kept.
func OldCopiesFile(dataRoot string) string { return filepath.Join(dataRoot, "old-copies.json") }

// OldCopies reads the list; none when there is none.
func OldCopies(dataRoot string) []OldCopy {
	b, err := os.ReadFile(OldCopiesFile(dataRoot))
	if err != nil {
		return nil
	}
	var out []OldCopy
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return out
}
