package upgrade

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

/* The tests build a release the way scripts/release.sh does -- a
 * panel-<version> directory with bin/, share/, install.sh and a real
 * MANIFEST.sha256 -- rather than a hand-written fixture, because the
 * checks are about that shape and a fixture that drifts from it would
 * test nothing.
 */
func makeRelease(t *testing.T, version string, binaries map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "panel-"+version)
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "share", "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range binaries {
		if err := os.WriteFile(filepath.Join(root, "bin", name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(root, "share", "web", "app.js"), []byte("// "+version), 0o644)
	os.WriteFile(filepath.Join(root, "install.sh"), []byte("#!/bin/sh\n"), 0o755)

	// The manifest, computed the way the release script computes it.
	var lines []string
	filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		sum, err := sha256File(p)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, sum+"  ./"+rel)
		return nil
	})
	os.WriteFile(filepath.Join(root, "MANIFEST.sha256"),
		[]byte(strings.Join(lines, "\n")+"\n"), 0o644)
	return root
}

func tarGz(t *testing.T, root string) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "release.tar.gz")
	// Built with the real tar, so the test exercises what a real upload
	// contains rather than what Go's archive writer happens to produce.
	if err := runTar(out, filepath.Dir(root), filepath.Base(root)); err != nil {
		t.Skipf("tar unavailable: %v", err)
	}
	return out
}

func stageFrom(t *testing.T, cfg Config, tarball string) (*Release, error) {
	t.Helper()
	f, err := os.Open(tarball)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	return Stage(cfg, f)
}

func testConfig(t *testing.T) Config {
	t.Helper()
	dir := t.TempDir()
	cfg := Config{
		SbinDir:  filepath.Join(dir, "sbin"),
		ShareDir: filepath.Join(dir, "share"),
		WorkDir:  filepath.Join(dir, "work"),
		Version:  "1.0.0",
	}
	os.MkdirAll(cfg.SbinDir, 0o755)
	os.MkdirAll(filepath.Join(cfg.ShareDir, "web"), 0o755)
	os.WriteFile(filepath.Join(cfg.SbinDir, "panel-api"), []byte("old"), 0o755)
	os.WriteFile(filepath.Join(cfg.ShareDir, "web", "app.js"), []byte("// old"), 0o644)
	return cfg
}

func TestStagingARealisticRelease(t *testing.T) {
	cfg := testConfig(t)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "new"})
	rel, err := stageFrom(t, cfg, tarGz(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version != "2.0.0" {
		t.Fatalf("version read as %q", rel.Version)
	}
	if len(rel.Binaries) != 1 || rel.Binaries[0] != "panel-api" {
		t.Fatalf("binaries: %v", rel.Binaries)
	}
	// Staging must not have touched anything live.
	b, _ := os.ReadFile(filepath.Join(cfg.SbinDir, "panel-api"))
	if string(b) != "old" {
		t.Fatal("staging replaced the running binary")
	}
}

func TestADamagedReleaseIsRefused(t *testing.T) {
	/* The manifest exists to catch a truncated or corrupted upload, which
	 * is the common failure. Changing a file after the manifest was
	 * written is the same thing from the test's side.
	 */
	cfg := testConfig(t)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "new"})
	os.WriteFile(filepath.Join(root, "bin", "panel-api"), []byte("tampered"), 0o755)

	_, err := stageFrom(t, cfg, tarGz(t, root))
	if err == nil {
		t.Fatal("a release whose checksum does not match was accepted")
	}
	if !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("the error does not say what is wrong: %v", err)
	}
}

func TestSomethingThatIsNotAReleaseIsRefused(t *testing.T) {
	cfg := testConfig(t)
	dir := t.TempDir()
	other := filepath.Join(dir, "notpanel")
	os.MkdirAll(other, 0o755)
	os.WriteFile(filepath.Join(other, "hello"), []byte("hi"), 0o644)

	out := filepath.Join(t.TempDir(), "x.tar.gz")
	if err := runTar(out, dir, "notpanel"); err != nil {
		t.Skip("tar unavailable")
	}
	if _, err := stageFrom(t, cfg, out); err == nil {
		t.Fatal("a tarball that is not a release was accepted")
	}
}

