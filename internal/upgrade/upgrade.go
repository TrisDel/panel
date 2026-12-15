// Package upgrade installs a release over a running panel, and puts the
// old one back when the new one does not work.
//
// # WHY THIS IS NOT LIKE THE OTHER COMMITS
//
// Every commit-confirm subject in the panel -- the firewall, dnsmasq, the
// interfaces, the tunnel -- shares one property: **the panel is still
// running while the change is provisional.** That is what makes the
// rollback timer work. Something is alive to count down and put the old
// configuration back.
//
// An upgrade replaces the panel. If the new version does not start there
// is nothing left to notice, nothing counting, and nothing to restore. So
// the decision to revert cannot live only inside the running panel: it
// also has to be made *before* the panel starts, by the init script, from
// a marker on disk.
//
// # WHAT MAKES IT SAFE AT ALL
//
// Replacing a running binary on Linux is safe. Removing the file and
// writing a new one gives the new contents a new inode; the running
// process keeps the old one open until it exits. So an upgrade can finish
// -- and answer the request that asked for it -- while the old code is
// still serving, and the new code takes effect at the next restart.
//
// What is *not* safe is writing into the file in place, which would
// corrupt a running image. Everything here renames into position.
package upgrade

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"panel/internal/durable"
)

/* MaxRelease is the largest upload accepted.
 *
 * A release is about 50MB. The cap is generous enough for that to grow
 * and small enough that an appliance with a modest disk cannot be filled
 * by one request -- and it is checked while reading rather than after, so
 * a large upload is refused rather than stored and then rejected.
 */
const MaxRelease = 256 << 20

// State is what the panel knows about an upgrade in progress.
type State struct {
	// Version being installed, read from the release itself.
	Version string `json:"version"`
	// From is the version it replaced, so a person can see both.
	From string `json:"from"`
	// StartedAt is when the new files were put in place.
	StartedAt time.Time `json:"started_at"`
	/* Deadline is when an unconfirmed upgrade is reverted, from the first
	 * start of the new version (1.109.3): zero until then. */
	Deadline time.Time `json:"deadline"`
	/* Window is how long the new version gets, from its first start, to
	 * be kept. Before 1.109.3 the clock started when the install began:
	 * the page showed "keep it or it rolls back" while it was still
	 * copying, with the minutes the copy took gone from the window, and a
	 * restart made more than the window after installing was reverted as
	 * if it were the second boot. */
	Window time.Duration `json:"window,omitempty"`
	// Confirmed is set when somebody has said the new version works.
	// Until then the marker file exists and the init script will revert.
	Confirmed bool `json:"confirmed"`
	// Boots counts how many times the machine has started with this
	// upgrade unconfirmed. A second boot means the first did not go well
	// enough for anybody to confirm.
	Boots int `json:"boots"`
}

// Config says where things live.
type Config struct {
	// SbinDir and ShareDir are what an upgrade replaces.
	SbinDir  string
	ShareDir string
	// WorkDir holds the staged release, the saved previous one, and the
	// marker. On the data partition, so it survives a reboot.
	WorkDir string
	// Version of the running panel, for From.
	Version string
}

func (c Config) markerPath() string   { return filepath.Join(c.WorkDir, "upgrade.json") }
func (c Config) stagePath() string    { return filepath.Join(c.WorkDir, "staged") }
func (c Config) previousPath() string { return filepath.Join(c.WorkDir, "previous") }

// StagePath and PreviousPanelctl name what the upgrade state depends on,
// so a caller can tell whether it has changed without recomputing it
// (1.92.4).
func (c Config) StagePath() string        { return c.stagePath() }
func (c Config) PreviousPanelctl() string { return filepath.Join(c.previousPath(), "bin", "panelctl") }

/* Stage unpacks a release and checks it, without touching the running
 * panel.
 *
 * Everything that can be refused is refused here: a truncated download, a
 * tarball that is not a panel release, a file whose checksum does not
 * match. By the time Apply runs there should be nothing left to discover.
 */
