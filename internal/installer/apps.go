package installer

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"panel/internal/apps"
	"panel/internal/certify"
	"panel/internal/durable"
	"panel/internal/nas"
)

/* An application in a container (1.108.0; package apps, design/appliances.md
 * decisions 60-66): its account, its directories, its image and its unit.
 *
 * The installer's, not the broker's: pulling writes /var/lib/containers,
 * the unit goes in /etc/systemd/system and the account in /etc/passwd --
 * all outside the confined broker's reach, on purpose (decision 58). What
 * is pulled and written comes from package apps; the caller names an
 * application and its folders, and each is checked there, and again here
 * once its symbolic links are followed. */

// AppRequest is one job for an application.
type AppRequest struct {
	Op  string `json:"op"` // setup, remove, move, drop
	App string `json:"app"`
	// Folders, for setup: folder id -> the person's path.
	Folders map[string]string `json:"folders,omitempty"`
	/* Keep, for setup: the folders the installed unit has, if there is
	 * one, read here under the installer's lock -- so an install that is
	 * retried does not put back a folder somebody changed meanwhile
	 * (review, 1.108.0). Folders then fills in any the unit lacks. */
	Keep  bool `json:"keep,omitempty"`
	Purge bool `json:"purge,omitempty"` // remove: its data and account too
	/* Move (1.115.0): Folder is the folder's id, or "" for the app's own
	 * data; To is where it goes. */
	Folder string `json:"folder,omitempty"`
	To     string `json:"to,omitempty"`
	// Drop (1.115.0): Path is the old copy to remove, one the list has.
	Path string `json:"path,omitempty"`
	/* Version and Digest, for selfupdate (1.212.0; appnewer.go): the newer
	 * image the person moves the app to, as the daily look found it. */
	Version string `json:"version,omitempty"`
	Digest  string `json:"digest,omitempty"`
}

// Check refuses a request the installer does not do.
func (r AppRequest) Check() error {
	if _, ok := apps.Get(r.App); !ok {
		return fmt.Errorf("there is no application called %q", r.App)
	}
	switch r.Op {
	case "setup":
		for _, p := range r.Folders {
			if err := apps.CheckLibrary(p); err != nil {
				return err
			}
		}
		return nil
	case "remove":
		return nil
	case "move":
		if r.Folder != "" {
			if a, _ := apps.Get(r.App); !a.HasFolder(r.Folder) {
				return fmt.Errorf("%s has no folder %q", r.App, r.Folder)
			}
		}
		/* Its own data goes to one of two places, which moveApp checks:
		 * home, under the data root (which CheckLibrary refuses, a test's
		 * too), or a disk's panel-apps/<id>. */
		if r.Folder == "" {
			if !filepath.IsAbs(r.To) || filepath.Clean(r.To) != r.To || filepath.Base(r.To) != r.App {
				return fmt.Errorf("%q is not where %s's data goes", r.To, r.App)
			}
			return nil
		}
		return apps.CheckLibrary(r.To)
	case "drop":
		// Any copy on the list, which dropOld reads: its own data's at home too (review).
		if !filepath.IsAbs(r.Path) || filepath.Clean(r.Path) != r.Path || r.Path == "/" {
			return fmt.Errorf("%q is not an old copy", r.Path)
		}
		return nil
	case "latest", "datasize", "undo", "keep":
		return nil
	case "selfupdate":
		if _, ok := apps.VersionNumbers(r.Version); !ok || !apps.ValidDigest(r.Digest) {
			return fmt.Errorf("%q at %q is not an image to move to", r.Version, r.Digest)
		}
		return nil
	}
	return fmt.Errorf("an application is not asked to %q here", r.Op)
}

// AppConfig is where applications go. Tool paths are replaced in tests.
type AppConfig struct {
	UnitDir   string // /etc/systemd/system
	DataRoot  string // apps.DataRoot
	Podman    string
	Systemctl string
	Useradd   string
	Userdel   string
	/* Account, when set, is an existing account every application runs as
	 * instead of one of its own made here: for tests, which must not add
	 * accounts to the machine they run on. */
	Account string
	// Passwd is /etc/passwd, read to tell the panel's account from another.
	Passwd string
	// Lookup finds an application; apps.Get unless a test adds its own.
	Lookup func(id string) (apps.App, bool)
	// DevRoot is where render nodes are looked for (1.126.0): /dev.
	DevRoot string
	/* The apps' AppArmor profile (1.192.1; apps/apparmor.go): /sys, where
	 * it is said whether AppArmor is on; the profile's file; the parser. */
	Sys            string
	AppArmorFile   string
	AppArmorParser string
	// SecretDir is where an app's first-start settings are kept, root's alone: apps.FirstEnvDir.
	SecretDir string
	/* For moving an app past its recipe (1.212.0; appnewer.go): the
	 * registry asked for newer images; certify's checks, run here before
	 * the move (certify.Run unless a test's); and the time, for the undo's
	 * 14 days. */
	Registry apps.Registry
	Certify  func(ctx context.Context, a apps.App, progress func(string)) (apps.Report, error)
	Now      func() time.Time
}