func TestApplyKeepsWhatItReplaced(t *testing.T) {
	cfg := testConfig(t)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "new"})
	rel, err := stageFrom(t, cfg, tarGz(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(cfg, rel, 10*time.Minute); err != nil {
		t.Fatal(err)
	}

	got, _ := os.ReadFile(filepath.Join(cfg.SbinDir, "panel-api"))
	if string(got) != "new" {
		t.Fatalf("the binary was not replaced: %q", got)
	}
	kept, err := os.ReadFile(filepath.Join(cfg.previousPath(), "bin", "panel-api"))
	if err != nil || string(kept) != "old" {
		t.Fatalf("the old binary was not kept: %q %v", kept, err)
	}
	web, _ := os.ReadFile(filepath.Join(cfg.ShareDir, "web", "app.js"))
	if string(web) != "// 2.0.0" {
		t.Fatalf("the web tree was not replaced: %q", web)
	}
}

func TestRevertPutsTheOldOneBack(t *testing.T) {
	cfg := testConfig(t)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "new"})
	rel, _ := stageFrom(t, cfg, tarGz(t, root))
	Apply(cfg, rel, 10*time.Minute)

	if err := Revert(cfg); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(cfg.SbinDir, "panel-api"))
	if string(got) != "old" {
		t.Fatalf("the old binary did not come back: %q", got)
	}
	web, _ := os.ReadFile(filepath.Join(cfg.ShareDir, "web", "app.js"))
	if string(web) != "// old" {
		t.Fatalf("the old web tree did not come back: %q", web)
	}
	// And nothing is left saying an upgrade is pending.
	if st, _ := ReadState(cfg); st != nil {
		t.Fatal("the marker survived a revert, so something would revert again")
	}
}

func TestASecondBootWithoutConfirmationReverts(t *testing.T) {
	/* The case this whole design exists for: the new version does not
	 * work well enough for anybody to confirm, and there is no running
	 * panel to notice.
	 *
	 * The first boot after an upgrade is expected -- the upgrade ends in
	 * a restart. The second means nobody confirmed.
	 */
	cfg := testConfig(t)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "new"})
	rel, _ := stageFrom(t, cfg, tarGz(t, root))
	Apply(cfg, rel, time.Hour)

	revert, st, err := NoteBoot(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if revert {
		t.Fatal("the first boot after an upgrade must not revert -- it is the expected one")
	}
	if st.Boots != 1 {
		t.Fatalf("boots counted as %d", st.Boots)
	}

	revert, _, err = NoteBoot(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !revert {
		t.Fatal("a second boot with the upgrade unconfirmed must revert")
	}
}

func TestConfirmingStopsAnyRevert(t *testing.T) {
	cfg := testConfig(t)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "new"})
	rel, _ := stageFrom(t, cfg, tarGz(t, root))
	Apply(cfg, rel, time.Hour)

	if err := Confirm(cfg); err != nil {
		t.Fatal(err)
	}
	revert, st, _ := NoteBoot(cfg)
	if revert || st != nil {
		t.Fatal("a confirmed upgrade must not be reverted by a later boot")
	}
}

func TestAnExpiredWindowReverts(t *testing.T) {
	// Covers a machine left running and broken rather than restarted --
	// the boot count never rises, so the deadline is what catches it.
	// A marker written before 1.109.3 carries its deadline from the install.
	cfg := testConfig(t)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "new"})
	rel, _ := stageFrom(t, cfg, tarGz(t, root))
	Apply(cfg, rel, time.Hour)
	st, _ := ReadState(cfg)
	st.Deadline, st.Window = time.Now().Add(-time.Minute), 0
	writeState(cfg, st)

	revert, _, err := NoteBoot(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !revert {
		t.Fatal("an upgrade past its deadline must revert")
	}
}

/* The window starts when the new version first starts, not when its files
 * began to be copied (1.109.3): no deadline while it installs, and a
 * restart made long after installing is still the expected first one. */
