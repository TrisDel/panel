package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/installer"
	"panel/internal/upgrade"
)

// UpgradeConfig configures the upgrade verbs.
type UpgradeConfig struct {
	SbinDir  string
	ShareDir string
	WorkDir  string
	Version  string
	/* SpoolOwner is the account that writes uploads into the spool.
	 *
	 * panel-api, which is unprivileged. Everything else under WorkDir is
	 * root's -- the staged release, the previous version, the marker --
	 * but the spool is the one place a less privileged tier has to be
	 * able to write, because it is where the upload lands before the
	 * broker looks at it.
	 *
	 * Empty leaves the ownership alone, which is right for a broker
	 * started by hand with no web tier attached.
	 */
	SpoolOwner string
	/* ServiceCmd restarts the panel: `systemctl restart panel`, or
	 * panel.conf's panel_service_cmd; a test points it at something
	 * harmless.
	 *
	 * Empty means the panel cannot restart itself and the page says so
	 * rather than offering a button that does nothing.
	 */
	ServiceCmd []string
	/* Ops does the jobs that write (1.104.0): the installer under the
	 * master; nil does them in this process, for a broker started by hand
	 * and the tests. */
	Ops     installer.Ops
	Logger  *log.Logger
	Auditor *Auditor
}

/* RegisterUpgradeVerbs installs the verbs that replace the panel with a
 * newer one.
 *
 * # NO VERB TAKES A PATH
 *
 * The upload arrives as 46MB of tarball, which cannot sensibly travel
 * through a JSON verb protocol. So panel-api writes it to a spool file
 * and calls `panel.upgrade.stage`, which reads a **fixed** location.
 *
 * That the verb takes no path is the point rather than a simplification.
 * A verb accepting one would be "stage any file on this machine as a
 * release" wearing a modest name -- and panel-api, which would be calling
 * it, is the tier most exposed to the network.
 *
 * # WHY THESE ARE PRIVILEGED AT ALL
 *
 * Staging is not: it unpacks into a working directory. Applying writes
 * /usr/local/sbin and the served tree, which is root's. They are in one
 * place because they are one operation from a person's point of view, and
 * splitting them across tiers would put half the reasoning in each.
 */
