package installer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"panel/internal/apps"
	"panel/internal/durable"
)

/* Moving an app past its recipe (1.212.0; apps/newer.go).
 *
 * The daily look ("latest") asks the registry for the newest small step
 * past the version installed. The person moves to it ("selfupdate"):
 *
 *   1. its image is downloaded, the app still running;
 *   2. the app is stopped, and certify's checks run on that image here --
 *      nothing as root, no port the recipe does not name, it starts again
 *      after a stop -- the same checks a release's image passes on the
 *      operator's machines. One that fails: the app is started again as
 *      it was, the image removed, nothing changed;
 *   3. its own data is copied beside it, if there is room;
 *   4. its unit is written for the new image, the old one kept, and it is
 *      started.
 *
 * Then, for 14 days, "undo" puts the copy and the old image back, and
 * "keep" lets both go. The broker waits for the app to answer after the
 * move, and asks for the undo itself if it doesn't. */

// latestOf asks the registry for the newest small step past the version installed.
func (l *Local) latestOf(ctx context.Context, a apps.App) (string, error) {
	have, ours := l.unitOf(a)
	if !ours {
		return "", fmt.Errorf("%s is not installed", a.Name)
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	n, found, err := l.cfg.Apps.Registry.Latest(cctx, a.Image, have.Version, apps.DigestOf(have.Ref))
	if err != nil {
		return "", fmt.Errorf("asking for newer versions of %s: %w", a.Name, err)
	}
	b, _ := json.Marshal(map[string]any{"found": found, "newer": n, "from": have.Version})
	return string(b), nil
}

// dataSize is the app's own data, and the room beside it: what a copy needs.
func (l *Local) dataSize(a apps.App) (string, error) {
	have, ours := l.unitOf(a)
	if !ours {
		return "", fmt.Errorf("%s is not installed", a.Name)
	}
	data := a.DataDir(apps.UnitParams{DataRoot: l.cfg.Apps.DataRoot, Data: have.Data})
	_, bytes, err := treeSize(data)
	if err != nil {
		return "", fmt.Errorf("measuring %s's data: %w", a.Name, err)
	}
	free, _ := freeAt(filepath.Dir(data))
	b, _ := json.Marshal(map[string]any{"bytes": bytes, "free": free, "data": data})
	return string(b), nil
}

// roomFor is whether a copy of bytes fits in free, with a tenth and 64 MiB to spare.
func roomFor(bytes int64, free uint64) bool {
	return uint64(bytes+bytes/10+64<<20) <= free
}

func (l *Local) selfUpdate(ctx context.Context, a apps.App, version, digest string, progress func(string)) (string, error) {
	cfg := l.cfg.Apps
	have, ours := l.unitOf(a)
	if !ours {
		return "", fmt.Errorf("%s is not installed", a.Name)
	}
	if _, pending := apps.UndoOf(cfg.DataRoot, a.ID); pending {
		return "", fmt.Errorf("%s's last update can still be undone: keep it or undo it first", a.Name)
	}
	now := apps.Effective(a, have)
	if have.Ref != now.Ref() {
		return "", fmt.Errorf("%s has an update from panel waiting: update to %s first", a.Name, a.Version)
	}
	if !apps.SmallUpdate(have.Version, version) || digest == apps.DigestOf(have.Ref) {
		return "", fmt.Errorf("%s is not a small step on from %s %s", version, a.Name, have.Version)
	}
	next := a.At(version, a.Image+"@"+digest)
	shown := apps.ShownVersion(version)

	// 1. Its image, while it still runs.
	if _, err := l.run(ctx, cfg.Podman, "image", "exists", next.Ref()); err != nil {
		progress("Downloading " + a.Name + " " + shown)
		if out, err := l.pull(ctx, next.Ref(), progress); err != nil {
			return "", fmt.Errorf("downloading %s %s: %s", a.Name, shown, lastLineOf(out, err))
		}
	}
	dropNew := func() { l.run(context.WithoutCancel(ctx), cfg.Podman, "rmi", next.Ref()) }

	// 2. Stopped, and the new image checked here.
	_, activeErr := l.run(ctx, cfg.Systemctl, "is-active", "--quiet", a.Unit())
	wasOn := activeErr == nil
	startAgain := func() string {
		if !wasOn {
			return ""
		}
		if out, err := l.run(context.WithoutCancel(ctx), cfg.Systemctl, "start", a.Unit()); err != nil {
			return "; starting it again: " + firstLine(out, err)
		}
		return ""
	}
	if wasOn {
		progress("Stopping " + a.Name)
		if out, err := l.run(ctx, cfg.Systemctl, "stop", a.Unit()); err != nil {
			return "", fmt.Errorf("stopping %s: %s", a.Name, firstLine(out, err))
		}
	}
	progress("Checking " + a.Name + " " + shown + " on this machine")
	rep, err := cfg.Certify(ctx, next, progress)
	if err != nil || !rep.Passed {
		dropNew()
		why := ""
		if err != nil {
			why = err.Error()
		} else {
			var failed []string
			for _, c := range rep.Checks {
				if !c.OK {
					failed = append(failed, strings.TrimSpace(c.Name+" "+c.Detail))
				}
			}
			why = strings.Join(failed, "; ")
		}
		return "", fmt.Errorf("%s %s didn't pass panel's checks on this machine (%s), so nothing was changed%s",
			a.Name, shown, why, startAgain())
	}

	// 3. A copy of its data, beside it, if there is room.
	data := now.DataDir(apps.UnitParams{DataRoot: cfg.DataRoot, Data: have.Data})
	_, bytes, err := treeSize(data)
	if err != nil {
		dropNew()
		return "", fmt.Errorf("measuring %s's data: %v; nothing was changed%s", a.Name, err, startAgain())
	}
	if free, ok := freeAt(filepath.Dir(data)); ok && !roomFor(bytes, free) {
		dropNew()
		return "", fmt.Errorf("a copy of %s's data needs %s and there is %s free beside it, so nothing was changed%s",
			a.Name, human(bytes), human(int64(free)), startAgain())
	}
	copyAt := data + ".before-" + apps.ShownVersion(have.Version)
	os.RemoveAll(copyAt) // a copy left by an update that stopped halfway
	progress("Copying " + a.Name + "'s data (" + human(bytes) + ")")
	if _, _, err := copyTree(ctx, data, copyAt, true, func(files, b int64) {
		progress(fmt.Sprintf("Copied %d files, %s of %s", files, human(b), human(bytes)))
	}); err != nil {
		os.RemoveAll(copyAt)
		dropNew()
		return "", fmt.Errorf("copying %s's data: %v; nothing was changed%s", a.Name, err, startAgain())
	}
	at := cfg.Now().UTC()
	u := apps.Undo{App: a.ID, FromVersion: have.Version, FromRef: have.Ref, ToVersion: version, ToRef: next.Ref(),
		Data: data, Copy: copyAt, Bytes: bytes, At: at, Until: at.Add(apps.UndoDays * 24 * time.Hour), WasOn: wasOn}
	if err := l.putUndo(u); err != nil {
		os.RemoveAll(copyAt)
		dropNew()
		return "", fmt.Errorf("noting the way back: %v; nothing was changed%s", err, startAgain())
	}

	// 4. Moved, the old image kept, and started.
	folders := a.DefaultFolders()
	for k, v := range have.Folders {
		folders[k] = v
	}
	progress("Moving " + a.Name + " to " + shown)
	if _, err := l.setupApp(ctx, next, folders, have.Data, progress, true); err != nil {
		_, uerr := l.undoUpdate(context.WithoutCancel(ctx), a, progress)
		return "", fmt.Errorf("moving %s to %s: %v; %s", a.Name, shown, err, putBack(a, have.Version, uerr))
	}
	if wasOn {
		progress("Starting " + a.Name + " " + shown)
		if out, err := l.run(ctx, cfg.Systemctl, "start", a.Unit()); err != nil {
			_, uerr := l.undoUpdate(context.WithoutCancel(ctx), a, progress)
			return "", fmt.Errorf("%s %s didn't start: %s; %s", a.Name, shown, firstLine(out, err), putBack(a, have.Version, uerr))
		}
	}
	return fmt.Sprintf("moved %s to %s; %s %s and a copy of its data (%s) are kept until %s",
		a.Name, shown, a.Name, apps.ShownVersion(have.Version), human(bytes), u.Until.Local().Format("2 Jan 2006")), nil
}

func putBack(a apps.App, version string, err error) string {
	if err != nil {
		return "putting " + a.Name + " " + apps.ShownVersion(version) + " back failed too: " + err.Error()
	}
	return a.Name + " " + apps.ShownVersion(version) + " was put back, with its data"
}

/* undoUpdate puts back what the app ran before the update, and its data
 * as it was then: the data it has now is set aside while that is done,
 * and removed after. */
func (l *Local) undoUpdate(ctx context.Context, a apps.App, progress func(string)) (string, error) {
	cfg := l.cfg.Apps
	u, ok := apps.UndoOf(cfg.DataRoot, a.ID)
	if !ok {
		return "", fmt.Errorf("%s has no update to undo", a.Name)
	}
	have, ours := l.unitOf(a)
	if !ours {
		return "", fmt.Errorf("%s is not installed", a.Name)
	}
	if _, err := os.Stat(u.Copy); err != nil {
		return "", fmt.Errorf("the copy of %s's data isn't there any more (%s)", a.Name, u.Copy)
	}
	progress("Stopping " + a.Name)
	if out, err := l.run(ctx, cfg.Systemctl, "stop", a.Unit()); err != nil {
		return "", fmt.Errorf("stopping %s: %s", a.Name, firstLine(out, err))
	}
	aside := u.Data + ".undone"
	os.RemoveAll(aside)
	progress("Putting " + a.Name + "'s data back as it was")
	if err := os.Rename(u.Data, aside); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("setting %s's data aside: %w", a.Name, err)
	}
	if err := os.Rename(u.Copy, u.Data); err != nil {
		os.Rename(aside, u.Data)
		return "", fmt.Errorf("putting the copy of %s's data back: %w", a.Name, err)
	}
	prev := a.At(u.FromVersion, u.FromRef)
	folders := a.DefaultFolders()
	for k, v := range have.Folders {
		folders[k] = v
	}
	progress("Moving " + a.Name + " back to " + apps.ShownVersion(u.FromVersion))
	// The image it was updated to goes: setupApp removes the one it moves from.
	if _, err := l.setupApp(ctx, prev, folders, have.Data, progress, false); err != nil {
		return "", fmt.Errorf("moving %s back: %w", a.Name, err)
	}
	if u.WasOn {
		if out, err := l.run(ctx, cfg.Systemctl, "start", a.Unit()); err != nil {
			return "", fmt.Errorf("%s %s is back, but didn't start: %s", a.Name, apps.ShownVersion(u.FromVersion), firstLine(out, err))
		}
	}
	os.RemoveAll(aside)
	if err := l.dropUndo(a.ID); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s is back at %s, with its data as it was on %s", a.Name, apps.ShownVersion(u.FromVersion),
		u.At.Local().Format("2 Jan 2006")), nil
}

