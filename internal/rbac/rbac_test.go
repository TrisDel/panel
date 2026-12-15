package rbac

import "testing"

// Cases is exported through the test binary's output so the browser copy of
// this matcher can be checked against the same table. The two implementations
// have to agree: the UI hides controls the server would refuse, and a drift
// between them shows up as a button that always fails.
var Cases = []struct {
	Grant string
	Perm  string
	Want  bool
}{
	{"**", "core.user.read", true},
	{"**", "smtpd.vuser.create", true},
	{"core.**", "core.user.read", true},
	{"core.**", "smtpd.vuser.create", false},
	{"core.**", "core", false}, // ** must cover at least one segment
	{"core.user.read", "core.user.read", true},
	{"core.user.read", "core.user.write", false},
	{"core.*.read", "core.user.read", true},
	{"core.*.read", "core.user.detail.read", false}, // * never crosses a dot
	{"core.*.read", "core.read", false},
	{"smtpd.vuser.*", "smtpd.vuser.create", true},
	{"smtpd.vuser.*", "smtpd.vuser", false},
	{"smtpd.vuser", "smtpd.vuser.create", false}, // a prefix is not a wildcard
	{"", "core.user.read", false},
	{"core.user.read", "", false},
}

func TestMatch(t *testing.T) {
	for _, c := range Cases {
		if got := Match(c.Grant, c.Perm); got != c.Want {
			t.Errorf("Match(%q, %q) = %v, want %v", c.Grant, c.Perm, got, c.Want)
		}
	}
}

func TestSetCan(t *testing.T) {
	s := New([]string{"core.audit.read", "smtpd.**"})
	for _, c := range []struct {
		perm string
		want bool
	}{
		{"core.audit.read", true},
		{"core.user.write", false},
		{"smtpd.vuser.create", true},
		{"pf.rule.apply", false},
	} {
		if got := s.Can(c.perm); got != c.want {
			t.Errorf("Can(%q) = %v, want %v", c.perm, got, c.want)
		}
	}
	if s.CanAll("core.audit.read", "core.user.write") {
		t.Error("CanAll should fail when any permission is missing")
	}
}

func TestValid(t *testing.T) {
	for _, c := range []struct {
		grant string
		want  bool
	}{
		{"core.user.read", true},
		{"core.**", true},
		{"**", true},
		{"core.**.read", false}, // ** only as the final segment
		{"core..read", false},
		{"", false},
	} {
		if got := Valid(c.grant); got != c.want {
			t.Errorf("Valid(%q) = %v, want %v", c.grant, got, c.want)
		}
	}
}
