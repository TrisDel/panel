package conf

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"panel/internal/durable"
)

/* SetKeys rewrites keys in panel.conf, leaving everything else alone.
 *
 * # WHY THIS EXISTS
 *
 * The panel could read its configuration and not write it. Every change was
 * either made by hand or by `set_key` in a setup script (Alpine's, since
 * removed), which only ran at install time. Anything that needs to record a decision
 * the MACHINE made -- which port is the uplink, chiefly -- had nowhere to
 * put it, so `panelctl ifaces detect` could work the answer out and then
 * only print it.
 *
 * # WHAT IT PRESERVES
 *
 * Everything it is not changing, byte for byte: comments, blank lines,
 * ordering, and the operator's own spacing. panel.conf in this tree carries
 * more explanation than settings -- the file is documentation that happens
 * to be executable -- and a writer that reformatted it would destroy the
 * reason anybody could understand their own router.
 *
 * A key that is present is replaced WHERE IT IS. A key that is absent is
 * appended. Both match `set_key`'s behaviour deliberately, so the shell and
 * the Go agree about what editing this file means.
 *
 * A COMMENTED-OUT KEY IS NOT A KEY. panel.conf documents its defaults as
 * commented examples -- `# panel_service_cmd = systemctl,restart,panel` --
 * and matching those would uncomment a line the operator never set, which
 * changes behaviour while looking like an edit to a comment.
 */
func (c *Conf) SetKeys(pairs map[string]string) error {
	if len(pairs) == 0 {
		return nil
	}
	for k, v := range pairs {
		if !validKey(k) {
			return fmt.Errorf("conf: %q is not a usable key name", k)
		}
		/* A value with a newline in it would write a second setting, or
		 * comment out the rest of the file. Nothing in this tree passes
		 * one; the check is here because the cost of being wrong is a
		 * configuration file that says something nobody wrote. */
		if strings.ContainsAny(v, "\n\r") {
			return fmt.Errorf("conf: the value for %q spans lines", k)
		}
	}

	body, err := os.ReadFile(c.path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(body), "\n")

	done := make(map[string]bool, len(pairs))
	for i, line := range lines {
		for k, v := range pairs {
			if done[k] || !assignsKey(line, k) {
				continue
			}
			lines[i] = k + " = " + v
			done[k] = true
		}
	}

	var appended []string
	for k, v := range pairs {
		if !done[k] {
			appended = append(appended, k+" = "+v)
		}
	}
	if len(appended) > 0 {
		// Sorted, so a machine writing several keys produces the same file
		// every time and a diff between two appliances means something.
		sortStrings(appended)
		out := strings.Join(lines, "\n")
		if !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		lines = strings.Split(out+strings.Join(appended, "\n")+"\n", "\n")
	}

	/* Durable, because this is the file the panel cannot start without.
	 * A half-written panel.conf after a power cut is an appliance that
	 * boots to nothing -- see internal/durable. */
	return durable.WriteFile(c.path, []byte(strings.Join(lines, "\n")), 0o640)
}

var keyRE = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func validKey(k string) bool { return keyRE.MatchString(k) }

// assignsKey reports whether a line sets this key: optional leading space,
// the name, optional space, then '='. A '#' anywhere before the name makes
// it a comment and not an assignment.
func assignsKey(line, key string) bool {
	t := strings.TrimLeft(line, " \t")
	if !strings.HasPrefix(t, key) {
		return false
	}
	rest := strings.TrimLeft(t[len(key):], " \t")
	return strings.HasPrefix(rest, "=")
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