func Stage(cfg Config, r io.Reader) (*Release, error) {
	if err := os.MkdirAll(cfg.WorkDir, 0o700); err != nil {
		return nil, err
	}
	if err := Writable(cfg); err != nil {
		return nil, err
	}
	dir := cfg.stagePath()
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}

	/* Capped while reading. A limit checked after the fact is a limit
	 * that has already filled the disk. */
	limited := io.LimitReader(r, MaxRelease+1)
	n, err := unpack(dir, limited)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	if n > MaxRelease {
		os.RemoveAll(dir)
		return nil, fmt.Errorf("that is larger than %d bytes and was refused, not truncated",
			int64(MaxRelease))
	}

	rel, err := inspect(dir)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	return rel, nil
}

// Release is what a staged upgrade turns out to be.
type Release struct {
	Version string `json:"version"`
	Root    string `json:"-"`
	// Binaries and Files are what would be replaced, for a person to look
	// at before agreeing to it.
	Binaries []string `json:"binaries"`
	Files    int      `json:"files"`
}

/* inspect checks a staged directory really is a panel release.
 *
 * The checks are deliberately about shape rather than trust: this does not
 * prove the release came from anywhere in particular, only that it is
 * internally consistent and looks like what it claims. Signing would be
 * the other thing and is not built -- saying so is better than implying
 * the checksum file means more than it does.
 */
func inspect(dir string) (*Release, error) {
	// A release unpacks to a single panel-<version> directory.
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var root string
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), "panel-") {
			root = filepath.Join(dir, e.Name())
			break
		}
	}
	if root == "" {
		return nil, fmt.Errorf("that does not look like a panel release: " +
			"no panel-<version> directory inside it")
	}

	rel := &Release{
		Root:    root,
		Version: strings.TrimPrefix(filepath.Base(root), "panel-"),
	}

	for _, want := range []string{"bin", "share", "install.sh", "MANIFEST.sha256"} {
		if _, err := os.Stat(filepath.Join(root, want)); err != nil {
			return nil, fmt.Errorf("that release has no %s, so it is not one this panel can install", want)
		}
	}

	/* THE ARCHITECTURE, before the checksums.
	 *
	 * The manifest proves the tarball is intact; it says nothing about
	 * whether the binaries can run here. An arm64 release uploaded to an
	 * x86_64 appliance passes every other check -- all files present, every
	 * checksum right, version reads correctly -- installs, and then the
	 * panel does not come back. The second-boot rule recovers from that,
	 * which is what it is for, but recovering from a mistake nobody could
	 * see beforehand is worse than refusing it.
	 *
	 * A RELEASE WITHOUT THE FILE IS ALLOWED. Every release before 1.73.3
	 * lacks it, and rolling back by uploading an older tarball is a thing
	 * people do; refusing those would break a recovery path to guard
	 * against a mistake, which is the wrong trade. Absent means unknown,
	 * and unknown is not the same as wrong.
	 */
	if b, err := os.ReadFile(filepath.Join(root, "ARCH")); err == nil {
		built := strings.TrimSpace(string(b))
		if built != "" && built != runtime.GOARCH {
			return nil, fmt.Errorf("that release was built for %s and this "+
				"machine is %s, so its programs would not start. Nothing has "+
				"been installed", built, runtime.GOARCH)
		}
	}

	/* Every file against the manifest the release carries.
	 *
	 * This catches a truncated upload and a tarball that lost something
	 * in transit. It does not catch a release someone built to be
	 * malicious -- the manifest is inside the thing being checked. What
	 * it is for is honest damage, which is the common case.
	 */
	if err := verifyManifest(root); err != nil {
		return nil, err
	}

	bins, err := os.ReadDir(filepath.Join(root, "bin"))
	if err != nil {
		return nil, err
	}
	for _, b := range bins {
		rel.Binaries = append(rel.Binaries, b.Name())
	}
	if len(rel.Binaries) == 0 {
		return nil, fmt.Errorf("that release contains no binaries")
	}

	filepath.Walk(root, func(_ string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			rel.Files++
		}
		return nil
	})
	return rel, nil
}

