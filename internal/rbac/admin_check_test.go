package rbac

import "testing"

// The admin role is seeded with "**", so a permission a module invents later
// is already covered. Nothing has to be granted when a module is installed.
func TestAdminWildcardCoversNewPermissions(t *testing.T) {
	for _, perm := range []string{
		"unbound.conf.write",
		"unbound.access",
		"pf.ruleset.write",
		"core.user.read",
		"something.a.module.has.not.invented.yet",
	} {
		if !Match("**", perm) {
			t.Errorf("admin does not hold %q", perm)
		}
	}
}