// keepUpdate lets the way back go: the copy of the data, and the old image.
func (l *Local) keepUpdate(ctx context.Context, a apps.App, progress func(string)) (string, error) {
	cfg := l.cfg.Apps
	u, ok := apps.UndoOf(cfg.DataRoot, a.ID)
	if !ok {
		return "", fmt.Errorf("%s has no update to keep", a.Name)
	}
	progress("Removing the copy of " + a.Name + "'s data")
	if err := os.RemoveAll(u.Copy); err != nil {
		return "", fmt.Errorf("removing %s: %w", u.Copy, err)
	}
	if have, ours := l.unitOf(a); !ours || have.Ref != u.FromRef {
		l.run(ctx, cfg.Podman, "rmi", u.FromRef)
	}
	if err := l.dropUndo(a.ID); err != nil {
		return "", err
	}
	return fmt.Sprintf("kept %s %s; the copy of its data (%s) and %s %s are removed", a.Name,
		apps.ShownVersion(u.ToVersion), human(u.Bytes), a.Name, apps.ShownVersion(u.FromVersion)), nil
}

func (l *Local) putUndo(u apps.Undo) error {
	list := apps.Undos(l.cfg.Apps.DataRoot)
	out := []apps.Undo{u}
	for _, x := range list {
		if x.App != u.App {
			out = append(out, x)
		}
	}
	return l.writeUndos(out)
}

func (l *Local) dropUndo(id string) error {
	var out []apps.Undo
	for _, x := range apps.Undos(l.cfg.Apps.DataRoot) {
		if x.App != id {
			out = append(out, x)
		}
	}
	return l.writeUndos(out)
}

func (l *Local) writeUndos(list []apps.Undo) error {
	if list == nil {
		list = []apps.Undo{}
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return durable.WriteFile(apps.UndoFile(l.cfg.Apps.DataRoot), append(b, '\n'), 0o644)
}