func verifyManifest(root string) error {
	f, err := os.Open(filepath.Join(root, "MANIFEST.sha256"))
	if err != nil {
		return err
	}
	defer f.Close()

	checked := 0
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" {
			continue
		}
		// "<hex>  ./path"
		sum, name, ok := strings.Cut(line, "  ")
		if !ok {
			continue
		}
		name = strings.TrimPrefix(name, "./")
		if name == "MANIFEST.sha256" {
			continue
		}
		got, err := sha256File(filepath.Join(root, name))
		if err != nil {
			return fmt.Errorf("%s is named in the manifest and missing from the release", name)
		}
		if got != sum {
			return fmt.Errorf("%s does not match its checksum -- the upload is damaged", name)
		}
		checked++
	}
	if err := s.Err(); err != nil {
		return err
	}
	if checked == 0 {
		/* An empty manifest would otherwise pass every file silently,
		 * which is the "check that cannot fail" shape. */
		return fmt.Errorf("the manifest lists no files, so nothing was checked")
	}
	return nil
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

/* unpack extracts a gzipped tar, refusing anything that would write
 * outside the destination.
 *
 * A tarball is somebody else's data even when they uploaded it
 * themselves, and "../../etc/passwd" is a path a tar file may contain.
 * Checked per entry rather than trusted.
 */
func unpack(dst string, r io.Reader) (int64, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return 0, fmt.Errorf("that is not a gzipped tarball: %w", err)
	}
	defer gz.Close()

	var total int64
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return total, fmt.Errorf("reading the release: %w", err)
		}

		clean := filepath.Clean(h.Name)
		if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
			return total, fmt.Errorf("the release contains %q, which would write outside the staging directory", h.Name)
		}
		target := filepath.Join(dst, clean)

		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return total, err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return total, err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC,
				os.FileMode(h.Mode).Perm())
			if err != nil {
				return total, err
			}
			n, err := io.Copy(f, tr)
			f.Close()
			total += n
			if err != nil {
				return total, err
			}
		default:
			/* Symlinks, devices and the rest are skipped rather than
			 * refused: a release has no business containing them, and a
			 * symlink is how a tarball reaches outside a directory it was
			 * checked into. */
			continue
		}
	}
	return total, nil
}

/* Apply puts a staged release in place, keeping the old one.
 *
 * The order matters and is the whole safety argument:
 *
 *  1. the current binaries and web tree are copied aside first, so a
 *     failure halfway leaves something to go back to;
 *  2. the marker is written *before* anything is replaced, so a machine
 *     that loses power mid-upgrade still boots knowing one was in
 *     progress and unconfirmed;
 *  3. files are renamed into position, never written in place -- a
 *     running binary must keep its inode.
 *
 * Nothing is restarted here. The caller decides when, because the request
 * that asked for this is being served by the code about to be replaced.
 */
func Apply(cfg Config, rel *Release, window time.Duration) (*State, error) {
	// Before anything is touched: a disk that cannot be written to stops it here, with nothing changed.
	if err := Writable(cfg); err != nil {
		return nil, err
	}
	if err := saveCurrent(cfg); err != nil {
		return nil, fmt.Errorf("keeping a copy of the running version: %w", err)
	}

	st := &State{
		Version:   rel.Version,
		From:      cfg.Version,
		StartedAt: time.Now(),
		Window:    window,
	}
	if err := writeState(cfg, st); err != nil {
		return nil, err
	}

	if err := replaceBinaries(cfg, filepath.Join(rel.Root, "bin")); err != nil {
		return nil, fmt.Errorf("installing binaries: %w", err)
	}
	if err := replaceTree(filepath.Join(rel.Root, "share"), cfg.ShareDir); err != nil {
		return nil, fmt.Errorf("installing the web interface: %w", err)
	}

	/* The staged copy is done with.
	 *
	 * Leaving it meant `state` went on reporting a release "ready to
	 * install" after it had been installed -- so confirming an upgrade
	 * returned the page to offering the same one again, for ever. It also
	 * left 47MB on an appliance disk for no reason.
	 *
	 * Removed after the files are in place rather than before, so a
	 * failure halfway still has something to retry from.
	 */
	if err := os.RemoveAll(cfg.stagePath()); err != nil {
		// Not fatal: the upgrade is installed and a leftover directory is
		// untidy rather than wrong.
		return st, nil
	}
	return st, nil
}