func TestTheWindowStartsWithTheNewVersion(t *testing.T) {
	cfg := testConfig(t)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "new"})
	rel, _ := stageFrom(t, cfg, tarGz(t, root))
	st, err := Apply(cfg, rel, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Deadline.IsZero() {
		t.Errorf("a deadline before the new version runs: %v", st.Deadline)
	}
	// Installed an hour ago, restarted only now.
	st.StartedAt = time.Now().Add(-time.Hour)
	writeState(cfg, st)
	revert, got, err := NoteBoot(cfg)
	if err != nil || revert {
		t.Fatalf("a late first start reverted: %v %v", revert, err)
	}
	if d := time.Until(got.Deadline); d < 9*time.Minute || d > 10*time.Minute {
		t.Errorf("the window after the first start: %v", d)
	}
	if again, _ := ReadState(cfg); !again.Deadline.Equal(got.Deadline) {
		t.Errorf("the deadline was not kept: %v", again.Deadline)
	}
}

func TestATarballCannotWriteOutsideTheStagingDirectory(t *testing.T) {
	/* "../../etc/passwd" is a path a tar file may contain, and a release
	 * is somebody else's data even when they uploaded it themselves.
	 */
	cfg := testConfig(t)
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "payload"), 0o755)
	os.WriteFile(filepath.Join(dir, "payload", "x"), []byte("x"), 0o644)
	out := filepath.Join(t.TempDir(), "evil.tar.gz")
	if err := runTarTransform(out, dir, "payload", "../../escaped"); err != nil {
		t.Skip("tar cannot build that here")
	}
	if _, err := stageFrom(t, cfg, out); err == nil {
		t.Fatal("a tarball with a path outside the directory was accepted")
	}
}

/* A release from scripts/release.sh, when one has been built.
 *
 * The fixtures above prove the code is self-consistent; this proves it
 * understands what the release script actually writes -- 46MB, ten
 * binaries, 44 files, a manifest generated by sha256sum rather than by
 * this package.
 *
 * Skipped when no tarball is named, because building one takes five
 * minutes and `make check` should not.
 */
func TestARealReleaseStagesAndApplies(t *testing.T) {
	tarball := os.Getenv("PANEL_REAL_RELEASE")
	if tarball == "" {
		t.Skip("set PANEL_REAL_RELEASE to a tarball from scripts/release.sh")
	}
	cfg := testConfig(t)
	rel, err := stageFrom(t, cfg, tarball)
	if err != nil {
		t.Fatalf("a real release was refused: %v", err)
	}
	t.Logf("version %s, %d binaries, %d files", rel.Version, len(rel.Binaries), rel.Files)
	if len(rel.Binaries) < 10 {
		t.Fatalf("expected ten binaries, got %d: %v", len(rel.Binaries), rel.Binaries)
	}
	if _, err := Apply(cfg, rel, time.Minute); err != nil {
		t.Fatalf("applying a real release: %v", err)
	}
	fi, err := os.Stat(filepath.Join(cfg.SbinDir, "panel-api"))
	if err != nil || fi.Size() < 1_000_000 {
		t.Fatalf("panel-api was not installed: %v", err)
	}
	if err := Revert(cfg); err != nil {
		t.Fatalf("reverting a real release: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(cfg.SbinDir, "panel-api")); string(b) != "old" {
		t.Fatal("the previous binary did not come back")
	}
}

func TestAWebOnlyReleaseNeedsNoRestart(t *testing.T) {
	/* The case worth getting right: most releases change only the served
	 * tree, and panel-api reads that from disk per request. Telling
	 * somebody to restart for a CSS change would be telling them to drop
	 * every connection for nothing.
	 */
	cfg := testConfig(t)
	// The installed binary and the release's are identical.
	os.WriteFile(filepath.Join(cfg.SbinDir, "panel-api"), []byte("same"), 0o755)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "same"})
	rel, err := stageFrom(t, cfg, tarGz(t, root))
	if err != nil {
		t.Fatal(err)
	}
	p, err := PlanFor(cfg, rel)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Restart) != 0 || p.Full {
		t.Fatalf("a web-only release wants restarts: %+v", p)
	}
	if !p.WebOnly {
		t.Fatalf("it was not recognised as web-only: %+v", p)
	}
}

