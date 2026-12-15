// Package blocklist turns downloaded domain lists into dnsmasq rules.
//
// # THE TWO FORMATS THAT EXIST
//
// Published blocklists come in two shapes and nothing else in practice:
//
//	0.0.0.0 ads.example.com        hosts format, an address then a name
//	ads.example.com                plain, one name per line
//
// Both carry comments after '#' and blank lines. The hosts format is much
// the commoner because it was originally meant to be appended to
// /etc/hosts, and the address at the start is always 0.0.0.0 or 127.0.0.1
// -- it is a placeholder, not information, and is discarded.
//
// # WHY NXDOMAIN RATHER THAN AN ADDRESS
//
// dnsmasq's `address=/name/` with no address answers NXDOMAIN: the name
// does not exist. The alternative, answering 0.0.0.0, tells a client the
// name exists at an address that refuses connections -- so the client
// waits for a TCP timeout instead of failing immediately, and a page with
// a dozen blocked resources takes noticeably longer to load than one where
// the lookups failed outright. Measured behaviour, not preference:
// NXDOMAIN is both faster and more truthful.
//
// # WHAT THIS PACKAGE DOES NOT DO
//
// It does not fetch. Downloading is the caller's problem because it needs
// a timeout, a size cap and a decision about what to do with a failure,
// and none of those belong in a parser.
package blocklist

import (
	"bufio"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"
)

/* nameRE is what a line has to look like to be a domain.
 *
 * Deliberately strict. A blocklist is fetched from somewhere else and
 * rendered into a configuration file this machine's resolver reads, so a
 * line containing a slash, a space or a shell metacharacter must not
 * become a directive -- `address=/…/` would take whatever followed as part
 * of the name and dnsmasq's parser is not a security boundary.
 *
 * Labels: alphanumeric and hyphens, not starting or ending with a hyphen,
 * up to 63 characters. Underscores are permitted because they appear in
 * real names (_dmarc, service records) and refusing them would drop
 * entries a list meant to include.
 */
var nameRE = regexp.MustCompile(
	`^(?i)[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?(\.[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?)+$`)

/* ValidDomain reports whether a name may become a directive.
 *
 * Exported because the broker checks again before writing. The names were
 * filtered when they were parsed, but that ran in panel-api and the
 * privileged tier does not get to assume the tier below it did its job --
 * one bad entry reaching a file dnsmasq reads is a directive nobody wrote.
 */
func ValidDomain(s string) bool { return nameRE.MatchString(s) }

// Parse reads a blocklist and returns the domains in it.
//
// Order is not preserved and duplicates are dropped: the output is a set,
// because that is what it is used as. Sorted, so the same list renders
// identically every time -- see Render.
func Parse(r io.Reader) []string {
	out, _ := ParseErr(r)
	return out
}

/* ParseErr is Parse saying whether the reading failed (1.189.0): Fetch now
 * parses straight from the download, so a connection that drops midway
 * ends the scan, and that must not pass for the end of the list.
 *
 * The names are gathered in a slice, sorted and made unique, rather than
 * in a map and then a slice: the same sorted set, about half the memory at
 * its largest (a list near MaxBytes is a million names). */
func ParseErr(r io.Reader) ([]string, error) {
	var names []string
	sc := bufio.NewScanner(r)
	/* Up to a megabyte a line. At the default 64KB a longer line did not
	 * skip, it stopped the scanner, and everything after it was lost
	 * without a word; now that is an error, and a longer line than this
	 * is not a list. */
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()

		// Comments run to the end of the line, and a whole-line comment is
		// the commonest thing in these files.
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		fields := strings.Fields(line)
		var name string
		switch len(fields) {
		case 1:
			name = fields[0]
		case 2:
			/* Hosts format. The first field is a placeholder address --
			 * 0.0.0.0 or 127.0.0.1 -- and the second is the name. Checked
			 * rather than assumed: a two-field line whose first field is
			 * not one of those is not a hosts line and is skipped, because
			 * guessing which field is the name would turn a malformed
			 * entry into a block on something real.
			 */
			if fields[0] != "0.0.0.0" && fields[0] != "127.0.0.1" &&
				fields[0] != "::" && fields[0] != "::1" {
				continue
			}
			name = fields[1]
		default:
			// Three or more fields is a hosts line with aliases, or
			// something this does not understand. Skipped either way.
			continue
		}

		name = strings.TrimSuffix(strings.ToLower(name), ".")

		/* localhost and friends appear in hosts-format lists because the
		 * files were meant to be appended to /etc/hosts, where those lines
		 * belong. Blocking them would make the machine unable to resolve
		 * its own loopback name.
		 */
		switch name {
		case "localhost", "localhost.localdomain", "local", "broadcasthost",
			"ip6-localhost", "ip6-loopback", "ip6-localnet", "ip6-mcastprefix",
			"ip6-allnodes", "ip6-allrouters", "0.0.0.0":
			continue
		}

		if !nameRE.MatchString(name) {
			continue
		}
		// Its own copy: a slice of the line would keep the whole line.
		names = append(names, strings.Clone(name))
	}
	sort.Strings(names)
	names = slices.Compact(names)
	return slices.Clip(names), sc.Err()
}

/* Render writes the domains as a dnsmasq configuration fragment.
 *
 * `address=/name/` with no address answers NXDOMAIN -- see the package
 * note. One directive per line, in the order Parse produced, so the same
 * list always renders byte for byte the same: the commit path compares a
 * candidate against what is installed, and a file that differed only in
 * ordering would restart dnsmasq every time a list was re-fetched.
 */
func Render(name string, domains []string) string {
	var b strings.Builder
	RenderTo(&b, name, domains)
	return b.String()
}

/* RenderTo is Render written as it goes (1.189.0): the refresh writes a
 * list straight into its file rather than building it whole in memory
 * first, which for a large list was tens of megabytes held twice. */
func RenderTo(w io.Writer, name string, domains []string) error {
	bw := bufio.NewWriter(w)
	fmt.Fprintf(bw, "# %s -- %d names, written by the panel\n", name, len(domains))
	bw.WriteString("# Generated. Edits here are replaced when the list is fetched again.\n")
	for _, d := range domains {
		bw.WriteString("address=/")
		bw.WriteString(d)
		bw.WriteString("/\n")
	}
	return bw.Flush()
}

// Merge combines several lists into one set of domains.
//
// Lists overlap heavily -- two ad-blocking lists share most of their
// entries -- so merging before rendering avoids writing the same directive
// several times. dnsmasq tolerates duplicates, but a configuration three
// times longer than it needs to be is three times slower to load and
// harder to read when something is wrong.
func Merge(lists ...[]string) []string {
	seen := map[string]bool{}
	for _, l := range lists {
		for _, d := range l {
			seen[d] = true
		}
	}
	out := make([]string, 0, len(seen))
	for d := range seen {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}