func RegisterUpgradeVerbs(reg *Registry, cfg UpgradeConfig) error {
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	if cfg.WorkDir == "" {
		cfg.WorkDir = "/var/db/panel/upgrade"
	}
	uc := upgrade.Config{
		SbinDir:  cfg.SbinDir,
		ShareDir: cfg.ShareDir,
		WorkDir:  cfg.WorkDir,
		Version:  cfg.Version,
	}

	/* The paths these verbs touch, declared so the sandbox allows them.
	 *
	 * NONE OF THEM DECLARED ANYTHING. The sandbox is built from the union
	 * of every verb's Needs, so upgrading ran with no access to the three
	 * directories it exists to work on. Staging appeared to succeed --
	 * creating a file under a directory the process itself made is a
	 * different check from opening one -- and the copy into place then
	 * failed with
	 *
	 *   open /var/db/panel/upgrade/staged/.../panel-mod-sys-linux:
	 *   permission denied
	 *
	 * on a broker running as root, which is the shape of a landlock
	 * refusal rather than a file mode.
	 *
	 * READ ONLY SINCE 1.104.0. Staging, installing, confirming and going
	 * back are the installer's (panel-installd, internal/installer), which
	 * is not confined: a broker that could write sbin, the served tree or
	 * the staged release would be a confined process able to replace the
	 * programs root runs next. What is left here reads -- the state, and
	 * `panelctl -version` run for the installed version (x on sbin).
	 */
	needs := []UnveilPath{
		{Path: cfg.WorkDir, Perms: "r"},
		{Path: cfg.SbinDir, Perms: "rx"},
		/* The saved previous version's panelctl is run for its version
		 * (review, 1.104.0): "r" alone refused it, and the page lost the
		 * version a rollback would go back to. */
		{Path: filepath.Dir(filepath.Dir(uc.PreviousPanelctl())), Perms: "rx"},
	}
	if cfg.ShareDir != "" {
		needs = append(needs, UnveilPath{Path: cfg.ShareDir, Perms: "r"})
	}

	/* The one fixed place an upload may come from.
	 *
	 * panel-api writes here and nothing else does. Named once so the
	 * api and the broker cannot drift about where it is -- the shape of
	 * fault this tree has hit five times.
	 */
	spool := installer.UpgradeSpool(cfg.WorkDir)
	ops := cfg.Ops
	if ops == nil {
		spoolUID := SpoolUID(cfg.SpoolOwner)
		if cfg.SpoolOwner != "" && spoolUID < 0 {
			cfg.Logger.Printf("WARNING: upgrade: no account %q; uploads are not checked for their owner", cfg.SpoolOwner)
		}
		ops = installer.NewLocal(installer.Config{
			Upgrade: uc, Version: cfg.Version, UploadUID: spoolUID, Logger: cfg.Logger,
		})
	}

	/* The spool directory is created by the MASTER, not here.
	 *
	 * panel-api writes the upload into it and the broker reads it, so it
	 * has to belong to the api's account -- and the first version of this
	 * chowned it from the broker, which `pledge_guard_test` refused.
	 * Rightly: the broker must not change file ownership, and a rule that
	 * exists to keep a privileged process narrow should not be widened to
	 * save a line.
	 *
	 * The master already creates owned directories -- it does so for
	 * every module socket -- so it is the process that legitimately holds
	 * CAP_CHOWN and the place this belongs.
	 *
	 * Created here too, unowned, so a broker started by hand still works;
	 * the master's version wins because it runs first.
	 */
	if err := os.MkdirAll(filepath.Dir(spool), 0o750); err != nil {
		return err
	}

	reg.Add(&Verb{
		Name:    "core.upgrade.stage",
		Needs:   needs,
		Module:  "core",
		Summary: "Unpack and check an uploaded release, without installing it.",
		Mutates: false,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return upgradeJob(ctx, ops, "stage", req)
		},
	})

	reg.Add(&Verb{
		Name:    "core.upgrade.apply",
		Needs:   needs,
		Module:  "core",
		Summary: "Install the staged release, keeping the current one to go back to.",
		Mutates: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return upgradeJob(ctx, ops, "apply", req)
		},
	})

	memo := &stateMemo{}
	reg.Add(&Verb{
		Name:       "core.upgrade.state",
		Needs:      needs,
		Module:     "core",
		Summary:    "What version is running, and whether an upgrade is waiting.",
		Mutates:    false,
		HighVolume: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			st, err := upgrade.ReadState(uc)
			if err != nil {
				return map[string]any{"unavailable": err.Error()}, nil
			}
			out := map[string]any{"version": cfg.Version, "pending": st}

			/* What is on disk, which is not always what is running.
			 *
			 * cfg.Version is this process's build version. After an
			 * upgrade that has not been restarted the two differ, and
			 * that difference is exactly the reason a restart is owed --
			 * so it is reported rather than left to be inferred.
			 */
			/* Remembered, not recomputed, while nothing they depend on
			 * has changed (1.92.4). The band at the top of every page asks
			 * for this every five seconds; on the operator's Pi it took
			 * 1.4s -- two binaries run for their versions -- and 6.6s with
			 * a release staged, which was re-inspected and compared file by
			 * file with what is installed. See stateMemo. */
			if v, err := memo.version(filepath.Join(cfg.SbinDir, "panelctl"), func() (string, error) {
				return installedVersion(cfg.SbinDir)
			}); err == nil {
				out["installed"] = v
			}
			/* What a rollback would go back to, whether or not an upgrade
			 * is pending.
			 *
			 * The page could only offer "go back" while a confirmation was
			 * counting down, because that is the only time it knew a saved
			 * version existed. But the saved copy outlives the window --
			 * Apply writes it and nothing removes it -- so the machine has
			 * been able to roll back all along and had no way to say so.
			 * A version that has been running for a week is exactly when
			 * somebody wants this. */
			if v, _ := memo.version(uc.PreviousPanelctl(), func() (string, error) {
				return upgrade.PreviousVersion(uc), nil
			}); v != "" {
				out["previous"] = v
			}
			// A staged but not yet applied release, so a reloaded page
			// finds what it left.
			if staged := memo.staged(uc, func() map[string]any {
				rel, err := upgrade.Staged(uc)
				if err != nil {
					return nil
				}
				plan, err := upgrade.PlanFor(uc, rel)
				if err != nil {
					return nil
				}
				return map[string]any{"version": rel.Version, "files": rel.Files, "plan": plan}
			}); staged != nil {
				out["staged"] = staged
			}
			return out, nil
		},
	})

	/* Restart the panel, from inside the panel.
	 *
	 * The missing piece. Without it an upgrade told somebody to open a
	 * terminal and restart the service -- on an appliance, which is the one
	 * kind of machine whose owner will not do that.
	 *
	 * # HOW A PROCESS RESTARTS THE THING SUPERVISING IT
	 *
	 * The broker cannot run `systemctl restart panel` and wait: the
	 * restart kills the broker, so the call never returns and the caller
	 * sees a dropped connection rather than a success.
	 *
	 * So it is detached and delayed. `setsid` puts the command in its own
	 * session, which survives its parent dying, and a short sleep lets
	 * this verb answer first. The page then knows the restart is coming
	 * and can say so, rather than having the connection vanish under it.
	 */
	reg.Add(&Verb{
		Name:    "core.upgrade.restart",
		Needs:   needs,
		Module:  "core",
		Summary: "Restart the panel so a newly installed version runs.",
		Mutates: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			svc := cfg.ServiceCmd
			if len(svc) == 0 {
				return map[string]any{"ok": false,
					"problem": "this panel was not told how to restart itself"}, nil
			}
			/* Quoted, because it goes through sh -- and although it comes
			 * from configuration rather than a request, anything reaching
			 * a shell is checked where it is used. */
			quoted := make([]string, 0, len(svc))
			for _, a := range svc {
				quoted = append(quoted, shQuote(a))
			}
			line := "sleep 1; exec " + strings.Join(quoted, " ")

			c := exec.Command("setsid", "sh", "-c", line)
			/* Detached from this process's own descriptors too: a child
			 * holding the broker's stderr open would keep the pipe alive
			 * after the broker exits, and the supervisor waits on it. */
			c.Stdin, c.Stdout, c.Stderr = nil, nil, nil
			if err := c.Start(); err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			/* Not waited on. It outlives this process by design, and
			 * Wait would block until the restart it is performing has
			 * killed the thing doing the waiting. */
			go func() { _ = c.Process.Release() }()

			cfg.Logger.Printf("restarting the panel at %s's request", req.Actor.User)
			return map[string]any{"ok": true, "in_seconds": 1}, nil
		},
	})

	reg.Add(&Verb{
		Name:    "core.upgrade.discard",
		Needs:   needs,
		Module:  "core",
		Summary: "Throw away an uploaded release without installing it.",
		Mutates: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return upgradeJob(ctx, ops, "discard", req)
		},
	})

	reg.Add(&Verb{
		Name:    "core.upgrade.confirm",
		Needs:   needs,
		Module:  "core",
		Summary: "Keep an upgrade, so nothing undoes it.",
		Mutates: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return upgradeJob(ctx, ops, "confirm", req)
		},
	})

	reg.Add(&Verb{
		Name:    "core.upgrade.rollback",
		Needs:   needs,
		Module:  "core",
		Summary: "Go back to the previous version, at any time.",
		Mutates: true,
		Detail: func(args json.RawMessage) string {
			return "rolled back to the previously installed version"
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return upgradeJob(ctx, ops, "rollback", req)
		},
	})

	reg.Add(&Verb{
		Name:    "core.upgrade.revert",
		Needs:   needs,
		Module:  "core",
		Summary: "Put the previous version back.",
		Mutates: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return upgradeJob(ctx, ops, "revert", req)
		},
	})

	return nil
}