func TestOneChangedModuleRestartsOnlyThatModule(t *testing.T) {
	cfg := testConfig(t)
	os.WriteFile(filepath.Join(cfg.SbinDir, "panel-api"), []byte("same"), 0o755)
	os.WriteFile(filepath.Join(cfg.SbinDir, "panel-mod-dns-linux"), []byte("old"), 0o755)
	os.WriteFile(filepath.Join(cfg.SbinDir, "panel-mod-fw-linux"), []byte("same"), 0o755)

	root := makeRelease(t, "2.0.0", map[string]string{
		"panel-api":           "same",
		"panel-mod-dns-linux": "new",
		"panel-mod-fw-linux":  "same",
	})
	rel, err := stageFrom(t, cfg, tarGz(t, root))
	if err != nil {
		t.Fatal(err)
	}
	p, _ := PlanFor(cfg, rel)
	if len(p.Restart) != 1 || p.Restart[0] != "panel-mod-dns-linux" {
		t.Fatalf("expected only the dns module to restart, got %v", p.Restart)
	}
	if p.Full {
		t.Fatal("one module should not mean a full restart")
	}
}

func TestAChangedMasterMeansEverything(t *testing.T) {
	// The master supervises the rest, so replacing it takes them with it.
	// Naming the others as well would be noise.
	cfg := testConfig(t)
	os.WriteFile(filepath.Join(cfg.SbinDir, "panel-masterd"), []byte("old"), 0o755)
	root := makeRelease(t, "2.0.0", map[string]string{
		"panel-masterd": "new", "panel-api": "new",
	})
	rel, err := stageFrom(t, cfg, tarGz(t, root))
	if err != nil {
		t.Fatal(err)
	}
	p, _ := PlanFor(cfg, rel)
	if !p.Full {
		t.Fatal("a changed master must mean a full restart")
	}
	if len(p.Restart) != 0 {
		t.Fatalf("with a full restart the individual list should be empty, got %v", p.Restart)
	}
}

func TestAnIdenticalReleaseChangesNothing(t *testing.T) {
	// Reinstalling the same release should say so rather than restarting
	// things for no reason.
	cfg := testConfig(t)
	os.WriteFile(filepath.Join(cfg.SbinDir, "panel-api"), []byte("same"), 0o755)
	os.WriteFile(filepath.Join(cfg.ShareDir, "web", "app.js"), []byte("// 2.0.0"), 0o644)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "same"})
	rel, err := stageFrom(t, cfg, tarGz(t, root))
	if err != nil {
		t.Fatal(err)
	}
	p, _ := PlanFor(cfg, rel)
	if len(p.Changed) != 0 {
		t.Fatalf("an identical release reported changes: %v", p.Changed)
	}
	if len(p.Restart) != 0 || p.Full {
		t.Fatalf("an identical release wants restarts: %+v", p)
	}
}

