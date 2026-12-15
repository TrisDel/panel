package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/broker/proto"
	"panel/internal/pkgbundle"
)

/* A bundle through the REAL apt (1.94.0), the check the fakes cannot make:
 * that installing from a bundle trusts Debian's signature and nothing else.
 *
 * A throwaway key signs a one-package repository, packed as a bundle. The
 * broker's Installer, with real apt-get and dpkg, then:
 *   - installs it when the keyring is the one that signed it;
 *   - refuses it with any other keyring (as a bundle not signed by Debian
 *     is refused on a real machine);
 *   - refuses it when a .deb has been changed after signing;
 *   - refuses a correctly signed index for another release, and one older
 *     than the lists the machine already has (review, 1.94.0);
 *   - removes what it installed.
 *
 * apt runs with its own sandbox on (review, 1.94.0: it had been switched
 * off), so the bundle, its lists and the test's keyrings are all somewhere
 * the _apt user can read -- as on a real machine.
 *
 * It installs and removes a dummy package ("paneltestpkg") on the machine
 * running it, so it runs only with PANEL_REAL_APT=1, as root, with apt-get,
 * dpkg-deb, gpg and xz present. Run at 1.94.0 in the development container
 * (Ubuntu 24.04); CHANGELOG 1.94.0 has the result. */