/* Writable says whether an upgrade can be put in (1.165.0, decision 279):
 * a file made and removed in each place it writes. An upgrade
 * that started on a disk the kernel had made read-only -- a failing SD
 * card -- stopped halfway, some binaries new and some old, and said only
 * "rename ...: read-only file system". Asked first, it changes nothing and
 * says what is wrong. */
func Writable(cfg Config) error {
	// The work directory is made when it is not there yet, as staging and the marker would.
	if err := os.MkdirAll(cfg.WorkDir, 0o700); err != nil {
		return storageProblem(cfg.WorkDir, err)
	}
	for _, dir := range []string{cfg.SbinDir, cfg.ShareDir, cfg.WorkDir} {
		if err := probeWrite(dir); err != nil {
			return storageProblem(dir, err)
		}
	}
	return nil
}

// ErrReadOnly is a disk the kernel will not let anything be written to, or cannot read back.
var ErrReadOnly = errors.New("the machine's storage cannot be written to")

func probeWrite(dir string) error {
	f, err := os.CreateTemp(dir, ".panel-write-check-*")
	if err != nil {
		return err
	}
	f.Close()
	return os.Remove(f.Name())
}

func storageProblem(dir string, err error) error {
	if errors.Is(err, syscall.EROFS) || errors.Is(err, syscall.EIO) {
		return fmt.Errorf("%w (%s: %v): nothing was changed. This is usually a failing SD card or disk: "+
			"restart the machine, and if it happens again, replace the card and restore a backup", ErrReadOnly, dir, err)
	}
	return fmt.Errorf("%s cannot be written to, so nothing was changed: %w", dir, err)
}

/* Discard throws away a staged release without installing it.
 *
 * For somebody who uploaded the wrong file, and for the page to offer
 * when a release turns out to change nothing.
 */
func Discard(cfg Config) error {
	return os.RemoveAll(cfg.stagePath())
}

// saveCurrent copies what an upgrade will replace.
func saveCurrent(cfg Config) error {
	prev := cfg.previousPath()
	if err := os.RemoveAll(prev); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(prev, "bin"), 0o700); err != nil {
		return err
	}
	bins, err := os.ReadDir(cfg.SbinDir)
	if err != nil {
		return err
	}
	for _, b := range bins {
		if !strings.HasPrefix(b.Name(), "panel") {
			// Only the panel's own binaries; /usr/local/sbin is not ours.
			continue
		}
		if err := copyFile(filepath.Join(cfg.SbinDir, b.Name()),
			filepath.Join(prev, "bin", b.Name())); err != nil {
			return err
		}
	}
	return copyTree(cfg.ShareDir, filepath.Join(prev, "share"))
}

/* Revert puts the saved version back.
 *
 * Called from two places that cannot see each other: the panel itself,
 * when somebody asks or the window expires, and the init script before
 * starting, when a previous boot left an upgrade unconfirmed. Both end up
 * here so there is one description of what going back means.
 */