func TestInstallingClearsTheStagedCopy(t *testing.T) {
	/* Leaving it meant `state` went on reporting a release "ready to
	 * install" after it had been installed -- so confirming an upgrade
	 * returned the page to offering the same one again, for ever. It also
	 * left 47MB on an appliance disk for no reason.
	 */
	cfg := testConfig(t)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "new"})
	rel, err := stageFrom(t, cfg, tarGz(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Staged(cfg); err != nil {
		t.Fatal("the release should be staged before it is applied")
	}
	if _, err := Apply(cfg, rel, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := Staged(cfg); err == nil {
		t.Fatal("the staged copy survived installation, so the page would " +
			"keep offering it")
	}
}

func TestDiscardThrowsAwayAnUploadWithoutInstallingIt(t *testing.T) {
	// For somebody who uploaded the wrong file, and for a release that
	// turns out to change nothing.
	cfg := testConfig(t)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "new"})
	if _, err := stageFrom(t, cfg, tarGz(t, root)); err != nil {
		t.Fatal(err)
	}
	if err := Discard(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := Staged(cfg); err == nil {
		t.Fatal("the release is still staged after being discarded")
	}
	// And nothing was installed by discarding.
	if b, _ := os.ReadFile(filepath.Join(cfg.SbinDir, "panel-api")); string(b) != "old" {
		t.Fatal("discarding installed something")
	}
}

func TestTheShareTreeLandsWhereTheInstallerPutsIt(t *testing.T) {
	/* A release's share/ holds web/ and modules/ side by side, and
	 * install.sh copies it to <prefix>/share/panel. An upgrade must put
	 * it in the same place.
	 *
	 * Pointing ShareDir at web_dir instead copied it one level too deep:
	 * web/ ended up containing web/ and modules/, and the panel served a
	 * directory listing of them where the interface should be. That
	 * shipped, and the symptom was a browser showing two links and
	 * nothing else.
	 *
	 * So this asserts the shape rather than the copy: after an upgrade,
	 * <share>/web/app.js is a file and <share>/web/web does not exist.
	 */
	dir := t.TempDir()
	share := filepath.Join(dir, "share", "panel")
	cfg := Config{
		SbinDir:  filepath.Join(dir, "sbin"),
		ShareDir: share,
		WorkDir:  filepath.Join(dir, "work"),
		Version:  "1.0.0",
	}
	os.MkdirAll(cfg.SbinDir, 0o755)
	os.MkdirAll(filepath.Join(share, "web"), 0o755)
	os.MkdirAll(filepath.Join(share, "modules", "dns"), 0o755)
	os.WriteFile(filepath.Join(cfg.SbinDir, "panel-api"), []byte("old"), 0o755)
	os.WriteFile(filepath.Join(share, "web", "app.js"), []byte("// old"), 0o644)

	/* A release shaped like a real one: share/web and share/modules. */
	root := filepath.Join(t.TempDir(), "panel-2.0.0")
	os.MkdirAll(filepath.Join(root, "bin"), 0o755)
	os.MkdirAll(filepath.Join(root, "share", "web"), 0o755)
	os.MkdirAll(filepath.Join(root, "share", "modules", "dns"), 0o755)
	os.WriteFile(filepath.Join(root, "bin", "panel-api"), []byte("new"), 0o755)
	os.WriteFile(filepath.Join(root, "share", "web", "app.js"), []byte("// new"), 0o644)
	os.WriteFile(filepath.Join(root, "share", "modules", "dns", "module.json"), []byte("{}"), 0o644)
	os.WriteFile(filepath.Join(root, "install.sh"), []byte("#!/bin/sh\n"), 0o755)
	var lines []string
	filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		sum, _ := sha256File(p)
		lines = append(lines, sum+"  ./"+rel)
		return nil
	})
	os.WriteFile(filepath.Join(root, "MANIFEST.sha256"),
		[]byte(strings.Join(lines, "\n")+"\n"), 0o644)

	rel := &Release{Root: root, Version: "2.0.0", Binaries: []string{"panel-api"}}
	if _, err := Apply(cfg, rel, time.Minute); err != nil {
		t.Fatal(err)
	}

	if b, err := os.ReadFile(filepath.Join(share, "web", "app.js")); err != nil {
		t.Fatalf("the interface is not where the panel serves it from: %v", err)
	} else if string(b) != "// new" {
		t.Fatalf("the interface was not replaced: %q", b)
	}
	if _, err := os.Stat(filepath.Join(share, "web", "web")); err == nil {
		t.Fatal("the share tree was copied one level too deep: <share>/web/web exists")
	}
	if _, err := os.Stat(filepath.Join(share, "modules", "dns", "module.json")); err != nil {
		t.Fatalf("the modules did not land beside the interface: %v", err)
	}
}

