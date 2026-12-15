package pkgbundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type entry struct {
	name string
	body string
	typ  byte
	link string
}

func makeTar(t *testing.T, entries []entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Typeflag: typ, Linkname: e.link}
		if typ != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func goodMeta() string {
	b, _ := json.Marshal(Meta{Format: 1, Module: "vpn", Packages: []string{"wireguard-tools"},
		Suite: "trixie", Components: []string{"main"}, Arch: "arm64"})
	return string(b)
}

func goodEntries() []entry {
	return []entry{
		{name: "bundle.json", body: goodMeta()},
		{name: "repo/dists/trixie/InRelease", body: "-----BEGIN PGP SIGNED MESSAGE-----\n"},
		{name: "repo/pool/main/w/wireguard/wireguard-tools_1_arm64.deb", body: "deb"},
	}
}

func TestAGoodBundleUnpacks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "b")
	m, err := Extract(bytes.NewReader(makeTar(t, goodEntries())), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.For("vpn", []string{"wireguard-tools"}, "arm64", "trixie"); err != nil {
		t.Errorf("a matching bundle is refused: %v", err)
	}
	line := SourcesLine(dir, m, "/usr/share/keyrings/debian-archive-keyring.gpg")
	if !strings.HasPrefix(line, "deb [signed-by=/usr/share/keyrings/debian-archive-keyring.gpg arch=arm64] file:") ||
		!strings.HasSuffix(line, " trixie main") {
		t.Errorf("sources line: %s", line)
	}
}

// Every name in an upload is hostile to the root process unpacking it.
func TestHostileBundlesAreRefused(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	cases := map[string][]entry{
		"climbs out":      append(goodEntries(), entry{name: "../../outside", body: "x"}),
		"climbs mid-path": append(goodEntries(), entry{name: "repo/../../outside", body: "x"}),
		"absolute":        append(goodEntries(), entry{name: "/etc/cron.d/x", body: "x"}),
		"symlink":         append(goodEntries(), entry{name: "repo/link", typ: tar.TypeSymlink, link: "/etc"}),
		"hard link":       append(goodEntries(), entry{name: "repo/hard", typ: tar.TypeLink, link: "/etc/shadow"}),
		"device":          append(goodEntries(), entry{name: "repo/dev", typ: tar.TypeChar}),
		"written twice":   append(goodEntries(), entry{name: "bundle.json", body: goodMeta()}),
		"no description":  goodEntries()[1:],
		"no signed index": {goodEntries()[0], goodEntries()[2]},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "b")
			if _, err := Extract(bytes.NewReader(makeTar(t, entries)), dir); err == nil {
				t.Errorf("accepted")
			}
			if _, err := os.Stat(outside); err == nil {
				t.Fatal("a file was written outside the bundle")
			}
		})
	}
	/* A size that overflows the running total (review, 1.94.0): the
	 * header claims MaxInt64 after one small file, and the stream holds
	 * more than MaxBytes would allow. Written with a raw header so the
	 * tar writer does not refuse to produce it. */
	if _, err := Extract(bytes.NewReader(overflowTar(t)), filepath.Join(t.TempDir(), "b")); err == nil {
		t.Error("a size near MaxInt64 got past the limit")
	}
	many := goodEntries()
	for i := 0; i <= MaxFiles; i++ {
		many = append(many, entry{name: fmt.Sprintf("repo/d%d/", i), typ: tar.TypeDir})
	}
	if _, err := Extract(bytes.NewReader(makeTar(t, many)), filepath.Join(t.TempDir(), "b")); err == nil {
		t.Error("more directories than MaxFiles were created")
	}
	if _, err := Extract(strings.NewReader("not gzip"), filepath.Join(t.TempDir(), "b")); err == nil {
		t.Error("a file that is not gzip was accepted")
	}
}