/* upgradeJob hands an upgrade job to the installer and answers with what
 * it said -- ok and problem, as the page reads them. */
func upgradeJob(_ context.Context, ops installer.Ops, op string, req proto.Request) (any, error) {
	/* Longer than a verb's usual time: applying copies the release, and
	 * the installer does it whether or not anybody is still waiting. */
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	res, err := ops.Upgrade(ctx, op, req.Actor.User, req.Args)
	if err != nil {
		return map[string]any{"ok": false, "problem": err.Error()}, nil
	}
	return res, nil
}

/* installedVersion asks a binary on disk what version it is.
 *
 * By running it rather than by reading a file that claims to know: a
 * version recorded beside the binaries is a second thing to keep in step,
 * and this tree has learnt what happens to those.
 */
func installedVersion(sbinDir string) (string, error) {
	out, err := exec.Command(filepath.Join(sbinDir, "panelctl"), "-version").Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

/* stateMemo remembers the costly parts of core.upgrade.state -- running a
 * binary for its version, inspecting a staged release and planning it --
 * against a fingerprint of what they read (1.92.4).
 *
 * The fingerprint is stat, not content: size, modification time and inode
 * of each file involved. Staging and applying write new files (new
 * inodes, new times), so anything they change changes the key. It costs a
 * stat per file, against running two binaries and hashing tens of
 * megabytes on every poll.
 */
type stateMemo struct {
	mu        sync.Mutex
	versions  map[string]memoVersion
	stagedKey string
	stagedOut map[string]any
}

type memoVersion struct {
	key string
	v   string
}

// statKey is one file's fingerprint, or "" when it is not there.
func statKey(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	var ino uint64
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		ino = st.Ino
	}
	return fmt.Sprintf("%d/%d/%d", fi.Size(), fi.ModTime().UnixNano(), ino)
}

