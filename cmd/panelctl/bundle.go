package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"strings"
	"time"

	"panel/internal/conf"
	"panel/internal/modreg"
	"panel/internal/pkgbundle"
)

/* panelctl bundle make (1.94.0): a module's packages, for a device with no
 * internet.
 *
 * Run on any machine that can reach a Debian mirror -- another panel, a
 * laptop -- for the device the bundle is FOR: its Debian release and its
 * architecture. The result is uploaded on that device's Modules page
 * ("Install from a bundle file").
 *
 * It copies what Debian published and signs nothing: InRelease as Debian
 * signed it, the Packages index InRelease lists, and the .deb files the
 * module needs with what they depend on. The device installing it checks
 * all of that against its own copy of Debian's keys, through apt. The
 * hashes are checked here as well, so a bad download is caught where it
 * can be retried rather than on the device.
 */

type bundleOpts struct {
	module, suite, arch, mirror, out string
	components, packages             []string
}

func bundleCmd(confPath string, args []string) error {
	if len(args) == 0 || args[0] != "make" {
		return errors.New("usage: panelctl bundle make -module <id> -suite <codename> -arch <arch> [-o file]")
	}
	fs := flag.NewFlagSet("bundle make", flag.ContinueOnError)
	var o bundleOpts
	var comps, pkgs string
	fs.StringVar(&o.module, "module", "", "the module the bundle is for (vpn, ...)")
	fs.StringVar(&o.suite, "suite", "", "the Debian release of the device it is for: trixie, bookworm, ...")
	fs.StringVar(&o.arch, "arch", "", "the device's architecture: arm64, amd64, ...")
	fs.StringVar(&o.mirror, "mirror", "https://deb.debian.org/debian", "the Debian mirror to copy from")
	fs.StringVar(&comps, "components", "main", "archive components, comma-separated")
	fs.StringVar(&pkgs, "packages", "", "the module's packages (default: read from its manifest)")
	fs.StringVar(&o.out, "o", "", "the file to write (default: <module>-<suite>-<arch>.bundle.tar.gz)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if o.module == "" || o.suite == "" || o.arch == "" {
		return errors.New("say which module, and the device's Debian release and architecture: " +
			"-module vpn -suite trixie -arch arm64")
	}
	o.components = splitComma(comps)
	o.packages = splitComma(pkgs)
	if len(o.packages) == 0 {
		dir := "/usr/local/share/panel/modules"
		if c, err := conf.Load(confPath); err == nil {
			dir = c.Str("module_dir", dir)
		}
		found, _ := modreg.Discover(dir)
		for _, m := range found {
			if m.ID == o.module {
				o.packages = m.Packages
			}
		}
		if len(o.packages) == 0 {
			return fmt.Errorf("no manifest for %s in %s says which packages it needs; pass -packages", o.module, dir)
		}
	}
	if o.out == "" {
		o.out = fmt.Sprintf("%s-%s-%s.bundle.tar.gz", o.module, o.suite, o.arch)
	}
	return makeBundle(o, http.DefaultClient, os.Stdout)
}

func splitComma(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func fetch(client *http.Client, url string) ([]byte, error) {
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<30))
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func makeBundle(o bundleOpts, client *http.Client, log io.Writer) error {
	mirror := strings.TrimRight(o.mirror, "/")
	meta := pkgbundle.Meta{Format: pkgbundle.Format, Module: o.module, Packages: o.packages,
		Suite: o.suite, Components: o.components, Arch: o.arch, Origin: mirror,
		Made: time.Now().UTC().Format(time.RFC3339)}
	if err := meta.Check(); err != nil {
		return err
	}
	fmt.Fprintf(log, "reading %s %s for %s\n", mirror, o.suite, o.arch)
	inrelease, err := fetch(client, mirror+"/dists/"+o.suite+"/InRelease")
	if err != nil {
		return err
	}
	hashes := map[string]pkgbundle.IndexFile{}
	for _, h := range pkgbundle.ReleaseHashes(string(inrelease)) {
		hashes[h.Path] = h
	}
	files := map[string][]byte{"repo/dists/" + o.suite + "/InRelease": inrelease}
	var index []pkgbundle.Stanza
	for _, comp := range o.components {
		base := comp + "/binary-" + o.arch + "/Packages"
		var got bool
		for _, ext := range []string{".xz", ".gz"} {
			h, ok := hashes[base+ext]
			if !ok {
				continue
			}
			b, err := fetch(client, mirror+"/dists/"+o.suite+"/"+base+ext)
			if err != nil {
				return err
			}
			if sum(b) != h.SHA256 {
				return fmt.Errorf("%s does not match the hash in InRelease; try again or another mirror", base+ext)
			}
			plain, err := decompress(ext, b)
			if err != nil {
				return err
			}
			st, err := pkgbundle.ParseStanzas(bytes.NewReader(plain))
			if err != nil {
				return err
			}
			index = append(index, st...)
			files["repo/dists/"+o.suite+"/"+base+ext] = b
			got = true
			break
		}
		if !got {
			return fmt.Errorf("the mirror has no package index for %s/%s in %s", comp, o.arch, o.suite)
		}
	}
	chosen, err := pkgbundle.Closure(index, o.packages)
	if err != nil {
		return err
	}
	var total int
	for _, s := range chosen {
		name := path.Clean(s["Filename"])
		if name == "" || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "..") {
			return fmt.Errorf("%s has no usable Filename in the index", s["Package"])
		}
		fmt.Fprintf(log, "  %s %s\n", s["Package"], s["Version"])
		b, err := fetch(client, mirror+"/"+name)
		if err != nil {
			return err
		}
		if sum(b) != s["SHA256"] {
			return fmt.Errorf("%s does not match the index; try again or another mirror", name)
		}
		files["repo/"+name] = b
		total += len(b)
	}
	mb, _ := json.MarshalIndent(meta, "", "  ")
	files["bundle.json"] = mb
	if err := writeBundle(o.out, files); err != nil {
		return err
	}
	fmt.Fprintf(log, "wrote %s: %d package(s), %.1f MB\n", o.out, len(chosen), float64(total)/(1<<20))
	return nil
}

func decompress(ext string, b []byte) ([]byte, error) {
	switch ext {
	case ".gz":
		r, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		return io.ReadAll(r)
	case ".xz":
		cmd := exec.Command("xz", "-dc")
		cmd.Stdin = bytes.NewReader(b)
		out, err := cmd.Output()
		if err != nil {
			return nil, errors.New("xz is needed to read the index (install xz-utils)")
		}
		return out, nil
	}
	return b, nil
}

func writeBundle(out string, files map[string][]byte) error {
	f, err := os.Create(out + ".part")
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	// bundle.json first, so a reader finds what it is before the rest.
	names := []string{"bundle.json"}
	for n := range files {
		if n != "bundle.json" {
			names = append(names, n)
		}
	}
	for _, n := range names {
		b := files[n]
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(b)),
			Typeflag: tar.TypeReg, ModTime: time.Now()}); err != nil {
			return err
		}
		if _, err := tw.Write(b); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(out+".part", out)
}
