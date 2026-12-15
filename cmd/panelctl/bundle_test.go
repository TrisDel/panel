package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/pkgbundle"
)

// A fake mirror: InRelease listing a Packages.gz, and the .debs it names.
func fakeMirror(t *testing.T, corruptDeb bool) *httptest.Server {
	t.Helper()
	debs := map[string]string{
		"pool/main/w/wireguard/wireguard-tools_1.0_arm64.deb": "WG-DEB",
		"pool/main/libm/libmnl/libmnl0_1.0_arm64.deb":         "MNL-DEB",
	}
	var pk strings.Builder
	for _, s := range []struct{ name, file, deps string }{
		{"wireguard-tools", "pool/main/w/wireguard/wireguard-tools_1.0_arm64.deb", "libc6, libmnl0"},
		{"libmnl0", "pool/main/libm/libmnl/libmnl0_1.0_arm64.deb", ""},
	} {
		fmt.Fprintf(&pk, "Package: %s\nVersion: 1.0\nFilename: %s\nSHA256: %s\n", s.name, s.file, sum([]byte(debs[s.file])))
		if s.deps != "" {
			fmt.Fprintf(&pk, "Depends: %s\n", s.deps)
		}
		pk.WriteString("\n")
	}
	pk.WriteString("Package: libc6\nVersion: 2.41\nPriority: required\n\n")
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	w.Write([]byte(pk.String()))
	w.Close()
	inrelease := fmt.Sprintf("-----BEGIN PGP SIGNED MESSAGE-----\nSuite: trixie\nSHA256:\n %s %d main/binary-arm64/Packages.gz\n-----BEGIN PGP SIGNATURE-----\n",
		sum(gz.Bytes()), gz.Len())
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/debian/")
		switch {
		case p == "dists/trixie/InRelease":
			io.WriteString(w, inrelease)
		case p == "dists/trixie/main/binary-arm64/Packages.gz":
			w.Write(gz.Bytes())
		case debs[p] != "":
			b := debs[p]
			if corruptDeb {
				b += "X"
			}
			io.WriteString(w, b)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestABundleIsMadeFromWhatTheMirrorPublished(t *testing.T) {
	srv := fakeMirror(t, false)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "vpn.bundle.tar.gz")
	o := bundleOpts{module: "vpn", suite: "trixie", arch: "arm64", mirror: srv.URL + "/debian",
		components: []string{"main"}, packages: []string{"wireguard-tools"}, out: out}
	if err := makeBundle(o, srv.Client(), io.Discard); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(out)
	defer f.Close()
	dir := filepath.Join(t.TempDir(), "x")
	meta, err := pkgbundle.Extract(f, dir)
	if err != nil {
		t.Fatalf("the bundle made does not open: %v", err)
	}
	if err := meta.For("vpn", []string{"wireguard-tools"}, "arm64", "trixie"); err != nil {
		t.Error(err)
	}
	for _, p := range []string{"repo/dists/trixie/InRelease", "repo/dists/trixie/main/binary-arm64/Packages.gz",
		"repo/pool/main/w/wireguard/wireguard-tools_1.0_arm64.deb", "repo/pool/main/libm/libmnl/libmnl0_1.0_arm64.deb"} {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Errorf("the bundle lacks %s", p)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "repo/pool/main/g/glibc")); err == nil {
		t.Error("the base system's libc6 was carried")
	}
}

func TestADownloadThatDoesNotMatchTheIndexIsRefused(t *testing.T) {
	srv := fakeMirror(t, true)
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "vpn.bundle.tar.gz")
	o := bundleOpts{module: "vpn", suite: "trixie", arch: "arm64", mirror: srv.URL + "/debian",
		components: []string{"main"}, packages: []string{"wireguard-tools"}, out: out}
	if err := makeBundle(o, srv.Client(), io.Discard); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("a corrupted download was bundled: %v", err)
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("a bundle was written anyway")
	}
}