func TestABundleForSomethingElseIsRefused(t *testing.T) {
	var m Meta
	json.Unmarshal([]byte(goodMeta()), &m)
	for what, err := range map[string]error{
		"module":  m.For("nas", []string{"wireguard-tools"}, "arm64", "trixie"),
		"arch":    m.For("vpn", []string{"wireguard-tools"}, "amd64", "trixie"),
		"suite":   m.For("vpn", []string{"wireguard-tools"}, "arm64", "bookworm"),
		"package": m.For("vpn", []string{"wireguard-tools", "iproute2"}, "arm64", "trixie"),
	} {
		if err == nil {
			t.Errorf("a bundle with the wrong %s was accepted", what)
		}
	}
	for _, name := range []string{"wireguard-tools; rm -rf /", "iproute2-"} {
		bad := m
		bad.Packages = []string{name}
		if bad.Check() == nil {
			t.Errorf("the package name %q was accepted", name)
		}
	}
}

const packagesFixture = `Package: libc6
Version: 2.41
Priority: required
Depends: libgcc-s1

Package: libgcc-s1
Version: 14
Priority: required

Package: wireguard-tools
Version: 1.0.20210914-1
Depends: libc6 (>= 2.38), libmnl0 | libmnl-alt, resolvconf-provider
Recommends: wireguard-modules
Filename: pool/main/w/wireguard/wireguard-tools_1.0_arm64.deb

Package: libmnl0
Version: 1.0.5-2
Depends: libc6:any

Package: openresolv
Version: 3.13
Provides: resolvconf-provider
Depends: dpkg

Package: dpkg
Version: 1.22
Essential: yes
`

