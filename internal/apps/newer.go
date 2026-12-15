package apps

import (
	"regexp"
	"strconv"
	"strings"
)

/* Newer versions than the panel carries (1.212.0; design/appliances.md).
 *
 * An app's recipe pins one image, which a panel release moves forward
 * after it has been certified. The operator asked for more: "I suggest we
 * check updates for the podman images. If there is an update the admin
 * can install it." So the panel looks, once a day, for a newer image of
 * each installed app -- a small step only, the same major and minor
 * version ("Yes only small ones") -- and the person may move to it: it is
 * checked on this machine first, as certify checks, the app's data is
 * copied, and the move can be undone for 14 days.
 *
 * The unit file is where it is kept which image an app runs (its
 * "# panel-app:" line), so an app moved ahead of its recipe needs no other
 * record: Effective is the recipe at the installed image whenever that is
 * the recipe's own repository at a newer version. Everything that writes
 * the unit again -- a folder, a move, the panel's own fixes to how apps
 * run -- writes it for Effective, so none of them moves the app back. */

// tagRE is a version tag: "12.1.1", or Plex's "1.43.4.10052-a0bfb8370".
var tagRE = regexp.MustCompile(`^(\d+(?:\.\d+){1,4})(-[0-9a-f]{6,12})?$`)

// ValidDigest is whether d is an image digest.
func ValidDigest(d string) bool { return digestRE.MatchString(d) }

/* VersionNumbers is a version's numbers: "1.43.4.10052-a0bfb8370" is
 * 1 43 4 10052. ok is false for a tag that isn't a version ("latest",
 * "10.6.106-ls123", "beta"). */
func VersionNumbers(v string) ([]int, bool) {
	m := tagRE.FindStringSubmatch(v)
	if m == nil {
		return nil, false
	}
	var out []int
	for _, p := range strings.Split(m[1], ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

/* CompareVersions is -1, 0 or 1 as a is older than, the same as or newer
 * than b, number by number; a version that goes on is newer than one that
 * stops ("1.43.4.10052" after "1.43.4"). Not versions, they are the same. */
func CompareVersions(a, b string) int {
	x, okx := VersionNumbers(a)
	y, oky := VersionNumbers(b)
	if !okx || !oky {
		return 0
	}
	for i := 0; i < len(x) && i < len(y); i++ {
		if x[i] != y[i] {
			if x[i] < y[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(x) < len(y):
		return -1
	case len(x) > len(y):
		return 1
	}
	return 0
}

/* SmallUpdate is whether to is a small step on from from: the same first
 * two numbers -- the major and minor version -- and newer. 12.1 to
 * 12.1.1 is; 12.1 to 12.2, or to 13, is a panel release's. */
func SmallUpdate(from, to string) bool {
	x, okx := VersionNumbers(from)
	y, oky := VersionNumbers(to)
	if !okx || !oky || len(x) < 2 || len(y) < 2 {
		return false
	}
	return x[0] == y[0] && x[1] == y[1] && CompareVersions(to, from) > 0
}

/* ShownVersion is a tag as the page says it: Plex's build hash left off,
 * "1.43.4.10052". */
func ShownVersion(v string) string {
	if m := tagRE.FindStringSubmatch(v); m != nil {
		return m[1]
	}
	return v
}

/* At is the recipe at another image of its repository: version as the
 * unit says it, ref the whole reference -- "<image>@sha256:…", or a test's
 * "<image>:<tag>". */
func (a App) At(version, ref string) App {
	a.Version = version
	if img, d, ok := strings.Cut(ref, "@"); ok && img == a.Image {
		a.Digest, a.Tag = d, ""
	} else if i := strings.LastIndex(ref, ":"); i > 0 && ref[:i] == a.Image {
		a.Digest, a.Tag = "", ref[i+1:]
	}
	return a
}

/* Effective is the app as it runs: the recipe, or -- when the person moved
 * it on past the recipe (a small update) -- the recipe at the image the
 * unit names. Only an image of the recipe's own repository at a newer
 * version than the recipe's counts: anything else is the recipe's to put
 * right, as before. */
func Effective(a App, have Installed) App {
	if have.Ref == "" || have.Ref == a.Ref() {
		return a
	}
	img, d, ok := strings.Cut(have.Ref, "@")
	if !ok || img != a.Image || !ValidDigest(d) {
		return a
	}
	if CompareVersions(have.Version, a.Version) <= 0 {
		return a
	}
	return a.At(have.Version, have.Ref)
}

// Ahead is whether the installed app is past its recipe: Effective is not the recipe.
func Ahead(a App, have Installed) bool { return Effective(a, have).Ref() != a.Ref() }

// DigestOf is a reference's digest, "" when it names a tag.
func DigestOf(ref string) string {
	if _, d, ok := strings.Cut(ref, "@"); ok {
		return d
	}
	return ""
}