func Revert(cfg Config) error {
	prev := cfg.previousPath()
	if _, err := os.Stat(prev); err != nil {
		return fmt.Errorf("there is no saved version to go back to: %w", err)
	}
	if err := replaceBinaries(cfg, filepath.Join(prev, "bin")); err != nil {
		return err
	}
	if err := replaceTree(filepath.Join(prev, "share"), cfg.ShareDir); err != nil {
		return err
	}
	/* The marker goes last: while it exists, something may still revert.
	 *
	 * A MISSING marker is not a failure. It means no upgrade was pending,
	 * which is exactly the case for a deliberate rollback of a version
	 * that was confirmed and has been running for a week -- and this used
	 * to return ENOENT from os.Remove HAVING ALREADY PUT THE FILES BACK.
	 * The worst shape an error can take: the caller is told it did not
	 * work, the page says so, and the machine is running the old version
	 * anyway. Anybody reading that would try again, or worse, decide the
	 * rollback is broken and go hunting.
	 */
	if err := os.Remove(cfg.markerPath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

/* PreviousVersion reports the version that a rollback would go back to,
 * or "" when there is nothing saved.
 *
 * Asked of the saved binary rather than recorded in a file beside it, for
 * the reason installedVersion gives: a version written down next to a
 * binary is a second thing to keep in step, and this tree has learnt what
 * happens to those.
 */
func PreviousVersion(cfg Config) string {
	bin := filepath.Join(cfg.previousPath(), "bin", "panelctl")
	if _, err := os.Stat(bin); err != nil {
		return ""
	}
	out, err := exec.Command(bin, "-version").Output()
	if err != nil {
		/* The saved copy exists but will not run -- a truncated file, or a
		 * binary for another architecture left by a bad restore. Reported
		 * as unknown rather than as absent: something IS there, and a
		 * rollback to it should be offered with the caveat rather than
		 * silently not offered at all. */
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}

/* RollBack goes back to the saved version deliberately, at any time.
 *
 * Distinct from Revert, which undoes an upgrade that is still inside its
 * confirmation window or that a second boot decided against. This is for
 * "the version we installed last month turns out to have a problem".
 *
 * IT SWAPS rather than simply restoring. What is running now is saved as
 * the new previous, so a rollback can itself be undone -- which matters
 * because the reason for rolling back is usually a suspicion, and a
 * suspicion that turns out wrong should not cost the newer version. Going
 * back and forward are then the same operation in opposite directions.
 *
 * Revert does NOT swap, deliberately. It runs from the init script on a
 * machine that may already be in trouble, and the less it does the better;
 * and after an upgrade that failed, saving the failed version as "the one
 * to go back to" would be an odd thing to offer.
 *
 * The saved copy is moved aside before the current one is written over it,
 * so a failure part-way leaves something to recover from rather than a
 * previousPath holding half of each version.
 */
func RollBack(cfg Config) (to string, err error) {
	if err := Writable(cfg); err != nil {
		return "", err
	}
	prev := cfg.previousPath()
	if _, err := os.Stat(prev); err != nil {
		return "", fmt.Errorf("there is no saved version to go back to: %w", err)
	}
	to = PreviousVersion(cfg)

	held := prev + ".rollback"
	if err := os.RemoveAll(held); err != nil {
		return "", err
	}
	if err := os.Rename(prev, held); err != nil {
		return "", err
	}
	/* From here the saved copy lives at `held` and prev is free. Any
	 * failure below puts it back, so the machine is never left with
	 * nothing to roll back to. */
	restore := func(cause error) (string, error) {
		os.RemoveAll(prev)
		if err := os.Rename(held, prev); err != nil {
			return "", fmt.Errorf("%w (and the saved version could not be "+
				"put back at %s: %v)", cause, prev, err)
		}
		return "", cause
	}

	if err := saveCurrent(cfg); err != nil {
		return restore(fmt.Errorf("keeping a copy of the running version: %w", err))
	}
	if err := replaceBinaries(cfg, filepath.Join(held, "bin")); err != nil {
		return restore(fmt.Errorf("installing the saved binaries: %w", err))
	}
	if err := replaceTree(filepath.Join(held, "share"), cfg.ShareDir); err != nil {
		return restore(fmt.Errorf("installing the saved web interface: %w", err))
	}
	if err := os.RemoveAll(held); err != nil {
		// Installed; a leftover directory is untidy rather than wrong.
		return to, nil
	}
	return to, nil
}

// Confirm marks the upgrade as working, so nothing will undo it.
func Confirm(cfg Config) error {
	st, err := ReadState(cfg)
	if err != nil {
		return err
	}
	if st == nil {
		return fmt.Errorf("no upgrade is waiting to be confirmed")
	}
	/* The marker is removed rather than rewritten with Confirmed: true.
	 * A marker that exists means "something may still revert this", and
	 * the simplest way to mean the opposite is for it not to be there. */
	return os.Remove(cfg.markerPath())
}

// ReadState returns the pending upgrade, or nil when there is none.
func ReadState(cfg Config) (*State, error) {
	b, err := os.ReadFile(cfg.markerPath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		/* A marker that cannot be read is treated as an upgrade in
		 * progress, not as no upgrade: the safe reading of "something is
		 * here and I cannot tell what" is that a revert may be owed. */
		return &State{Version: "unknown"}, nil
	}
	return &st, nil
}

func writeState(cfg Config, st *State) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	/* Durable, because this marker is the only thing that makes an
	 * unconfirmed upgrade revert. Written with os.WriteFile and os.Rename
	 * it could be a name pointing at nothing after a power cut inside the
	 * confirm window -- and a machine that comes back with no marker has
	 * silently KEPT a version nobody approved. See internal/durable. */
	return durable.WriteFile(cfg.markerPath(), append(b, '\n'), 0o600)
}

/* NoteBoot records that the machine has started with an upgrade pending,
 * and says whether it should be reverted.
 *
 * Called by the init script before the panel starts. The rule: a second
 * boot with the marker still there means the first boot did not go well
 * enough for anybody to confirm, so go back.
 *
 * One boot is not enough to decide -- the upgrade itself ends in a
 * restart, so the first boot after one is expected and normal.
 */
func NoteBoot(cfg Config) (revert bool, st *State, err error) {
	st, err = ReadState(cfg)
	if err != nil || st == nil {
		return false, st, err
	}
	st.Boots++
	if st.Boots >= 2 {
		return true, st, nil
	}
	/* Also revert if the window has passed without a confirmation, which
	 * covers a machine left running and broken rather than restarted. */
	if !st.Deadline.IsZero() && time.Now().After(st.Deadline) {
		return true, st, nil
	}
	/* The first start of the new version starts its window (1.109.3).
	 * A marker from before has its deadline already, and keeps it. */
	if st.Deadline.IsZero() && st.Window != 0 {
		st.Deadline = time.Now().Add(st.Window)
	}
	return false, st, writeState(cfg, st)
}

/* replaceBinaries installs every panel binary from a directory.
 *
 * Written to a temporary name in the same directory and renamed, never
 * opened for writing in place: the file being replaced may be executing,
 * and rename gives the new contents a new inode while the running process
 * keeps the old one.
 */
func replaceBinaries(cfg Config, from string) error {
	bins, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, b := range bins {
		if b.IsDir() {
			continue
		}
		src := filepath.Join(from, b.Name())
		dst := filepath.Join(cfg.SbinDir, b.Name())
		tmp := dst + ".new"
		if err := copyFile(src, tmp); err != nil {
			return err
		}
		if err := os.Chmod(tmp, 0o755); err != nil {
			os.Remove(tmp)
			return err
		}
		if err := os.Rename(tmp, dst); err != nil {
			os.Remove(tmp)
			return err
		}
	}
	return nil
}

/* replaceTree swaps a whole directory.
 *
 * The new one is built beside the old and renamed over it, so there is no
 * moment when the web tree is half of each -- panel-api serves from it
 * while this runs.
 */
func replaceTree(from, to string) error {
	staging := to + ".new"
	if err := os.RemoveAll(staging); err != nil {
		return err
	}
	if err := copyTree(from, staging); err != nil {
		os.RemoveAll(staging)
		return err
	}
	old := to + ".old"
	os.RemoveAll(old)
	if _, err := os.Stat(to); err == nil {
		if err := os.Rename(to, old); err != nil {
			os.RemoveAll(staging)
			return err
		}
	}
	if err := os.Rename(staging, to); err != nil {
		os.Rename(old, to)
		return err
	}
	os.RemoveAll(old)
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fi.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if fi.IsDir() {
			return os.MkdirAll(target, fi.Mode().Perm())
		}
		if !fi.Mode().IsRegular() {
			return nil
		}
		return copyFile(path, target)
	})
}

