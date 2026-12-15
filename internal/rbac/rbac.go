// Package rbac implements the permission grammar used across the panel.
//
// A permission is a dot-separated identifier, e.g. "smtpd.vuser.create".
// A grant is a permission pattern where a segment may be:
//
//   - matches exactly one segment
//     **  matches one or more remaining segments (only valid as the last segment)
//
// So "smtpd.**" grants everything under smtpd, "core.*.read" grants
// core.user.read but not core.user.detail.read, and "**" is superuser.
//
// Wildcards never match across a "." boundary unless "**" is used, so a grant
// can never widen accidentally when a new namespace level is introduced.
package rbac

import "strings"

const Superuser = "**"

// Match reports whether grant authorises perm.
func Match(grant, perm string) bool {
	if grant == "" || perm == "" {
		return false
	}
	g := strings.Split(grant, ".")
	p := strings.Split(perm, ".")

	for i, seg := range g {
		if seg == "**" {
			// Only meaningful as the final segment, and must cover at least one.
			return i == len(g)-1 && len(p) > i
		}
		if i >= len(p) {
			return false
		}
		if seg != "*" && seg != p[i] {
			return false
		}
	}
	return len(g) == len(p)
}

// Set is a resolved collection of grants for one principal.
type Set struct {
	grants []string
}

func New(grants []string) *Set {
	cp := make([]string, len(grants))
	copy(cp, grants)
	return &Set{grants: cp}
}

func (s *Set) Grants() []string {
	if s == nil {
		return nil
	}
	cp := make([]string, len(s.grants))
	copy(cp, s.grants)
	return cp
}

// Can reports whether the set authorises perm.
func (s *Set) Can(perm string) bool {
	if s == nil {
		return false
	}
	for _, g := range s.grants {
		if Match(g, perm) {
			return true
		}
	}
	return false
}

// CanAll reports whether every listed permission is authorised.
func (s *Set) CanAll(perms ...string) bool {
	for _, p := range perms {
		if !s.Can(p) {
			return false
		}
	}
	return true
}

// Valid reports whether a grant pattern is well formed: "**" may only appear
// as the final segment, and segments must be non-empty.
func Valid(grant string) bool {
	if grant == "" {
		return false
	}
	segs := strings.Split(grant, ".")
	for i, s := range segs {
		if s == "" {
			return false
		}
		if s == "**" && i != len(segs)-1 {
			return false
		}
	}
	return true
}