// version runs compute only when the binary at path has changed.
func (m *stateMemo) version(path string, compute func() (string, error)) (string, error) {
	key := statKey(path)
	if key == "" {
		return compute() // not there: cheap to find out, nothing to keep
	}
	m.mu.Lock()
	if e, ok := m.versions[path]; ok && e.key == key {
		m.mu.Unlock()
		return e.v, nil
	}
	m.mu.Unlock()
	v, err := compute()
	if err != nil {
		return v, err
	}
	m.mu.Lock()
	if m.versions == nil {
		m.versions = map[string]memoVersion{}
	}
	m.versions[path] = memoVersion{key, v}
	m.mu.Unlock()
	return v, nil
}

// staged recomputes only when the staged release, or anything installed
// that it is compared with, has changed.
func (m *stateMemo) staged(uc upgrade.Config, compute func() map[string]any) map[string]any {
	key := treeKey(uc.StagePath()) + "|" + treeKey(uc.SbinDir) + "|" + treeKey(uc.ShareDir)
	m.mu.Lock()
	if m.stagedKey != "" && key == m.stagedKey {
		out := m.stagedOut
		m.mu.Unlock()
		return out
	}
	m.mu.Unlock()
	out := compute()
	m.mu.Lock()
	m.stagedKey, m.stagedOut = key, out
	m.mu.Unlock()
	return out
}

// treeKey fingerprints every file under dir; "" when dir is not there.
func treeKey(dir string) string {
	if dir == "" {
		return ""
	}
	var b strings.Builder
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			b.WriteString(p)
			b.WriteByte('=')
			b.WriteString(statKey(p))
			b.WriteByte(';')
		}
		return nil
	})
	return b.String()
}