/* Plan says what a release would change, and what that costs.
 *
 * Built before anything is touched, so a person can see whether the
 * upgrade interrupts anything before agreeing to it -- and so the panel
 * restarts the narrowest set rather than everything.
 *
 * The costs are not guesses; each was checked against what the code does:
 *
 *   the web tree      nothing restarts. panel-api serves it through
 *                     http.Dir, which reads from disk per request, so a
 *                     browser reload gets the new files. Most releases
 *                     are only this.
 *
 *   a module binary   that module restarts. The master supervises each
 *                     child and can restart one.
 *
 *   panel-api         panel-api restarts. The request that asked for the
 *                     upgrade dies with it; the page reconnects, because
 *                     the event stream already handles a dropped
 *                     connection.
 *
 *   panel-brokerd     the broker restarts. Module clients pool
 *                     connections and retry a closed one rather than
 *                     failing -- see internal/broker/client.go.
 *
 *   panel-masterd     everything. It is the supervisor; replacing it
 *                     means re-exec, which takes its children with it.
 */
type Plan struct {
	// Changed names every file that differs, for a person who wants to
	// know rather than be told.
	Changed []string `json:"changed"`
	// Restart names the daemons that have to be restarted, narrowest
	// first. Empty means nothing does.
	Restart []string `json:"restart"`
	// Full is true when the master changed, so everything goes at once.
	Full bool `json:"full"`
	// WebOnly is true when nothing but the served tree changed -- the
	// case worth calling out, because it costs nothing.
	WebOnly bool `json:"web_only"`
}