func TestARealBundleThroughRealApt(t *testing.T) {
	if os.Getenv("PANEL_REAL_APT") != "1" {
		t.Skip("set PANEL_REAL_APT=1 to run against the real apt (installs a dummy package)")
	}
	if os.Getuid() != 0 {
		t.Skip("needs root")
	}
	for _, tool := range []string{"apt-get", "dpkg-deb", "gpg", "xz", "dpkg"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("needs " + tool)
		}
	}
	exec.Command("dpkg", "-r", "paneltestpkg").Run()
	defer exec.Command("dpkg", "-r", "paneltestpkg").Run()

	/* apt set up as on a Raspberry Pi, not as in a container (1.94.2).
	 * Containers turn translations off (docker-no-languages); the Pi asks
	 * for English descriptions, and a desktop or apt-file adds more index
	 * targets. Debian's InRelease lists those files and a bundle does not
	 * carry them -- on the Pi, apt then refused the whole bundle. This
	 * file, sorting after the container's, turns both back on for the
	 * test and is removed after it. */
	machineConf := "/etc/apt/apt.conf.d/zz-panel-realapt-test"
	os.WriteFile(machineConf, []byte(`Acquire::Languages { "en"; };
Acquire::IndexTargets::deb::Contents-deb-paneltest {
	MetaKey "$(COMPONENT)/Contents-$(ARCHITECTURE)";
	ShortDescription "Contents-$(ARCHITECTURE)";
	Description "$(RELEASE)/$(COMPONENT) $(ARCHITECTURE) Contents (deb)";
};
`), 0o644)
	defer os.Remove(machineConf)

	work := readableTempDir(t)
	archOut, _ := exec.Command("dpkg", "--print-architecture").Output()
	arch := strings.TrimSpace(string(archOut))
	const today = "Mon, 28 Sep 2026 10:00:00 UTC"
	repo, keyring := makeSignedRepo(t, work, arch, "testsuite", today)
	otherKeyring := filepath.Join(work, "other.gpg")
	makeKey(t, filepath.Join(work, "gnupg-other"), otherKeyring)
	elsewhere := filepath.Join(work, "elsewhere")
	os.MkdirAll(elsewhere, 0o755)
	otherRelease, otherReleaseKeyring := makeSignedRepo(t, elsewhere, arch, "othersuite", today)

	meta := pkgbundle.Meta{Format: 1, Module: "paneltest", Packages: []string{"paneltestpkg"},
		Suite: "testsuite", Components: []string{"main"}, Arch: arch}

	systemLists := filepath.Join(work, "system-lists")
	os.MkdirAll(systemLists, 0o755)
	run := func(repo, keyring string, tamper bool) (*Job, *Installer, *ModuleGate) {
		root := readableTempDir(t)
		os.WriteFile(filepath.Join(root, "os-release"), []byte("VERSION_CODENAME=testsuite\n"), 0o644)
		gate := NewModuleGate(ModulesConfig{
			StatePath: filepath.Join(root, "modules", "state.json"),
			Modules:   []ModuleInfo{{ID: "paneltest", Name: "Panel test", Packages: []string{"paneltestpkg"}}},
			Logger:    log.New(io.Discard, "", 0),
		})
		spool := filepath.Join(root, "spool", "bundle.tar.gz")
		packBundle(t, repo, meta, spool, tamper)
		in := NewInstaller(InstallConfig{
			StateDir: filepath.Join(root, "modules"), Spool: spool, Keyring: keyring,
			WorkDir: filepath.Join(root, "cache"), SystemLists: systemLists,
			OSRelease: filepath.Join(root, "os-release"), PolicyRcd: filepath.Join(root, "policy-rc.d"),
			Logger: log.New(io.Discard, "", 0),
		}, gate)
		if _, p := in.Install("paneltest", "bundle", proto.Actor{User: "test"}); p != "" {
			t.Fatal(p)
		}
		fx := &installFixture{in: in}
		return fx.wait(t), in, gate
	}
	installed := func() bool {
		out, _ := exec.Command("dpkg-query", "-W", "-f=${Status}", "paneltestpkg").Output()
		return string(out) == "install ok installed"
	}

	if j, _, _ := run(repo, otherKeyring, false); j.State != "failed" || installed() ||
		!strings.Contains(j.Problem, "not signed by Debian") {
		t.Fatalf("a bundle signed by another key: %s %q installed=%v", j.State, j.Problem, installed())
	} else {
		t.Logf("another key: %s", j.Problem)
	}
	if j, _, _ := run(repo, keyring, true); j.State != "failed" || installed() ||
		!strings.Contains(j.Problem, "does not match Debian's signed index") {
		t.Fatalf("a changed .deb: %s %q installed=%v", j.State, j.Problem, installed())
	} else {
		t.Logf("a changed .deb: %s", j.Problem)
	}
	if j, _, _ := run(otherRelease, otherReleaseKeyring, false); j.State != "failed" || installed() ||
		!strings.Contains(j.Problem, "for Debian othersuite") {
		t.Fatalf("a signed index for another release: %s %q installed=%v", j.State, j.Problem, installed())
	} else {
		t.Logf("another release: %s", j.Problem)
	}
	/* The machine has seen a newer index from the same archive (the
	 * Origin makeSignedRepo writes): the bundle is refused as old. */
	newer := "Origin: Panel Test\nCodename: testsuite\nDate: Tue, 29 Sep 2026 10:00:00 UTC\n"
	os.WriteFile(filepath.Join(systemLists, "mirror_dists_testsuite_InRelease"), []byte(newer), 0o644)
	if j, _, _ := run(repo, keyring, false); j.State != "failed" || installed() ||
		!strings.Contains(j.Problem, "older than") {
		t.Fatalf("an old bundle: %s %q installed=%v", j.State, j.Problem, installed())
	} else {
		t.Logf("an old bundle: %s", j.Problem)
	}
	os.Remove(filepath.Join(systemLists, "mirror_dists_testsuite_InRelease"))

	j, in, gate := run(repo, keyring, false)
	if j.State != "done" || !installed() || !gate.Enabled("paneltest") {
		t.Fatalf("the genuine bundle: %s %q installed=%v (%s)", j.State, j.Problem, installed(), stepStates(j))
	}
	if _, p := in.Remove("paneltest", false, proto.Actor{User: "test"}); p != "" {
		t.Fatal(p)
	}
	if j := (&installFixture{in: in}).wait(t); j.State != "done" || installed() {
		t.Fatalf("removal: %s %q installed=%v", j.State, j.Problem, installed())
	}
}

func makeKey(t *testing.T, home, export string) {
	t.Helper()
	os.MkdirAll(home, 0o700)
	gen := exec.Command("gpg", "--batch", "--quiet", "--passphrase", "", "--quick-gen-key",
		"Test Archive <t@example>", "ed25519", "sign", "never")
	gen.Env = append(os.Environ(), "GNUPGHOME="+home)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("gpg: %v %s", err, out)
	}
	ex := exec.Command("gpg", "--batch", "--export")
	ex.Env = append(os.Environ(), "GNUPGHOME="+home)
	b, err := ex.Output()
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(export, b, 0o644)
}

func sha(path string) (string, int64) {
	b, _ := os.ReadFile(path)
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:]), int64(len(b))
}

