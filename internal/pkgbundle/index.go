package pkgbundle

import (
	"bufio"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
)

/* Reading Debian's indexes, for making a bundle (panelctl bundle make).
 *
 * The machine installing a bundle never relies on this: apt reads the
 * indexes there. This is for choosing WHICH .deb files go in -- the
 * packages a module names and what they depend on -- on a machine that
 * can reach a mirror.
 */

// Stanza is one paragraph of a Packages file.
type Stanza map[string]string

// ParseStanzas reads a Debian control-format file: paragraphs separated by
// blank lines, "Field: value", continuation lines indented.
func ParseStanzas(r io.Reader) ([]Stanza, error) {
	var out []Stanza
	cur := Stanza{}
	last := ""
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			if len(cur) > 0 {
				out = append(out, cur)
				cur, last = Stanza{}, ""
			}
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if last != "" {
				cur[last] += "\n" + strings.TrimSpace(line)
			}
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		last = strings.TrimSpace(k)
		cur[last] = strings.TrimSpace(v)
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out, sc.Err()
}

// IndexFile is one line of an InRelease file's SHA256 list.
type IndexFile struct {
	SHA256 string
	Size   int64
	Path   string
}

// ReleaseHashes reads the SHA256 list from a (clearsigned) InRelease.
// Only used to fetch the right Packages file when MAKING a bundle; the
// signature is checked by apt on the machine that installs it.
func ReleaseHashes(inrelease string) []IndexFile {
	var out []IndexFile
	in := false
	for _, line := range strings.Split(inrelease, "\n") {
		if strings.HasPrefix(line, "SHA256:") {
			in = true
			continue
		}
		if in {
			if !strings.HasPrefix(line, " ") {
				in = false
				continue
			}
			f := strings.Fields(line)
			if len(f) != 3 {
				continue
			}
			n, _ := strconv.ParseInt(f[1], 10, 64)
			out = append(out, IndexFile{SHA256: f[0], Size: n, Path: f[2]})
		}
	}
	return out
}

/* Closure is the packages to carry: the roots and everything they depend
 * on (Depends and Pre-Depends; not Recommends, which the panel does not
 * install), choosing the first alternative the index has and resolving
 * virtual packages through Provides.
 *
 * Packages every Debian system has -- Essential: yes, and Priority:
 * required -- are left out: the machine installing the bundle has them,
 * and carrying libc6 to every device would triple the size of most
 * bundles for nothing. A dependency the index does not have at all is an
 * error, since a bundle that cannot install is worse than none. */