// defaultSys is /sys; the package's tests point it at nothing, so no test writes a machine's AppArmor.
var defaultSys = "/sys"

func (c *AppConfig) defaults() {
	def := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
	}
	def(&c.UnitDir, "/etc/systemd/system")
	def(&c.DataRoot, apps.DataRoot)
	def(&c.Podman, "podman")
	def(&c.Systemctl, "systemctl")
	def(&c.Useradd, "useradd")
	def(&c.Userdel, "userdel")
	def(&c.Passwd, "/etc/passwd")
	def(&c.DevRoot, "/dev")
	def(&c.Sys, defaultSys)
	def(&c.AppArmorFile, apps.AppArmorFile)
	def(&c.AppArmorParser, "apparmor_parser")
	def(&c.SecretDir, apps.FirstEnvDir)
	if c.Lookup == nil {
		c.Lookup = apps.Get
	}
	if c.Certify == nil {
		c.Certify = func(ctx context.Context, a apps.App, progress func(string)) (apps.Report, error) {
			return certify.Run(ctx, a, certify.Config{Logf: func(f string, v ...any) { progress(fmt.Sprintf(f, v...)) }})
		}
	}
	if c.Now == nil {
		c.Now = time.Now
	}
}

func (l *Local) run(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	gentle(cmd)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// App sets an application up, or removes it.
func (l *Local) App(ctx context.Context, r AppRequest, progress func(string)) (string, error) {
	if progress == nil {
		progress = func(string) {}
	}
	/* Asking a registry, and measuring its data (1.212.0): neither changes
	 * anything, so neither waits for -- or holds up -- a job. */
	switch r.Op {
	case "latest", "datasize":
		a, ok := l.cfg.Apps.Lookup(r.App)
		if !ok {
			return "", fmt.Errorf("there is no application called %q", r.App)
		}
		if r.Op == "latest" {
			return l.latestOf(ctx, a)
		}
		return l.dataSize(a)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch r.Op {
	case "setup", "remove", "move", "drop", "selfupdate", "undo", "keep":
	default:
		return "", fmt.Errorf("an application is not asked to %q here", r.Op)
	}
	a, ok := l.cfg.Apps.Lookup(r.App)
	if !ok {
		return "", fmt.Errorf("there is no application called %q", r.App)
	}
	switch r.Op {
	case "selfupdate":
		return l.selfUpdate(ctx, a, r.Version, r.Digest, progress)
	case "undo":
		return l.undoUpdate(ctx, a, progress)
	case "keep":
		return l.keepUpdate(ctx, a, progress)
	case "remove":
		return l.removeApp(ctx, a, r.Purge, progress)
	case "move":
		return l.moveApp(ctx, a, r.Folder, r.To, progress)
	case "drop":
		return l.dropOld(ctx, a, r.Path, progress)
	}
	folders := map[string]string{}
	for k, v := range a.DefaultFolders() {
		folders[k] = v
	}
	for k, v := range r.Folders {
		folders[k] = v
	}
	have, ours := l.unitOf(a)
	/* Removed without its data while that was on a disk, and set up
	 * again: where its data is, as the removal noted it (review, 1.115.0). */
	if !ours {
		have.Data = l.dataAt()[a.ID]
	}
	if r.Keep {
		for k, v := range have.Folders {
			if _, known := folders[k]; known {
				folders[k] = v
			}
		}
	}
	/* At the version it runs, when the person moved it past the recipe
	 * (1.212.0): a folder, or the panel's own fixes to how it runs, never
	 * take it back. */
	if ours {
		a = apps.Effective(a, have)
	}
	/* Its own data stays where its unit has it, whatever else is asked
	 * (1.115.0): only a move changes it, so an update or a new folder
	 * does not take it back to an old copy. */
	out, err := l.setupApp(ctx, a, folders, have.Data, progress, false)
	if err == nil && !ours {
		l.noteDataAt(a.ID, "")
	}
	return out, err
}

/* dataAt is where apps removed without their data keep it, when it is
 * not DataRoot/<id>: their units, which said it, are gone. */
func (l *Local) dataAt() map[string]string {
	out := map[string]string{}
	if b, err := os.ReadFile(filepath.Join(l.cfg.Apps.DataRoot, "data-at.json")); err == nil {
		json.Unmarshal(b, &out)
	}
	return out
}

func (l *Local) noteDataAt(id, path string) {
	m := l.dataAt()
	if path == "" {
		if _, ok := m[id]; !ok {
			return
		}
		delete(m, id)
	} else {
		m[id] = path
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	os.MkdirAll(l.cfg.Apps.DataRoot, 0o755)
	if err := durable.WriteFile(filepath.Join(l.cfg.Apps.DataRoot, "data-at.json"), append(b, '\n'), 0o644); err != nil {
		l.cfg.Logger.Printf("apps: where %s's data is could not be noted: %v", id, err)
	}
}

// unitOf is what the app's unit says, if the panel wrote one.
func (l *Local) unitOf(a apps.App) (apps.Installed, bool) {
	b, err := os.ReadFile(filepath.Join(l.cfg.Apps.UnitDir, a.Unit()))
	if err != nil {
		return apps.Installed{}, false
	}
	return apps.ReadUnit(string(b))
}

// account is the application's own system account, made if missing.
func (l *Local) account(ctx context.Context, a apps.App) (uid, gid int, made bool, err error) {
	name := a.User()
	if l.cfg.Apps.Account != "" {
		name = l.cfg.Apps.Account
	}
	u, err := user.Lookup(name)
	if err != nil {
		var unknown user.UnknownUserError
		if !errors.As(err, &unknown) || l.cfg.Apps.Account != "" {
			return 0, 0, false, fmt.Errorf("looking up %s: %w", name, err)
		}
		/* A system account with a group of its own, no home and no
		 * shell: it only ever runs the application. */
		if out, err := l.run(ctx, l.cfg.Apps.Useradd, "--system", "--user-group",
			"--home-dir", "/nonexistent", "--no-create-home", "--shell", "/usr/sbin/nologin",
			"--comment", accountComment(a), "--", name); err != nil {
			return 0, 0, false, fmt.Errorf("making the account %s: %s", name, firstLine(out, err))
		}
		if u, err = user.Lookup(name); err != nil {
			return 0, 0, false, fmt.Errorf("the account %s was made and cannot be found: %w", name, err)
		}
		made = true
	}
	uid, _ = strconv.Atoi(u.Uid)
	gid, _ = strconv.Atoi(u.Gid)
	if uid == 0 || gid == 0 {
		return 0, 0, false, fmt.Errorf("%s is root; the application does not run as root", name)
	}
	/* One found, not made: only if it is the panel's -- a system account
	 * the panel describes as its own (review): a person's account of that
	 * name is not taken over, and not deleted by a purge. */
	if !made && l.cfg.Apps.Account == "" && !l.ownAccount(a) {
		return 0, 0, false, fmt.Errorf("an account named %s is already there and the panel did not make it; "+
			"nothing was changed", name)
	}
	return uid, gid, made, nil
}

// accountComment is how the panel describes an account it made.
func accountComment(a apps.App) string { return a.Name + ", for the panel" }

/* ownAccount says the application's account is one the panel made: its
 * description is the panel's, and it has no shell. From /etc/passwd, as
 * getent would read it for a local account. */
func (l *Local) ownAccount(a apps.App) bool {
	b, err := os.ReadFile(l.cfg.Apps.Passwd)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(line, ":")
		if len(f) == 7 && f[0] == a.User() {
			return f[4] == accountComment(a) && strings.HasSuffix(f[6], "nologin")
		}
	}
	return false
}

/* resolve follows the symbolic links in a folder that may not exist yet:
 * the part that does is resolved, and the rest is appended. A library of
 * /srv/media where /srv is a link to /etc is /etc. */
func resolve(p string) (string, error) {
	rest := ""
	cur := p
	for {
		real, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return filepath.Join(real, rest), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p, nil
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

func firstLine(out string, err error) string {
	out = strings.TrimSpace(out)
	if out == "" {
		return err.Error()
	}
	if i := strings.IndexByte(out, '\n'); i >= 0 {
		return out[:i]
	}
	return out
}

/* setupApp installs or re-installs an application: account, directories,
 * image, unit. Asked again with another folder, or by a panel that moved
 * the application to a new release, it rewrites the unit and restarts a
 * running one. Nothing is started that was not running: switching the
 * module on is what starts it. */
func (l *Local) setupApp(ctx context.Context, a apps.App, folders map[string]string, dataAt string,
	progress func(string), keepPrevious bool) (string, error) {
	cfg := l.cfg.Apps
	if err := a.CheckFolders(folders); err != nil {
		return "", err
	}
	/* Where it writes, on a disk that keeps Linux's owners and
	 * permissions (decision 99): exFAT and NTFS are read, not written. */
	if dataAt != "" {
		if err := apps.CheckLibrary(dataAt); err != nil {
			return "", fmt.Errorf("its data: %w", err)
		}
		if r, err := resolve(dataAt); err != nil || r != dataAt {
			return "", fmt.Errorf("its data, %s, leads somewhere else; nothing was changed", dataAt)
		}
		if err := l.writableAt(dataAt); err != nil {
			return "", err
		}
	}
	for _, f := range a.Folders {
		if f.Write {
			if err := l.writableAt(folders[f.ID]); err != nil {
				return "", err
			}
		}
	}
	/* Each folder as it resolves (review, 1.108.0): podman follows links
	 * again at every start, and a link swapped in later would otherwise
	 * mount wherever it pointed. */
	real := map[string]string{}
	for id, p := range folders {
		r, err := resolve(p)
		if err != nil {
			return "", fmt.Errorf("the folder %s: %w", p, err)
		}
		if r != p {
			if err := apps.CheckLibrary(r); err != nil {
				return "", fmt.Errorf("%s leads to %s: %w", p, r, err)
			}
		}
		real[id] = r
	}

	progress("Making the account " + a.User())
	uid, gid, made, err := l.account(ctx, a)
	if err != nil {
		return "", err
	}
	var said []string
	if made {
		said = append(said, "made the account "+a.User())
	}

	/* Its own directories, its account's alone. The root above them is
	 * root's and readable, so the account can reach them. */
	if err := os.MkdirAll(cfg.DataRoot, 0o755); err != nil {
		return "", err
	}
	/* Its data directory is root's, open to its group; the directories
	 * in it are the account's (review: the one above need not be). */
	data := a.DataDir(apps.UnitParams{DataRoot: cfg.DataRoot, Data: dataAt})
	if err := os.MkdirAll(filepath.Dir(data), 0o755); err != nil {
		return "", err
	}
	names := []string{""}
	for _, d := range a.Dirs {
		names = append(names, d.Name)
	}
	for _, d := range names {
		p := filepath.Join(data, d)
		if err := os.MkdirAll(p, 0o750); err != nil {
			return "", err
		}
		owner := uid
		if d == "" {
			owner = 0
		}
		if err := os.Lchown(p, owner, gid); err != nil {
			return "", err
		}
		if err := os.Chmod(p, 0o750); err != nil {
			return "", err
		}
	}
	/* Files it starts with (1.128.1: Plex's settings), before its first
	 * start; one there already is its own. */
	if wrote, err := a.WriteFirstFiles(data, uid, gid); err != nil {
		return "", fmt.Errorf("its first settings: %w", err)
	} else if len(wrote) > 0 {
		said = append(said, "wrote its first settings ("+strings.Join(wrote, ", ")+")")
	}

	/* The folders: made if they are not there -- root's and readable by
	 * all for one it only reads, the account's for one it writes (a
	 * Syncthing folder). An existing one is left as it is; the page says
	 * when the account cannot read, or write, it. */
	for _, f := range a.Folders {
		p := real[f.ID]
		if fi, err := os.Stat(p); err == nil {
			if !fi.IsDir() {
				return "", fmt.Errorf("%s is a file, not a folder", p)
			}
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if err := os.MkdirAll(p, 0o755); err != nil {
			return "", fmt.Errorf("making %s: %w", p, err)
		}
		if f.Write {
			if err := os.Lchown(p, uid, gid); err != nil {
				return "", err
			}
		}
		said = append(said, "made "+p)
	}

	// The image, unless it is here already.
	if _, err := l.run(ctx, cfg.Podman, "image", "exists", a.Ref()); err != nil {
		progress("Downloading " + a.Name + " " + a.Version)
		if out, err := l.pull(ctx, a.Ref(), progress); err != nil {
			return "", fmt.Errorf("downloading %s: %s", a.Name, lastLineOf(out, err))
		}
		said = append(said, "downloaded "+a.Name+" "+a.Version)
	}

	progress("Writing " + a.Unit())
	podman, err := exec.LookPath(cfg.Podman)
	if err != nil {
		return "", fmt.Errorf("podman: %w", err)
	}
	if podman, err = filepath.Abs(podman); err != nil {
		return "", err
	}
	/* The folder as it resolved, not as it was typed (review): podman
	 * follows links again at every start, and a link swapped in later
	 * would otherwise mount wherever it pointed. */
	/* The graphics chip, for an app that uses one, when the machine has
	 * one (1.126.0) -- looked for every time the unit is written. */
	var gpu *apps.GPUDevice
	if a.GPU {
		if gpu = apps.FindGPU(cfg.DevRoot); gpu != nil {
			said = append(said, "given the graphics chip, "+gpu.Path)
		}
	}
	/* Under the panel's AppArmor profile where the machine has AppArmor
	 * (1.192.1): loaded now, before the unit names it. Not loadable, the
	 * app runs under podman's default as before, and it is said. */
	profile, aaErr := apps.EnsureAppArmor(ctx, cfg.Sys, cfg.AppArmorFile, cfg.AppArmorParser)
	if aaErr != nil {
		progress(aaErr.Error())
		said = append(said, "not under the panel's AppArmor profile: "+aaErr.Error())
	}
	params := apps.UnitParams{Podman: podman, DataRoot: cfg.DataRoot, Data: dataAt, Folders: real,
		UID: uid, GID: gid, GPU: gpu, AppArmor: profile, FirstEnvDir: cfg.SecretDir}
	unit, err := a.UnitFile(params)
	if err != nil {
		return "", err
	}
	path := filepath.Join(cfg.UnitDir, a.Unit())
	var before apps.Installed
	if b, err := os.ReadFile(path); err == nil {
		var ours bool
		if before, ours = apps.ReadUnit(string(b)); !ours {
			return "", fmt.Errorf("%s is there and the panel did not write it; nothing was changed", path)
		}
	}
	if err := durable.WriteFile(path, []byte(unit), 0o644); err != nil {
		return "", err
	}
	if out, err := l.run(ctx, cfg.Systemctl, "daemon-reload"); err != nil {
		return "", fmt.Errorf("systemctl daemon-reload: %s", firstLine(out, err))
	}
	/* A running one takes the new unit now. restart waits for it to be
	 * up (Type=notify), which is what the job should report. */
	if _, err := l.run(ctx, cfg.Systemctl, "is-active", "--quiet", a.Unit()); err == nil {
		progress("Restarting " + a.Name)
		if out, err := l.run(ctx, cfg.Systemctl, "restart", a.Unit()); err != nil {
			return "", fmt.Errorf("restarting %s: %s", a.Name, firstLine(out, err))
		}
		said = append(said, "restarted it")
	}
	/* The release it moved from, gone once it has moved -- unless it is
	 * kept to go back to (1.212.0: an update that can be undone). */
	if before.Ref != "" && before.Ref != a.Ref() && !keepPrevious {
		if _, err := l.run(ctx, cfg.Podman, "rmi", before.Ref); err == nil {
			said = append(said, "removed "+a.Name+" "+before.Version)
		}
	}
	if len(said) == 0 {
		said = append(said, "already set up")
	}
	return strings.Join(said, "; "), nil
}

/* pull runs podman pull, passing its lines on as progress: "Copying blob
 * 3f4ca61aafcd done". Podman writes them to its standard error. */
func (l *Local) pull(ctx context.Context, ref string, progress func(string)) (string, error) {
	cmd := exec.CommandContext(ctx, l.cfg.Apps.Podman, "pull", ref)
	gentle(cmd)
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw
	var buf strings.Builder
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			buf.WriteString(line + "\n")
			if line != "" {
				progress(line)
			}
		}
		io.Copy(io.Discard, pr)
	}()
	err := cmd.Run()
	pw.Close()
	wg.Wait()
	return buf.String(), err
}

func lastLineOf(out string, err error) string {
	out = strings.TrimSpace(out)
	if out == "" {
		return err.Error()
	}
	return out[strings.LastIndexByte(out, '\n')+1:]
}

/* removeApp stops it, and removes its unit, container and image; with
 * purge, its data and account too. Each step is tried whatever the last
 * one did -- a half-removed application is finished by asking again --
 * and only a unit the panel wrote is removed. */
func (l *Local) removeApp(ctx context.Context, a apps.App, purge bool, progress func(string)) (string, error) {
	cfg := l.cfg.Apps
	var said, problems []string
	path := filepath.Join(cfg.UnitDir, a.Unit())
	b, err := os.ReadFile(path)
	var dataAt string // where its unit kept its data, if it was moved
	// The images: the one its unit runs, which may be an older release, and this one's.
	type image struct{ ref, version string }
	refs := []image{{a.Ref(), a.Version}}
	switch {
	case err == nil:
		have, ours := apps.ReadUnit(string(b))
		dataAt = have.Data
		if ours && have.Ref != "" && have.Ref != a.Ref() {
			refs = append([]image{{have.Ref, have.Version}}, refs...)
		}
		if !ours {
			return "", fmt.Errorf("%s is there and the panel did not write it; nothing was removed", path)
		}
		progress("Stopping " + a.Name)
		l.run(ctx, cfg.Systemctl, "disable", "--now", a.Unit())
		if err := os.Remove(path); err != nil {
			problems = append(problems, err.Error())
		} else {
			said = append(said, "removed "+a.Unit())
		}
		/* An update that could still be undone (1.212.0): the image it was
		 * updated from, and the copy of its data, go with it. */
		if u, ok := apps.UndoOf(cfg.DataRoot, a.ID); ok {
			if u.FromRef != "" && u.FromRef != a.Ref() {
				refs = append(refs, image{u.FromRef, u.FromVersion})
			}
			if err := os.RemoveAll(u.Copy); err != nil {
				problems = append(problems, err.Error())
			} else {
				said = append(said, "removed the copy of its data from before its update")
			}
			if err := l.dropUndo(a.ID); err != nil {
				problems = append(problems, err.Error())
			}
		}
		if out, err := l.run(ctx, cfg.Systemctl, "daemon-reload"); err != nil {
			problems = append(problems, "systemctl daemon-reload: "+firstLine(out, err))
		}
	case !errors.Is(err, fs.ErrNotExist):
		problems = append(problems, err.Error())
	default:
		dataAt = l.dataAt()[a.ID] // removed before, without its data
	}
	if !purge && dataAt != "" {
		l.noteDataAt(a.ID, dataAt)
	}
	l.run(ctx, cfg.Podman, "rm", "-f", "--ignore", "-t", "10", a.Container())
	for _, im := range refs {
		if _, err := l.run(ctx, cfg.Podman, "image", "exists", im.ref); err != nil {
			continue
		}
		progress("Removing " + a.Name + "'s image")
		if out, err := l.run(ctx, cfg.Podman, "rmi", im.ref); err != nil {
			problems = append(problems, "podman rmi: "+firstLine(out, err))
		} else {
			said = append(said, "removed "+a.Name+" "+im.version)
		}
	}
	if purge {
		/* Its data where its unit kept it, and the old copies of it a
		 * move left (1.115.0): all of it is its data. Not its folders'
		 * old copies: those are the person's files. */
		datas := []string{a.DataDir(apps.UnitParams{DataRoot: cfg.DataRoot, Data: dataAt})}
		for _, c := range apps.OldCopies(cfg.DataRoot) {
			if c.App == a.ID && c.Folder == "" {
				datas = append(datas, c.Path)
			}
		}
		for _, data := range datas {
			if in := nas.MountsUnder(l.cfg.Disks.Roots.Proc, data); len(in) > 0 {
				problems = append(problems, in[0]+" is mounted inside "+data+"; it was not deleted")
				continue
			}
			if _, err := os.Stat(data); err == nil {
				if err := os.RemoveAll(data); err != nil {
					problems = append(problems, err.Error())
					continue
				} else {
					said = append(said, "deleted "+data)
				}
			}
			if data != datas[0] {
				l.forgetOld(a.ID, data)
			}
		}
		l.noteDataAt(a.ID, "")
		if cfg.Account == "" && l.ownAccount(a) {
			if _, err := user.Lookup(a.User()); err == nil {
				if out, err := l.run(ctx, cfg.Userdel, "--", a.User()); err != nil {
					problems = append(problems, "userdel: "+firstLine(out, err))
				} else {
					said = append(said, "removed the account "+a.User())
				}
			}
		}
	}
	if len(problems) > 0 {
		return strings.Join(said, "; "), errors.New(strings.Join(problems, "; "))
	}
	if len(said) == 0 {
		said = append(said, "nothing of it was left")
	}
	return strings.Join(said, "; "), nil
}
