/* Package modstate is which modules this device has switched on.
 *
 * The desired state, written by the broker and nobody else, read by the
 * broker (to gate verbs), by the master (to start and stop daemons) and --
 * through a broker verb, never the file -- by the web tier. It replaced
 * `modules_disabled` in panel.conf as the place this is decided (1.92.0);
 * panel.conf can still force a module off, and when it does it wins.
 *
 * # ABSENT MEANS ON
 *
 * A module the file does not mention is enabled, and so is every module on
 * a machine that has no file at all. That is what every machine was before
 * this existed, so an upgrade changes nothing about what runs, and the file
 * only ever records a departure from it. The profiles page (design/
 * appliances.md, step 3) is where a fresh install will start from the base
 * alone; until then, installing gives what it always gave.
 *
 * # BASE MODULES ARE NOT IN IT
 *
 * A manifest that says `"base": true` cannot be switched off, and Resolve
 * ignores whatever the file says about it -- a hand-edited file cannot turn
 * off the firewall. Only panel.conf can, and it could before.
 */
package modstate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Version of the file's shape. A file from a newer panel is refused rather
// than half-read: guessing at a field it does not know is how a module ends
// up running that somebody turned off.
const Version = 1

// Entry is one module's recorded choice.
type Entry struct {
	Enabled bool      `json:"enabled"`
	Changed time.Time `json:"changed,omitzero"`
	By      string    `json:"by,omitempty"`
}

// File is the whole state file.
type File struct {
	Version int              `json:"version"`
	Modules map[string]Entry `json:"modules"`
}

// Load reads the file. A missing file is an empty state -- everything on --
// and not an error.
func Load(path string) (File, error) {
	f := File{Version: Version, Modules: map[string]Entry{}}
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	var got File
	if err := json.Unmarshal(body, &got); err != nil {
		return f, fmt.Errorf("%s: %w", path, err)
	}
	if got.Version > Version {
		return f, fmt.Errorf("%s is version %d; this panel reads %d", path, got.Version, Version)
	}
	if got.Modules == nil {
		got.Modules = map[string]Entry{}
	}
	got.Version = Version
	for from, to := range Renamed {
		if e, ok := got.Modules[from]; ok {
			if _, has := got.Modules[to]; !has {
				got.Modules[to] = e
			}
		}
	}
	return got, nil
}

/* Renamed is modules that became another, old id to new: the choice made
 * for the old one is the new one's until the new one is switched itself
 * (1.109.0: Media became Apps, and a Pi with Media on keeps Jellyfin
 * running). Here, so the broker and the master read the same answer. */
var Renamed = map[string]string{"media": "apps"}

/* Disabled is panel.conf's modules_disabled with a renamed module's old
 * id meaning its new one too (review, 1.109.0): modules_disabled = media
 * still keeps Jellyfin off. */
func Disabled(ids []string) []string {
	out := append([]string{}, ids...)
	for _, id := range ids {
		if to, ok := Renamed[id]; ok {
			out = append(out, to)
		}
	}
	return out
}

// Save writes the file atomically: a temporary beside it, fsynced, renamed
// over. A torn write read by the master would be a module stopped or
// started on half a sentence.
func Save(path string, f File) error {
	f.Version = Version
	if f.Modules == nil {
		f.Modules = map[string]Entry{}
	}
	body, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(body, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	/* 0640: nothing in it is secret, but nothing below root needs to read
	 * it either -- the web tier asks the broker, which is the point. */
	if err := os.Chmod(tmp.Name(), 0o640); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Why says why a module is on or off, for the page and the log.
type Why string

const (
	WhyBase      Why = "base"       // part of the base system; always on
	WhyForcedOff Why = "forced_off" // modules_disabled in panel.conf
	WhyChosen    Why = "chosen"     // recorded in the state file
	WhyDefault   Why = "default"    // not mentioned anywhere: on, or off for default_off
)

/* Resolve is the one answer to "should this module be running".
 *
 * One function, used by the broker to gate and the master to start, so the
 * two cannot disagree: a daemon the master started for a module whose verbs
 * the broker refuses would be a page that loads and fails at every click.
 *
 * Order: panel.conf's force wins over everything, including base -- it
 * could turn anything off before this existed and still can. Then base is
 * on whatever the file says. Then the file. Then on -- or off, for a
 * module whose manifest says it starts off (1.107.0, `default_off`): one
 * added by an upgrade must not switch itself on.
 */
func Resolve(id string, base, forcedOff, defaultOff bool, f File) (bool, Why) {
	if forcedOff {
		return false, WhyForcedOff
	}
	if base {
		return true, WhyBase
	}
	if e, ok := f.Modules[id]; ok {
		return e.Enabled, WhyChosen
	}
	return !defaultOff, WhyDefault
}