func Closure(index []Stanza, roots []string) ([]Stanza, error) {
	byName := map[string]Stanza{}
	provides := map[string]string{}
	for _, s := range index {
		n := s["Package"]
		if prev, ok := byName[n]; ok && !newer(s["Version"], prev["Version"]) {
			continue
		}
		byName[n] = s
	}
	/* In name order, so the same index always picks the same provider
	 * (review, 1.94.0: map order made two runs carry different packages). */
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		s := byName[n]
		for _, p := range splitList(s["Provides"]) {
			if _, real := byName[p]; !real {
				if _, seen := provides[p]; !seen {
					provides[p] = n
				}
			}
		}
	}
	base := func(s Stanza) bool {
		return strings.EqualFold(s["Essential"], "yes") || s["Priority"] == "required"
	}
	chosen := map[string]Stanza{}
	var visit func(name string) error
	visit = func(name string) error {
		if _, done := chosen[name]; done {
			return nil
		}
		s, ok := byName[name]
		if !ok {
			if real, ok := provides[name]; ok {
				return visit(real)
			}
			return fmt.Errorf("the mirror has no package %s", name)
		}
		chosen[name] = s
		for _, field := range []string{"Pre-Depends", "Depends"} {
			for _, dep := range strings.Split(s[field], ",") {
				dep = strings.TrimSpace(dep)
				if dep == "" {
					continue
				}
				var pick string
				for _, alt := range strings.Split(dep, "|") {
					n := depName(alt)
					if d, ok := byName[n]; ok {
						if base(d) {
							pick = "-"
						} else {
							pick = n
						}
						break
					}
					if _, ok := provides[n]; ok {
						pick = n
						break
					}
				}
				if pick == "" {
					return fmt.Errorf("%s needs %s, which the mirror does not have", name, dep)
				}
				if pick == "-" {
					continue
				}
				if err := visit(pick); err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, r := range roots {
		if err := visit(r); err != nil {
			return nil, err
		}
	}
	out := make([]Stanza, 0, len(chosen))
	for _, s := range chosen {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["Package"] < out[j]["Package"] })
	return out, nil
}

// depName is "libfoo (>= 1.2) [amd64]" -> "libfoo"; ":any" is dropped.
func depName(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, " (["); i >= 0 {
		s = s[:i]
	}
	s, _, _ = strings.Cut(s, ":")
	return s
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if n := depName(p); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// newer says whether Debian version a is later than b.
func newer(a, b string) bool { return CompareVersions(a, b) > 0 }

/* CompareVersions orders two Debian versions as dpkg does (review, 1.94.0:
 * it was a string comparison, which puts 1.10 before 1.9 and ignores the
 * epoch): [epoch:]upstream[-revision], each part compared by alternating
 * non-digit runs -- where "~" sorts before anything, even the end, and
 * letters before other characters -- and digit runs compared as numbers. */
func CompareVersions(a, b string) int {
	ea, ua, ra := splitVersion(a)
	eb, ub, rb := splitVersion(b)
	if ea != eb {
		if ea < eb {
			return -1
		}
		return 1
	}
	if c := compareFragment(ua, ub); c != 0 {
		return c
	}
	return compareFragment(ra, rb)
}

func splitVersion(v string) (epoch int, upstream, revision string) {
	v = strings.TrimSpace(v)
	if i := strings.IndexByte(v, ':'); i >= 0 {
		epoch, _ = strconv.Atoi(v[:i])
		v = v[i+1:]
	}
	if i := strings.LastIndexByte(v, '-'); i >= 0 {
		return epoch, v[:i], v[i+1:]
	}
	return epoch, v, ""
}

func charOrder(c byte) int {
	switch {
	case c == '~':
		return -1
	case c >= '0' && c <= '9':
		return 0
	case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
		return int(c)
	default:
		return int(c) + 256
	}
}

func compareFragment(a, b string) int {
	isDigit := func(c byte) bool { return c >= '0' && c <= '9' }
	for a != "" || b != "" {
		// The non-digit run.
		for (a != "" && !isDigit(a[0])) || (b != "" && !isDigit(b[0])) {
			ca, cb := 0, 0
			if a != "" && !isDigit(a[0]) {
				ca = charOrder(a[0])
			}
			if b != "" && !isDigit(b[0]) {
				cb = charOrder(b[0])
			}
			if ca != cb {
				if ca < cb {
					return -1
				}
				return 1
			}
			if a != "" && !isDigit(a[0]) {
				a = a[1:]
			}
			if b != "" && !isDigit(b[0]) {
				b = b[1:]
			}
		}
		// The digit run, as a number.
		for a != "" && a[0] == '0' {
			a = a[1:]
		}
		for b != "" && b[0] == '0' {
			b = b[1:]
		}
		na, nb := 0, 0
		for na < len(a) && isDigit(a[na]) {
			na++
		}
		for nb < len(b) && isDigit(b[nb]) {
			nb++
		}
		if na != nb {
			if na < nb {
				return -1
			}
			return 1
		}
		if c := strings.Compare(a[:na], b[:nb]); c != 0 {
			return c
		}
		a, b = a[na:], b[nb:]
	}
	return 0
}

/* ReleaseInfo is the Origin, Codename and Date of a Release or InRelease.
 *
 * The installer reads these from the copy apt has ALREADY VERIFIED (the one
 * it moved into its lists directory after checking the signature), never
 * from the upload: the bundle's own word for its release and age counts
 * for nothing (review, 1.94.0). Only the signed part is read: a clearsigned
 * file's text ends at the signature. */
type Release struct {
	Origin, Codename string
	Date             time.Time
}

func ReleaseInfo(release string) Release {
	var r Release
	for _, line := range strings.Split(release, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(line, "-----BEGIN PGP SIGNATURE") {
			break
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok || strings.HasPrefix(line, " ") {
			continue
		}
		v = strings.TrimSpace(v)
		switch k {
		case "Origin":
			if r.Origin == "" {
				r.Origin = v
			}
		case "Codename":
			if r.Codename == "" {
				r.Codename = v
			}
		case "Date":
			if r.Date.IsZero() {
				for _, layout := range []string{time.RFC1123, time.RFC1123Z} {
					if d, err := time.Parse(layout, v); err == nil {
						r.Date = d
						break
					}
				}
			}
		}
	}
	return r
}