func TestTheClosureCarriesWhatIsNeededAndNotTheBase(t *testing.T) {
	idx, err := ParseStanzas(strings.NewReader(packagesFixture))
	if err != nil || len(idx) != 6 {
		t.Fatalf("parsed %d stanzas: %v", len(idx), err)
	}
	got, err := Closure(idx, []string{"wireguard-tools"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range got {
		names = append(names, s["Package"])
	}
	if strings.Join(names, ",") != "libmnl0,openresolv,wireguard-tools" {
		t.Errorf("closure: %v (want the package, its library and the provider; not libc6, dpkg or a recommend)", names)
	}
	if _, err := Closure(idx, []string{"nosuchpackage"}); err == nil {
		t.Error("a missing root was not reported")
	}
}

func TestReleaseHashesAreRead(t *testing.T) {
	in := "Suite: trixie\nSHA256:\n abc 12 main/binary-arm64/Packages.xz\n def 99 main/binary-arm64/Packages\nMD5Sum:\n x 1 y\n"
	h := ReleaseHashes(in)
	if len(h) != 2 || h[0].Path != "main/binary-arm64/Packages.xz" || h[0].Size != 12 {
		t.Errorf("%+v", h)
	}
}

// overflowTar is one small file, then a header whose size is MaxInt64,
// followed by a little data: the check must refuse it from the header.
func overflowTar(t *testing.T) []byte {
	t.Helper()
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	tw.WriteHeader(&tar.Header{Name: "bundle.json", Mode: 0o644, Size: 2, Typeflag: tar.TypeReg})
	tw.Write([]byte("{}"))
	tw.Flush()
	// A hand-built header: ustar, size field in base-256 for MaxInt64.
	h := make([]byte, 512)
	copy(h, "repo/big")
	copy(h[100:], "0000644\x00")
	copy(h[108:], "0000000\x00")
	copy(h[116:], "0000000\x00")
	h[124] = 0x80
	for i := 125; i < 136; i++ {
		h[i] = 0xff
	}
	h[128] = 0x7f
	copy(h[136:], "00000000000\x00")
	h[156] = '0'
	copy(h[257:], "ustar\x0000")
	copy(h[148:], "        ")
	var sum int
	for _, b := range h {
		sum += int(b)
	}
	copy(h[148:], fmt.Sprintf("%06o\x00 ", sum))
	raw.Write(h)
	raw.Write(bytes.Repeat([]byte{0}, 4096))
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	gz.Write(raw.Bytes())
	gz.Close()
	return out.Bytes()
}

func TestReleaseInfoReadsOnlyTheSignedPart(t *testing.T) {
	r := ReleaseInfo("-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\nOrigin: Debian\nLabel: Debian\n" +
		"Suite: stable\nCodename: trixie\nDate: Sat, 06 Sep 2025 09:45:12 UTC\nSHA256:\n Codename: x\n" +
		"-----BEGIN PGP SIGNATURE-----\nCodename: bookworm\nDate: Sun, 01 Jan 2040 00:00:00 UTC\n")
	if r.Origin != "Debian" || r.Codename != "trixie" || r.Date.Format("2006-01-02 15:04") != "2025-09-06 09:45" {
		t.Errorf("%+v", r)
	}
}

// Debian's ordering, as dpkg --compare-versions gives it (review, 1.94.0).
func TestVersionsCompareAsDpkgDoes(t *testing.T) {
	for _, c := range [][2]string{
		{"1.9", "1.10"}, {"1.0~rc1", "1.0"}, {"1.0", "1.0+deb13u1"}, {"1.0-1", "1.0-2"},
		{"9.9", "1:0.1"}, {"1.0-9", "1.0-10"}, {"2.1a", "2.1b"}, {"1.0~~", "1.0~"},
		{"1.0a", "1.0+"}, {"1.2.3-1", "1.2.3-1.1"}, {"0.9-3", "1.0-1"},
	} {
		if CompareVersions(c[0], c[1]) >= 0 || CompareVersions(c[1], c[0]) <= 0 {
			t.Errorf("%s should come before %s", c[0], c[1])
		}
	}
	for _, v := range []string{"1.0", "1:2.3-4", "1.0~rc1", "01.0"} {
		if CompareVersions(v, v) != 0 {
			t.Errorf("%s != itself", v)
		}
	}
	if CompareVersions("1.0", "01.0") != 0 {
		t.Error("leading zeros count")
	}
}

func TestTheSameIndexAlwaysPicksTheSameProvider(t *testing.T) {
	index := []Stanza{
		{"Package": "app", "Version": "1", "Depends": "virtual-thing"},
		{"Package": "zeta", "Version": "1", "Provides": "virtual-thing"},
		{"Package": "alpha", "Version": "1", "Provides": "virtual-thing"},
		{"Package": "mid", "Version": "1", "Provides": "virtual-thing"},
	}
	for i := 0; i < 50; i++ {
		got, err := Closure(index, []string{"app"})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0]["Package"] != "alpha" {
			t.Fatalf("run %d chose %v", i, got)
		}
	}
}

// And against dpkg itself, where it is present.
func TestVersionsAgreeWithDpkg(t *testing.T) {
	if _, err := exec.LookPath("dpkg"); err != nil {
		t.Skip("no dpkg here")
	}
	vs := []string{"1.0", "1.0-1", "1.0~rc1", "1.0+b1", "1:0.9", "1.10", "1.9", "1.0a", "1.0.0",
		"2.36.1-8+deb12u1", "2.36.1-8", "2.41-12", "0.0~git20230101-1", "1.0-1~bpo12+1", "1.0-1.1", "10"}
	for _, a := range vs {
		for _, b := range vs {
			want := 0
			if exec.Command("dpkg", "--compare-versions", a, "lt", b).Run() == nil {
				want = -1
			} else if exec.Command("dpkg", "--compare-versions", a, "gt", b).Run() == nil {
				want = 1
			}
			if got := CompareVersions(a, b); got != want {
				t.Errorf("%s vs %s: %d, dpkg says %d", a, b, got, want)
			}
		}
	}
}

func TestAPackageListedTwiceIsTakenAtItsLaterVersion(t *testing.T) {
	got, err := Closure([]Stanza{
		{"Package": "app", "Version": "1.10", "Filename": "new"},
		{"Package": "app", "Version": "1.9", "Filename": "old"},
	}, []string{"app"})
	if err != nil || len(got) != 1 || got[0]["Filename"] != "new" {
		t.Errorf("%v %v", got, err)
	}
}

// The source line asks for the bundle's architecture only (1.94.2).
func TestTheSourceLineNamesTheBundlesArchitecture(t *testing.T) {
	got := SourcesLine("/w", Meta{Suite: "trixie", Components: []string{"main"}, Arch: "arm64"}, "/k.gpg")
	if got != "deb [signed-by=/k.gpg arch=arm64] file:/w/repo trixie main" {
		t.Errorf("%s", got)
	}
}
