package apps

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

/* Undo copies (1.212.0): an app moved to a newer version than the panel
 * carries keeps, for 14 days, the image it ran before and a copy of its
 * own data from just before -- an app's data often can't go back once
 * its new version has opened it, so undoing puts both back. The
 * installer writes the list; the broker reads it for the page. Keep, Undo
 * or the 14 days ending lets each go. */

// UndoDays is how long an update can be undone.
const UndoDays = 14

// Undo is one app's way back.
type Undo struct {
	App         string    `json:"app"`
	FromVersion string    `json:"from_version"`
	FromRef     string    `json:"from_ref"`
	ToVersion   string    `json:"to_version"`
	ToRef       string    `json:"to_ref"`
	Data        string    `json:"data"` // its data, as it is now
	Copy        string    `json:"copy"` // the copy of it, from before
	Bytes       int64     `json:"bytes"`
	At          time.Time `json:"at"`
	Until       time.Time `json:"until"`
	// WasOn: it was running when it was updated, and is started again after an undo.
	WasOn bool `json:"was_on"`
}

// UndoFile is the list, beside the apps' data.
func UndoFile(dataRoot string) string { return filepath.Join(dataRoot, "undo.json") }

// Undos is the list; none when it can't be read.
func Undos(dataRoot string) []Undo {
	var out []Undo
	if b, err := os.ReadFile(UndoFile(dataRoot)); err == nil {
		json.Unmarshal(b, &out)
	}
	return out
}

// UndoOf is the app's way back, if it has one.
func UndoOf(dataRoot, id string) (Undo, bool) {
	for _, u := range Undos(dataRoot) {
		if u.App == id {
			return u, true
		}
	}
	return Undo{}, false
}