func TestRevertingAfterConfirmingIsNotAnError(t *testing.T) {
	/* Rolling back a version that was confirmed and has been running for
	 * a week -- "at any point we can still do a rollback".
	 *
	 * Revert ends by removing the marker, and Confirm removed it already,
	 * so os.Remove returns ENOENT and Revert reports failure HAVING
	 * ALREADY RESTORED THE FILES. The worst shape of error: the caller is
	 * told it did not work, the page says so, and the machine is
	 * nevertheless running the old version.
	 */
	cfg := testConfig(t)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "new"})
	rel, _ := stageFrom(t, cfg, tarGz(t, root))
	if _, err := Apply(cfg, rel, 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := Confirm(cfg); err != nil {
		t.Fatal(err)
	}

	if err := Revert(cfg); err != nil {
		t.Fatalf("reverting a confirmed upgrade reported an error: %v", err)
	}
	got, _ := os.ReadFile(filepath.Join(cfg.SbinDir, "panel-api"))
	if string(got) != "old" {
		t.Fatalf("the old binary was not put back: %q", got)
	}
}

func TestRollBackSwapsSoItCanBeUndone(t *testing.T) {
	/* The reason for rolling back is usually a SUSPICION, and a suspicion
	 * that turns out wrong should not cost the newer version. So going
	 * back saves what was running, and going forward again is the same
	 * operation in the other direction.
	 */
	cfg := testConfig(t)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "new"})
	rel, _ := stageFrom(t, cfg, tarGz(t, root))
	if _, err := Apply(cfg, rel, 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	Confirm(cfg)

	if _, err := RollBack(cfg); err != nil {
		t.Fatalf("rolling back: %v", err)
	}
	got, _ := os.ReadFile(filepath.Join(cfg.SbinDir, "panel-api"))
	if string(got) != "old" {
		t.Fatalf("after rolling back the binary is %q", got)
	}
	// And what we left is now what we would go back to.
	kept, err := os.ReadFile(filepath.Join(cfg.previousPath(), "bin", "panel-api"))
	if err != nil || string(kept) != "new" {
		t.Fatalf("the version rolled back FROM was not saved: %q %v", kept, err)
	}

	// Forward again.
	if _, err := RollBack(cfg); err != nil {
		t.Fatalf("rolling forward again: %v", err)
	}
	got, _ = os.ReadFile(filepath.Join(cfg.SbinDir, "panel-api"))
	if string(got) != "new" {
		t.Fatalf("rolling back twice did not return to the newer version: %q", got)
	}
}

func TestRollBackWithNothingSavedSaysSo(t *testing.T) {
	cfg := testConfig(t)
	if _, err := RollBack(cfg); err == nil {
		t.Fatal("rolling back with no saved version reported success")
	}
}

func TestAFailedRollBackLeavesTheSavedVersionIntact(t *testing.T) {
	/* The saved copy is moved aside before the running one is written over
	 * it. If anything fails in between, it must go back -- otherwise a
	 * failed rollback costs the ability to roll back at all, which is the
	 * one thing this feature exists to guarantee.
	 */
	cfg := testConfig(t)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "new"})
	rel, _ := stageFrom(t, cfg, tarGz(t, root))
	Apply(cfg, rel, 10*time.Minute)
	Confirm(cfg)

	/* The failure is injected by removing the saved bin directory rather
	 * than by making it unreadable: these tests run as root in CI, where
	 * chmod 000 stops nothing and the "failure" quietly succeeds. A test
	 * that cannot fail is the thing this project keeps finding. */
	binDir := filepath.Join(cfg.previousPath(), "bin")
	shareKeep := filepath.Join(cfg.previousPath(), "share")
	if _, err := os.Stat(shareKeep); err != nil {
		t.Fatalf("the saved share tree is missing before the test starts: %v", err)
	}
	if err := os.RemoveAll(binDir); err != nil {
		t.Fatal(err)
	}

	if _, err := RollBack(cfg); err == nil {
		t.Fatal("a rollback with no saved binaries reported success")
	}
	/* What matters is that the saved copy is back where a later rollback
	 * will look for it, rather than still moved aside under .rollback. */
	if _, err := os.Stat(shareKeep); err != nil {
		t.Fatalf("the saved version was left moved aside by a failed "+
			"rollback, so nothing can roll back now: %v", err)
	}
	if _, err := os.Stat(cfg.previousPath() + ".rollback"); err == nil {
		t.Fatal("the held copy was left behind instead of being put back")
	}
}

