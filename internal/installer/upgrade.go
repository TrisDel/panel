package installer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"panel/internal/upgrade"
)

/* The panel's own upgrade jobs, moved from the broker's core.upgrade.*
 * verbs at 1.104.0. Each writes /usr/local/sbin, the served tree or the
 * staged release -- which is why they are here and not in the confined
 * broker. core.upgrade.state (reading) and core.upgrade.restart (asking
 * systemd) stay in the broker.
 *
 * Staging reads the upload from the fixed spool HERE: the broker never
 * writes the staged release this process later installs. */

// UpgradeSpool is where panel-api leaves an uploaded release.
func UpgradeSpool(workDir string) string {
	return filepath.Join(workDir, "spool", "incoming.tar.gz")
}

func orSomebody(by string) string {
	if by == "" {
		return "somebody unnamed"
	}
	return by
}

func notOK(problem string) map[string]any { return map[string]any{"ok": false, "problem": problem} }

// Upgrade runs one upgrade job.
func (l *Local) Upgrade(ctx context.Context, op, by string, args json.RawMessage) (map[string]any, error) {
	if !isUpgradeOp(op) {
		return nil, fmt.Errorf("%q is not an upgrade job", op)
	}
	/* Not queued behind a module's install (review, 1.104.0): that can run
	 * for most of an hour, and a queued Apply would run long after the
	 * page had been told it failed. Busy is said at once. */
	if !l.mu.TryLock() {
		return notOK("the installer is busy with another job, such as a module's packages; try again when it has finished"), nil
	}
	defer l.mu.Unlock()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	uc := l.cfg.Upgrade
	lg := l.cfg.Logger
	switch op {
	case "stage":
		spool := UpgradeSpool(uc.WorkDir)
		/* Not os.Open (review, 1.94.0): the spool is the web tier's, and
		 * what it leaves there may be a link or a pipe. */
		f, err := OpenSpool(spool, l.cfg.UploadUID)
		if os.IsNotExist(err) {
			return notOK("there is no uploaded release to look at"), nil
		}
		if err != nil {
			os.Remove(spool)
			return notOK(err.Error()), nil
		}
		defer f.Close()
		rel, err := upgrade.Stage(uc, f)
		// Removed either way: a half-staged upload is 46MB of nothing.
		os.Remove(spool)
		if err != nil {
			return notOK(err.Error()), nil
		}
		plan, err := upgrade.PlanFor(uc, rel)
		if err != nil {
			return notOK(err.Error()), nil
		}
		lg.Printf("staged release %s: %d files, %d would change", rel.Version, rel.Files, len(plan.Changed))
		return map[string]any{"ok": true, "version": rel.Version, "files": rel.Files,
			"from": l.cfg.Version, "plan": plan}, nil

	case "apply":
		var a struct {
			Version   string `json:"version"`
			WindowSec int    `json:"window_sec"`
		}
		if len(args) > 0 {
			if err := json.Unmarshal(args, &a); err != nil {
				return nil, fmt.Errorf("the upgrade's arguments could not be read")
			}
		}
		rel, err := upgrade.Staged(uc)
		if err != nil {
			return notOK("there is no staged release to install"), nil
		}
		/* The page says which version it is applying, and it is checked:
		 * a page left open across a second upload would otherwise install
		 * whatever happened to be staged last. */
		if a.Version != "" && a.Version != rel.Version {
			return notOK(fmt.Sprintf("the staged release is %s, not %s -- reload the page",
				rel.Version, a.Version)), nil
		}
		plan, err := upgrade.PlanFor(uc, rel)
		if err != nil {
			return notOK(err.Error()), nil
		}
		window := time.Duration(a.WindowSec) * time.Second
		if window <= 0 {
			window = 10 * time.Minute
		}
		st, err := upgrade.Apply(uc, rel, window)
		if err != nil {
			return notOK(err.Error()), nil
		}
		lg.Printf("installed release %s; to be kept within %s of its first start", st.Version, st.Window)
		return map[string]any{"ok": true, "state": st, "plan": plan}, nil

	case "discard":
		if err := upgrade.Discard(uc); err != nil {
			return notOK(err.Error()), nil
		}
		return map[string]any{"ok": true}, nil

	case "confirm":
		if err := upgrade.Confirm(uc); err != nil {
			return notOK(err.Error()), nil
		}
		lg.Printf("upgrade confirmed by %s", orSomebody(by))
		return map[string]any{"ok": true}, nil

	case "rollback":
		to, err := upgrade.RollBack(uc)
		if err != nil {
			return notOK(err.Error()), nil
		}
		lg.Printf("rolled back from %s to %s, by %s; a restart is needed for it to take effect",
			l.cfg.Version, to, orSomebody(by))
		return map[string]any{"ok": true, "version": to}, nil

	default: // revert
		if err := upgrade.Revert(uc); err != nil {
			return notOK(err.Error()), nil
		}
		lg.Printf("upgrade reverted by %s", orSomebody(by))
		return map[string]any{"ok": true}, nil
	}
}