// readableTempDir is a temporary directory apt's unprivileged user can
// reach: t.TempDir's are 0700.
func readableTempDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "panel-realapt-")
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(d, 0o755)
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// makeSignedRepo builds repo/{dists,pool} for one "all" package, signed,
// published under dists/testsuite with the given Codename and Date.
func makeSignedRepo(t *testing.T, work, arch, codename, date string) (string, string) {
	t.Helper()
	home := filepath.Join(work, "gnupg")
	keyring := filepath.Join(work, "test.gpg")
	makeKey(t, home, keyring)
	pkg := filepath.Join(work, "pkg")
	os.MkdirAll(filepath.Join(pkg, "DEBIAN"), 0o755)
	os.MkdirAll(filepath.Join(pkg, "usr/share/paneltestpkg"), 0o755)
	os.WriteFile(filepath.Join(pkg, "usr/share/paneltestpkg/hello"), []byte("hi\n"), 0o644)
	os.WriteFile(filepath.Join(pkg, "DEBIAN/control"), []byte("Package: paneltestpkg\nVersion: 1.0\n"+
		"Architecture: all\nMaintainer: t <t@example>\nDescription: panel bundle test\n"), 0o644)
	repo := filepath.Join(work, "repo")
	deb := filepath.Join(repo, "pool/main/p/paneltestpkg/paneltestpkg_1.0_all.deb")
	os.MkdirAll(filepath.Dir(deb), 0o755)
	if out, err := exec.Command("dpkg-deb", "--build", "-Zxz", pkg, deb).CombinedOutput(); err != nil {
		t.Fatalf("dpkg-deb: %v %s", err, out)
	}
	h, n := sha(deb)
	bin := filepath.Join(repo, "dists/testsuite/main/binary-"+arch)
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(bin, "Packages"), []byte(fmt.Sprintf("Package: paneltestpkg\nVersion: 1.0\n"+
		"Architecture: all\nMaintainer: t <t@example>\nFilename: pool/main/p/paneltestpkg/paneltestpkg_1.0_all.deb\n"+
		"Size: %d\nSHA256: %s\nDescription: panel bundle test\n\n", n, h)), 0o644)
	exec.Command("xz", "-k", filepath.Join(bin, "Packages")).Run()
	var rel strings.Builder
	fmt.Fprintf(&rel, "Origin: Panel Test\nSuite: testsuite\nCodename: %s\nDate: %s\n"+
		"Architectures: %s\nComponents: main\nSHA256:\n", codename, date, arch)
	for _, f := range []string{"Packages", "Packages.xz"} {
		h, n := sha(filepath.Join(bin, f))
		fmt.Fprintf(&rel, " %s %d main/binary-%s/%s\n", h, n, arch, f)
	}
	/* Listed, as Debian lists them, and not in the bundle: a bundle carries
	 * only what installing needs. */
	notCarried := filepath.Join(work, "not-carried")
	os.WriteFile(notCarried, []byte("Package: paneltestpkg\nDescription-en: panel bundle test\n\n"), 0o644)
	h, n = sha(notCarried)
	fmt.Fprintf(&rel, " %s %d main/i18n/Translation-en\n", h, n)
	fmt.Fprintf(&rel, " %s %d main/Contents-%s\n", h, n, arch)
	relPath := filepath.Join(work, "Release")
	os.WriteFile(relPath, []byte(rel.String()), 0o644)
	sign := exec.Command("gpg", "--batch", "--yes", "--clearsign", "-o",
		filepath.Join(repo, "dists/testsuite/InRelease"), relPath)
	sign.Env = append(os.Environ(), "GNUPGHOME="+home)
	if out, err := sign.CombinedOutput(); err != nil {
		t.Fatalf("sign: %v %s", err, out)
	}
	return repo, keyring
}

// packBundle writes a bundle of repo; tamper changes the .deb after signing.
func packBundle(t *testing.T, repo string, meta pkgbundle.Meta, out string, tamper bool) {
	t.Helper()
	os.MkdirAll(filepath.Dir(out), 0o755)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	mb, _ := json.Marshal(meta)
	tw.WriteHeader(&tar.Header{Name: "bundle.json", Mode: 0o644, Size: int64(len(mb)), Typeflag: tar.TypeReg})
	tw.Write(mb)
	filepath.WalkDir(repo, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(repo, p)
		b, _ := os.ReadFile(p)
		if tamper && strings.HasSuffix(p, ".deb") {
			b = append(b, 'X')
		}
		tw.WriteHeader(&tar.Header{Name: "repo/" + filepath.ToSlash(rel), Mode: 0o644,
			Size: int64(len(b)), Typeflag: tar.TypeReg})
		tw.Write(b)
		return nil
	})
	tw.Close()
	gz.Close()
	os.WriteFile(out, buf.Bytes(), 0o640)
}

var _ = context.Background