func TestPreviousVersionIsEmptyWithNothingSaved(t *testing.T) {
	cfg := testConfig(t)
	if v := PreviousVersion(cfg); v != "" {
		t.Fatalf("reported %q as available to roll back to", v)
	}
}

/* A release built for another architecture must be refused before it is
 * installed, not discovered after the panel fails to come back.
 *
 * Every other check passes on such a release: the files are present, the
 * manifest matches, the version reads correctly. The only thing wrong is
 * that the programs cannot run on this machine, and the release is the only
 * thing that knows what it was built for.
 */
func TestAReleaseForAnotherArchitectureIsRefused(t *testing.T) {
	cfg := testConfig(t)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "new"})
	writeArchAndRemanifest(t, root, "s390x")

	_, err := stageFrom(t, cfg, tarGz(t, root))
	if err == nil {
		t.Fatal("a release for another architecture was accepted")
	}
	if !strings.Contains(err.Error(), "s390x") ||
		!strings.Contains(err.Error(), runtime.GOARCH) {
		t.Errorf("the refusal should name both architectures: %v", err)
	}
	if !strings.Contains(err.Error(), "Nothing has been installed") {
		t.Errorf("the refusal should say nothing was installed: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(cfg.SbinDir, "panel-api"))
	if string(b) != "old" {
		t.Error("the live binary was replaced by a release that was refused")
	}
}

func TestAReleaseForThisArchitectureIsAccepted(t *testing.T) {
	cfg := testConfig(t)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "new"})
	writeArchAndRemanifest(t, root, runtime.GOARCH)

	if _, err := stageFrom(t, cfg, tarGz(t, root)); err != nil {
		t.Fatalf("a release for this machine was refused: %v", err)
	}
}

/* No ARCH file at all is allowed, and this is deliberate.
 *
 * Every release before 1.73.3 lacks it, and rolling back by uploading an
 * older tarball is a real recovery path. Refusing those to guard against a
 * mistake would break the recovery to prevent the error -- the wrong trade.
 * Absent means unknown, and unknown is not the same as wrong.
 */
func TestAReleaseWithNoArchFileIsStillAccepted(t *testing.T) {
	cfg := testConfig(t)
	root := makeRelease(t, "2.0.0", map[string]string{"panel-api": "new"})
	if _, err := os.Stat(filepath.Join(root, "ARCH")); err == nil {
		t.Fatal("the fixture should not carry an ARCH file")
	}
	if _, err := stageFrom(t, cfg, tarGz(t, root)); err != nil {
		t.Fatalf("an older release without ARCH was refused: %v", err)
	}
}