// PlanFor compares a staged release against what is installed.
func PlanFor(cfg Config, rel *Release) (*Plan, error) {
	p := &Plan{}

	bins, err := os.ReadDir(filepath.Join(rel.Root, "bin"))
	if err != nil {
		return nil, err
	}
	for _, b := range bins {
		if b.IsDir() {
			continue
		}
		name := b.Name()
		same, err := sameFile(filepath.Join(rel.Root, "bin", name),
			filepath.Join(cfg.SbinDir, name))
		if err != nil {
			return nil, err
		}
		if same {
			continue
		}
		p.Changed = append(p.Changed, "bin/"+name)
		switch name {
		case "panel-masterd":
			p.Full = true
		case "panelctl":
			/* A command-line tool nothing supervises. Replacing it
			 * changes what the next invocation runs and nothing else. */
		default:
			p.Restart = append(p.Restart, name)
		}
	}

	webChanged, err := treeDiffers(filepath.Join(rel.Root, "share"), cfg.ShareDir)
	if err != nil {
		return nil, err
	}
	if webChanged {
		p.Changed = append(p.Changed, "share/")
	}

	if p.Full {
		// Everything goes with the master, so naming the rest is noise.
		p.Restart = nil
	}
	p.WebOnly = webChanged && len(p.Restart) == 0 && !p.Full
	return p, nil
}

// sameFile compares two files by content. Missing on the installed side
// counts as different, which is what a new binary is.
func sameFile(a, b string) (bool, error) {
	sa, err := sha256File(a)
	if err != nil {
		return false, err
	}
	sb, err := sha256File(b)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return sa == sb, nil
}

func treeDiffers(from, to string) (bool, error) {
	differs := false
	err := filepath.Walk(from, func(path string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() || !fi.Mode().IsRegular() || differs {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		same, err := sameFile(path, filepath.Join(to, rel))
		if err != nil {
			return err
		}
		if !same {
			differs = true
		}
		return nil
	})
	return differs, err
}

/* Staged returns the release sitting in the staging directory, if any.
 *
 * So a reloaded page finds what it left, and so Apply cannot be told to
 * install something other than what was checked.
 */
func Staged(cfg Config) (*Release, error) {
	return inspect2(cfg.stagePath())
}

// inspect2 is inspect, taking the staging directory rather than a fresh
// unpack. Split out so Staged and Stage cannot disagree about what counts
// as a release.
func inspect2(dir string) (*Release, error) {
	if _, err := os.Stat(dir); err != nil {
		return nil, err
	}
	return inspect(dir)
}
