/* Package pkgbundle is a module's packages for a machine with no internet
 * (design/appliances.md, "Bundles"; decided with the operator at 1.93.2).
 *
 * A bundle is a small Debian mirror, as Debian published it:
 *
 *	bundle.json                                  what it is for
 *	repo/dists/<suite>/InRelease                 Debian's signed index
 *	repo/dists/<suite>/<comp>/binary-<arch>/Packages.xz
 *	repo/pool/...                                the .deb files
 *
 * NOTHING HERE DECIDES WHETHER A BUNDLE IS GENUINE. apt does, when the
 * broker installs from it with `signed-by` the Debian archive keyring: it
 * checks InRelease's signature, the Packages index against InRelease, and
 * every .deb against the index -- and refuses on any mismatch (tested with
 * a throwaway key: wrong key, a changed .deb, a changed index and a changed
 * InRelease are each refused). This package only unpacks the file safely
 * and checks it is for this module, this machine and this release, so the
 * refusal a person sees is "this bundle is for arm64" rather than an apt
 * error about missing packages.
 */
package pkgbundle

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// Format is the bundle.json version this code writes and reads.
const Format = 1

// Limits on what an upload may unpack to, so a bundle cannot fill the disk
// or the inode table on its way to being refused.
const (
	MaxBytes = 1 << 30 // 1 GiB unpacked
	MaxFiles = 5000
)

// Meta is bundle.json.
type Meta struct {
	Format     int      `json:"format"`
	Module     string   `json:"module"`
	Packages   []string `json:"packages"`
	Suite      string   `json:"suite"`
	Components []string `json:"components"`
	Arch       string   `json:"arch"`
	Origin     string   `json:"origin,omitempty"` // the mirror it was made from
	Made       string   `json:"made,omitempty"`
}

var (
	idRE   = regexp.MustCompile(`^[a-z][a-z0-9_]{1,15}$`)
	wordRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.+_-]{0,63}$`)
	/* Ending in a letter, digit or "+": apt reads a trailing "-" as
	 * "remove this", so "foo-" in an install would remove foo. */
	pkgName = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]*[a-z0-9+]$`)
)

// Check says whether the bundle's own description is well-formed.
func (m Meta) Check() error {
	if m.Format != Format {
		return fmt.Errorf("this bundle is format %d; this panel reads format %d", m.Format, Format)
	}
	if !idRE.MatchString(m.Module) {
		return errors.New("the bundle does not name a module")
	}
	if !wordRE.MatchString(m.Suite) || !wordRE.MatchString(m.Arch) {
		return errors.New("the bundle does not name its Debian release and architecture")
	}
	if len(m.Components) == 0 {
		return errors.New("the bundle names no archive component")
	}
	for _, c := range m.Components {
		if !wordRE.MatchString(c) {
			return fmt.Errorf("%q is not an archive component", c)
		}
	}
	if len(m.Packages) == 0 {
		return errors.New("the bundle names no packages")
	}
	for _, p := range m.Packages {
		if !pkgName.MatchString(p) {
			return fmt.Errorf("%q is not a package name", p)
		}
	}
	return nil
}

// For says whether the bundle fits this module on this machine.
func (m Meta) For(module string, packages []string, arch, suite string) error {
	if m.Module != module {
		return fmt.Errorf("this bundle is for the %s module, not %s", m.Module, module)
	}
	if m.Arch != arch {
		return fmt.Errorf("this bundle is for %s machines and this one is %s", m.Arch, arch)
	}
	if m.Suite != suite {
		return fmt.Errorf("this bundle is for Debian %s and this machine runs %s", m.Suite, suite)
	}
	have := map[string]bool{}
	for _, p := range m.Packages {
		have[p] = true
	}
	for _, p := range packages {
		if !have[p] {
			return fmt.Errorf("this bundle does not carry %s, which the module needs", p)
		}
	}
	return nil
}

/* Extract unpacks a bundle into dir, which must be empty or absent.
 *
 * Refused: anything but regular files and directories (no links of either
 * kind, no devices), any name that is absolute or climbs with "..", and
 * more than MaxBytes or MaxFiles. A bundle is an upload from a browser;
 * the root process unpacking it treats every name in it as hostile. Files
 * are written 0644 and directories 0755 whatever the archive says. */
