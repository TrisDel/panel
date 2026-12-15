package secret

import "strings"

// Scheme names the one hashing scheme this build uses.
//
// A bcrypt hash ("$2...") from a database seeded on OpenBSD is refused with
// ErrUnsupported: bcrypt lived in libc there, and pulling in a third-party
// implementation to read an old database would defeat the point of the
// dependency budget. Such an account needs its password set again with
// panelctl.
const Scheme = "pbkdf2-sha512"

func newHashNative(password string) (string, error) { return pbkdf2Hash(password) }

func needsRehashNative(stored string) bool { return !strings.HasPrefix(stored, pbkdf2Prefix) }