// Writes ARCH and rebuilds the manifest, because the manifest covers every
// file and a release whose manifest is stale fails the wrong check.
func writeArchAndRemanifest(t *testing.T, root, arch string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "ARCH"), []byte(arch+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var lines []string
	filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() || filepath.Base(p) == "MANIFEST.sha256" {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		sum, err := sha256File(p)
		if err != nil {
			t.Fatal(err)
		}
		lines = append(lines, sum+"  ./"+rel)
		return nil
	})
	if err := os.WriteFile(filepath.Join(root, "MANIFEST.sha256"),
		[]byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

/* A disk gone read-only (1.165.0, decision 279): the kernel does this to a
 * failing SD card, and an upgrade that started on one stopped halfway.
 * Now each place it writes is tried first; refused, nothing is changed --
 * no copy kept, no marker, the binaries and the staged release as they
 * were. Real read-only mounts, so it needs root. */
func TestAReadOnlyDiskStopsAnUpgradeBeforeItStarts(t *testing.T) {
	readOnly := func(t *testing.T, dir string) {
		t.Helper()
		if out, err := exec.Command("mount", "--bind", dir, dir).CombinedOutput(); err != nil {
			t.Skipf("cannot mount here: %v %s", err, out)
		}
		t.Cleanup(func() { exec.Command("umount", dir).Run() })
		if out, err := exec.Command("mount", "-o", "remount,bind,ro", dir).CombinedOutput(); err != nil {
			t.Fatalf("remount read-only: %v %s", err, out)
		}
	}
	for _, which := range []string{"sbin", "share", "work"} {
		t.Run(which, func(t *testing.T) {
			cfg := testConfig(t)
			rel, err := stageFrom(t, cfg, tarGz(t, makeRelease(t, "2.0.0", map[string]string{"panel-api": "new"})))
			if err != nil {
				t.Fatal(err)
			}
			dir := map[string]string{"sbin": cfg.SbinDir, "share": cfg.ShareDir, "work": cfg.WorkDir}[which]
			readOnly(t, dir)
			_, err = Apply(cfg, rel, 10*time.Minute)
			if !errors.Is(err, ErrReadOnly) || !strings.Contains(err.Error(), dir+": ") ||
				!strings.Contains(err.Error(), "nothing was changed. This is usually a failing SD card or disk") {
				t.Fatalf("not refused as a read-only disk: %v", err)
			}
			if got, _ := os.ReadFile(filepath.Join(cfg.SbinDir, "panel-api")); string(got) != "old" {
				t.Errorf("a binary replaced: %q", got)
			}
			if _, err := os.Stat(cfg.markerPath()); !os.IsNotExist(err) {
				t.Errorf("the marker written: %v", err)
			}
			if _, err := os.Stat(cfg.previousPath()); !os.IsNotExist(err) {
				t.Errorf("a copy kept: %v", err)
			}
			if _, err := os.Stat(cfg.stagePath()); err != nil {
				t.Errorf("the staged release gone: %v", err)
			}
			if leftovers, _ := filepath.Glob(filepath.Join(dir, ".panel-write-check-*")); len(leftovers) != 0 {
				t.Errorf("the check left %v", leftovers)
			}
			if _, err := RollBack(cfg); !errors.Is(err, ErrReadOnly) {
				t.Errorf("a rollback on it: %v", err)
			}
			if which == "work" {
				if _, err := stageFrom(t, cfg, tarGz(t, makeRelease(t, "3.0.0", map[string]string{"panel-api": "newer"}))); !errors.Is(err, ErrReadOnly) {
					t.Errorf("staging on it: %v", err)
				}
			}
		})
	}
	// And on a writable machine, the check leaves nothing behind.
	cfg := testConfig(t)
	if err := Writable(cfg); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{cfg.SbinDir, cfg.ShareDir, cfg.WorkDir} {
		if leftovers, _ := filepath.Glob(filepath.Join(dir, ".panel-write-check-*")); len(leftovers) != 0 {
			t.Errorf("the check left %v", leftovers)
		}
	}
}

func TestStorageProblemWords(t *testing.T) {
	if err := storageProblem("/x", syscall.EIO); !errors.Is(err, ErrReadOnly) || !strings.Contains(err.Error(), "(/x: input/output error): nothing was changed") {
		t.Errorf("EIO: %v", err)
	}
	if err := storageProblem("/x", &os.PathError{Op: "open", Path: "/x/y", Err: syscall.EROFS}); !errors.Is(err, ErrReadOnly) {
		t.Errorf("EROFS: %v", err)
	}
	other := storageProblem("/x", syscall.ENOSPC)
	if errors.Is(other, ErrReadOnly) || other.Error() != "/x cannot be written to, so nothing was changed: no space left on device" || !errors.Is(other, syscall.ENOSPC) {
		t.Errorf("another: %v", other)
	}
	cfg := testConfig(t)
	cfg.SbinDir = filepath.Join(cfg.SbinDir, "gone")
	if err := Writable(cfg); err == nil || !strings.Contains(err.Error(), "gone cannot be written to") {
		t.Errorf("a place that is not there: %v", err)
	}
}