func Extract(r io.Reader, dir string) (Meta, error) {
	var meta Meta
	gz, err := gzip.NewReader(r)
	if err != nil {
		return meta, errors.New("this is not a bundle (it is not a gzip file)")
	}
	defer gz.Close()
	/* 0755: apt reads a file: source as its own unprivileged user. The
	 * bundle is Debian's public packages; nothing in it is secret. */
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return meta, err
	}
	tr := tar.NewReader(gz)
	var total int64
	files := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return meta, errors.New("the bundle is damaged or cut short")
		}
		name, ok := cleanName(h.Name)
		if !ok {
			return meta, fmt.Errorf("the bundle holds a path that leaves it: %q", h.Name)
		}
		if name == "" {
			continue
		}
		target := filepath.Join(dir, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			/* Counted too (review, 1.94.0): directory headers compress to
			 * almost nothing, and millions of them exhaust the inodes. */
			files++
			if files > MaxFiles {
				return meta, fmt.Errorf("the bundle holds more than %d files", MaxFiles)
			}
			if err := os.MkdirAll(target, 0o755); err != nil {
				return meta, err
			}
			continue
		case tar.TypeReg:
		default:
			return meta, fmt.Errorf("the bundle holds %q, which is not a plain file", h.Name)
		}
		files++
		if files > MaxFiles {
			return meta, fmt.Errorf("the bundle holds more than %d files", MaxFiles)
		}
		/* Not `total+h.Size > MaxBytes`: a Size near MaxInt64 overflows
		 * that sum negative and passes (review, 1.94.0 -- a 20 KB upload
		 * wrote 20 MB before this). */
		if h.Size < 0 || h.Size > MaxBytes-total {
			return meta, fmt.Errorf("the bundle unpacks to more than %d MB", MaxBytes>>20)
		}
		total += h.Size
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return meta, err
		}
		f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return meta, fmt.Errorf("the bundle holds %q twice, or it cannot be written: %v", h.Name, err)
		}
		n, err := io.Copy(f, io.LimitReader(tr, h.Size))
		f.Close()
		if err != nil || n != h.Size {
			return meta, errors.New("the bundle is damaged or cut short")
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "bundle.json"))
	if err != nil {
		return meta, errors.New("this is not a bundle (it has no bundle.json)")
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		return meta, errors.New("the bundle's description is unreadable")
	}
	if err := meta.Check(); err != nil {
		return meta, err
	}
	if _, err := os.Stat(filepath.Join(RepoDir(dir), "dists", meta.Suite, "InRelease")); err != nil {
		return meta, errors.New("the bundle has no signed index (InRelease) for " + meta.Suite)
	}
	return meta, nil
}

// RepoDir is the mirror inside an unpacked bundle.
func RepoDir(dir string) string { return filepath.Join(dir, "repo") }

// cleanName is a tar name as a relative slash path inside the bundle, or
// false if it would leave it.
func cleanName(n string) (string, bool) {
	if n == "" || strings.HasPrefix(n, "/") || strings.Contains(n, "\\") || strings.ContainsRune(n, 0) {
		return "", false
	}
	for _, part := range strings.Split(n, "/") {
		if part == ".." {
			return "", false
		}
	}
	c := path.Clean(n)
	if c == "." {
		return "", true
	}
	if strings.HasPrefix(c, "../") || c == ".." {
		return "", false
	}
	return c, true
}

// SourcesLine is the apt source for an unpacked bundle, trusting only the
// given keyring for it.
func SourcesLine(dir string, m Meta, keyring string) string {
	/* arch=: only the bundle's own architecture. A machine with a
	 * second one (armhf beside arm64, as Raspberry Pi OS can have) would
	 * otherwise ask the bundle for an index it does not carry (1.94.2). */
	return fmt.Sprintf("deb [signed-by=%s arch=%s] file:%s %s %s",
		keyring, m.Arch, RepoDir(dir), m.Suite, strings.Join(m.Components, " "))
}
