package relay

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
)

/* Store is what the relay keeps: the panels it admitted, and the join
 * codes not used yet (decision 239). One file, state.json, read and
 * written under a lock, because `panel-relay code` and `panel-relay
 * remove` change it while the relay runs. A code is kept only as its
 * hash. */
type Store struct {
	Dir string
	Now func() time.Time
}

// Panel is one panel the relay admitted.
type Panel struct {
	Fingerprint string    `json:"fingerprint"`
	Name        string    `json:"name"`
	Outside     bool      `json:"outside,omitempty"`
	Joined      time.Time `json:"joined"`
	/* Group is whose it is (1.166.0, decision 282): panels see and reach
	 * only the panels in their own group. Held is the relay's keeper
	 * having switched From outside off for it (`panel-relay outside off`):
	 * the panel cannot switch it on again until the keeper allows it. */
	Group string `json:"group"`
	Held  bool   `json:"held,omitempty"`
}

// Group is one household or customer's panels (decision 282).
type Group struct {
	ID      string    `json:"id"`
	Title   string    `json:"title,omitempty"`
	Created time.Time `json:"created"`
}

type storedCode struct {
	Hash    string    `json:"hash"`
	Expires time.Time `json:"expires"`
	Group   string    `json:"group"`
}

type state struct {
	Groups []Group      `json:"groups,omitempty"`
	Panels []Panel      `json:"panels"`
	Codes  []storedCode `json:"codes,omitempty"`
}

/* DefaultGroup holds the panels that joined before there were groups, and
 * those a code made without one is for: they see each other, as before. */
const DefaultGroup = "default"

var groupRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// ValidGroup says a group's name is one: lower-case letters, digits and hyphens, up to 32.
func ValidGroup(id string) bool { return groupRE.MatchString(id) }

// migrate puts what was kept before groups into the default group.
func (st *state) migrate(now time.Time) {
	used := false
	for i := range st.Panels {
		if st.Panels[i].Group == "" {
			st.Panels[i].Group, used = DefaultGroup, true
		}
	}
	for i := range st.Codes {
		if st.Codes[i].Group == "" {
			st.Codes[i].Group, used = DefaultGroup, true
		}
	}
	if used && st.group(DefaultGroup) < 0 {
		st.Groups = append(st.Groups, Group{ID: DefaultGroup, Created: now.UTC()})
	}
}

func (st *state) group(id string) int {
	for i, g := range st.Groups {
		if g.ID == id {
			return i
		}
	}
	return -1
}

// CodeTTL is how long a join code may be used.
const CodeTTL = 24 * time.Hour

const codeAlphabet = "2346789ABCDEFGHJKMNPQRTWXY"

// codeLen is a code's characters without dashes: 16 of 26, 75 bits.
const codeLen = 16

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// with runs f on the state, under the lock, writing it back if f says so.
func (s *Store) with(f func(st *state) (bool, error)) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	lk, err := os.OpenFile(filepath.Join(s.Dir, "state.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lk.Close()
	if err := syscall.Flock(int(lk.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	path := filepath.Join(s.Dir, "state.json")
	var st state
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &st); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	st.migrate(s.now())
	write, err := f(&st)
	if err != nil || !write {
		return err
	}
	now := s.now()
	kept := st.Codes[:0]
	for _, c := range st.Codes {
		if now.Before(c.Expires) {
			kept = append(kept, c)
		}
	}
	st.Codes = kept
	b, _ := json.MarshalIndent(&st, "", "  ")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	/* `panel-relay code`, run as root, leaves the file the relay's own:
	 * the directory's owner, whom systemd runs it as. */
	if fi, err := os.Stat(s.Dir); err == nil && os.Geteuid() == 0 {
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			os.Chown(tmp, int(st.Uid), int(st.Gid))
			os.Chown(lk.Name(), int(st.Uid), int(st.Gid))
		}
	}
	return os.Rename(tmp, path)
}

func hashCode(code string) string {
	sum := sha256.Sum256([]byte(NormalizeCode(code)))
	return hex.EncodeToString(sum[:])
}

// NormalizeCode is a code as typed made comparable: no dashes, no spaces, upper case.
func NormalizeCode(code string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' {
			return -1
		}
		return r
	}, strings.ToUpper(strings.TrimSpace(code)))
}

/* NewCode makes a join code for a group, usable once within CodeTTL:
 * XXXX-XXXX-XXXX-XXXX. The group must be there, but for the default
 * group, which is made when first wanted. */
func (s *Store) NewCode(group string) (string, error) {
	if group == "" {
		group = DefaultGroup
	}
	var out []byte
	b := make([]byte, 1)
	for len(out) < codeLen {
		if _, err := rand.Read(b); err != nil {
			return "", err
		}
		if int(b[0]) >= 256-256%len(codeAlphabet) {
			continue
		}
		out = append(out, codeAlphabet[int(b[0])%len(codeAlphabet)])
	}
	code := string(out[0:4]) + "-" + string(out[4:8]) + "-" + string(out[8:12]) + "-" + string(out[12:16])
	err := s.with(func(st *state) (bool, error) {
		if st.group(group) < 0 {
			if group != DefaultGroup {
				return false, fmt.Errorf("there is no group %s; make it with: panel-relay group add %s", group, group)
			}
			st.Groups = append(st.Groups, Group{ID: DefaultGroup, Created: s.now().UTC()})
		}
		st.Codes = append(st.Codes, storedCode{Hash: hashCode(code), Expires: s.now().Add(CodeTTL), Group: group})
		return true, nil
	})
	if err != nil {
		return "", err
	}
	return code, nil
}

// ErrNotJoined is a panel the relay does not know.
var ErrNotJoined = errors.New("this panel has not joined this relay")

/* Join admits a panel with a code, which is then spent. A panel joining
 * again -- a new name, say -- keeps its place; a name another panel has is
 * refused, with how to free it. */
func (s *Store) Join(code, fingerprint, name string) (Panel, error) {
	return s.JoinUnless(code, fingerprint, name, nil)
}

/* JoinUnless is Join, refused when busy says the key is connected now
 * under another name (1.166.0): two machines with one key are a copy of
 * one card, and the relay would take the second for the first renamed and
 * drop the first, over and over. */
func (s *Store) JoinUnless(code, fingerprint, name string, busy func(fingerprint string) string) (Panel, error) {
	name = CleanName(name)
	var got Panel
	err := s.with(func(st *state) (bool, error) {
		h, now := hashCode(code), s.now()
		at := -1
		for i, c := range st.Codes {
			if c.Hash == h && now.Before(c.Expires) {
				at = i
			}
		}
		if at < 0 {
			return false, errors.New("that is not a join code this relay made, or it was used or is more than a day old; make another with: panel-relay code")
		}
		if !ValidName(name) {
			return false, errors.New("the panel needs a name first, like home.example.com")
		}
		for _, p := range st.Panels {
			if p.Name == name && p.Fingerprint != fingerprint {
				return false, fmt.Errorf("another panel has joined as %s; to free the name, on the relay: panel-relay remove %s", name, name)
			}
		}
		if busy != nil {
			if as := busy(fingerprint); as != "" && as != name {
				return false, fmt.Errorf("a panel with this same identity is connected as %s now: this one is probably a copy "+
					"of its card. On this one, remove /var/db/panel/fleet/identity.crt and identity.key and restart the panel, "+
					"so it makes its own; then join again", as)
			}
		}
		group := st.Codes[at].Group
		st.Codes = append(st.Codes[:at], st.Codes[at+1:]...)
		for i, p := range st.Panels {
			if p.Fingerprint == fingerprint {
				if p.Name != name {
					st.Panels[i].Outside = false // a record for the old name is not this one's
				}
				st.Panels[i].Name, st.Panels[i].Group = name, group
				got = st.Panels[i]
				return true, nil
			}
		}
		got = Panel{Fingerprint: fingerprint, Name: name, Joined: now.UTC(), Group: group}
		st.Panels = append(st.Panels, got)
		return true, nil
	})
	return got, err
}

// ByFingerprint is the panel with that key.
func (s *Store) ByFingerprint(fp string) (Panel, bool) {
	var got Panel
	var ok bool
	s.with(func(st *state) (bool, error) {
		for _, p := range st.Panels {
			if p.Fingerprint == fp {
				got, ok = p, true
			}
		}
		return false, nil
	})
	return got, ok
}

// ByName is the panel with that name.
func (s *Store) ByName(name string) (Panel, bool) {
	name = CleanName(name)
	var got Panel
	var ok bool
	s.with(func(st *state) (bool, error) {
		for _, p := range st.Panels {
			if p.Name == name {
				got, ok = p, true
			}
		}
		return false, nil
	})
	return got, ok
}

// SetOutside keeps whether a panel is reached from outside.
func (s *Store) SetOutside(fp string, on bool) error {
	return s.with(func(st *state) (bool, error) {
		for i, p := range st.Panels {
			if p.Fingerprint == fp {
				st.Panels[i].Outside = on
				return true, nil
			}
		}
		return false, ErrNotJoined
	})
}

// Remove takes a panel away, by name or key; it returns what it was.
func (s *Store) Remove(nameOrFingerprint string) (Panel, bool, error) {
	var got Panel
	var ok bool
	key := CleanName(nameOrFingerprint)
	err := s.with(func(st *state) (bool, error) {
		for i, p := range st.Panels {
			if p.Name == key || p.Fingerprint == key {
				got, ok = p, true
				st.Panels = append(st.Panels[:i], st.Panels[i+1:]...)
				return true, nil
			}
		}
		return false, nil
	})
	return got, ok, err
}

// List is every panel, by name; or a group's, when group is said.
func (s *Store) List(group string) ([]Panel, error) {
	var out []Panel
	err := s.with(func(st *state) (bool, error) {
		if group != "" && st.group(group) < 0 {
			return false, fmt.Errorf("there is no group %s", group)
		}
		for _, p := range st.Panels {
			if group == "" || p.Group == group {
				out = append(out, p)
			}
		}
		return false, nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, err
}

// GroupCount is a group with how many panels it has and codes waiting.
type GroupCount struct {
	Group
	Panels int
	Codes  int
}

// AddGroup makes a group (decision 282).
func (s *Store) AddGroup(id, title string) error {
	if !ValidGroup(id) {
		return fmt.Errorf("%q: a group's name is lower-case letters, digits and hyphens, up to 32", id)
	}
	return s.with(func(st *state) (bool, error) {
		if st.group(id) >= 0 {
			return false, fmt.Errorf("there is a group %s already", id)
		}
		st.Groups = append(st.Groups, Group{ID: id, Title: strings.TrimSpace(title), Created: s.now().UTC()})
		return true, nil
	})
}

// Groups is every group, by name, with its panels and the codes waiting for it.
func (s *Store) Groups() ([]GroupCount, error) {
	var out []GroupCount
	err := s.with(func(st *state) (bool, error) {
		now := s.now()
		for _, g := range st.Groups {
			c := GroupCount{Group: g}
			for _, p := range st.Panels {
				if p.Group == g.ID {
					c.Panels++
				}
			}
			for _, k := range st.Codes {
				if k.Group == g.ID && now.Before(k.Expires) {
					c.Codes++
				}
			}
			out = append(out, c)
		}
		return false, nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, err
}

/* RemoveGroup takes a group away with its panels and its codes, and says
 * which panels went. */
func (s *Store) RemoveGroup(id string) ([]Panel, error) {
	var gone []Panel
	err := s.with(func(st *state) (bool, error) {
		at := st.group(id)
		if at < 0 {
			return false, fmt.Errorf("there is no group %s", id)
		}
		st.Groups = append(st.Groups[:at], st.Groups[at+1:]...)
		kept := st.Panels[:0]
		for _, p := range st.Panels {
			if p.Group == id {
				gone = append(gone, p)
			} else {
				kept = append(kept, p)
			}
		}
		st.Panels = kept
		codes := st.Codes[:0]
		for _, c := range st.Codes {
			if c.Group != id {
				codes = append(codes, c)
			}
		}
		st.Codes = codes
		return true, nil
	})
	return gone, err
}

/* Hold switches From outside off for a panel and keeps it off (held), or
 * lets the panel switch it on again (not held); it says the panel as it
 * was. Held, its record is the caller's to take away. */
func (s *Store) Hold(name string, held bool) (Panel, error) {
	var was Panel
	name = CleanName(name)
	err := s.with(func(st *state) (bool, error) {
		for i, p := range st.Panels {
			if p.Name == name {
				was = p
				st.Panels[i].Held = held
				if held {
					st.Panels[i].Outside = false
				}
				return true, nil
			}
		}
		return false, fmt.Errorf("no panel has joined as %s", name)
	})
	return was, err
}

/* The domains the relay makes records in (1.166.0, decision 283), each
 * with its own Cloudflare token: one file a domain, domains/<domain>.token,
 * 0600 and the relay's user's, so the confined relay reads a token added
 * while it runs. A name is in the longest domain it ends with; a name in
 * none goes to the token in relay.conf, as before. */

func (s *Store) domainDir() string { return filepath.Join(s.Dir, "domains") }

// AddDomain keeps a domain's token, replacing one kept before.
func (s *Store) AddDomain(domain, token string) error {
	domain = CleanName(domain)
	token = strings.TrimSpace(token)
	if !ValidName(domain) {
		return fmt.Errorf("%q is not a domain, like example.nl", domain)
	}
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return errors.New("that is not a Cloudflare token")
	}
	if err := os.MkdirAll(s.domainDir(), 0o700); err != nil {
		return err
	}
	path := filepath.Join(s.domainDir(), domain+".token")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(token+"\n"), 0o600); err != nil {
		return err
	}
	if fi, err := os.Stat(s.Dir); err == nil && os.Geteuid() == 0 {
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			os.Chown(s.domainDir(), int(st.Uid), int(st.Gid))
			os.Chown(tmp, int(st.Uid), int(st.Gid))
		}
	}
	return os.Rename(tmp, path)
}

// Domains is every domain with a token, by name.
func (s *Store) Domains() ([]string, error) {
	ents, err := os.ReadDir(s.domainDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if d, ok := strings.CutSuffix(e.Name(), ".token"); ok && ValidName(d) {
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out, nil
}

// RemoveDomain forgets a domain's token.
func (s *Store) RemoveDomain(domain string) error {
	domain = CleanName(domain)
	err := os.Remove(filepath.Join(s.domainDir(), domain+".token"))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("there is no token for %s", domain)
	}
	return err
}

// TokenFor is the token for the domain a name is in, and the domain; none, "".
func (s *Store) TokenFor(name string) (token, domain string) {
	name = CleanName(name)
	ds, _ := s.Domains()
	for _, d := range ds {
		if (name == d || strings.HasSuffix(name, "."+d)) && len(d) > len(domain) {
			if b, err := os.ReadFile(filepath.Join(s.domainDir(), d+".token")); err == nil {
				token, domain = strings.TrimSpace(string(b)), d
			}
		}
	}
	return token, domain
}

/* now.json is who is connected, as the running relay last said it (1.166.0):
 * written when a panel connects or goes and every half minute, so
 * `panel-relay list` can say who is here now without asking the relay. */
type nowFile struct {
	At        time.Time `json:"at"`
	Connected []string  `json:"connected"`
}

// WriteNow says who is connected now.
func (s *Store) WriteNow(names []string) error {
	sort.Strings(names)
	b, _ := json.Marshal(nowFile{At: s.now().UTC(), Connected: append([]string{}, names...)})
	path := filepath.Join(s.Dir, "now.json")
	if err := os.WriteFile(path+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// ReadNow is who the relay last said was connected, and when it said so.
func (s *Store) ReadNow() (map[string]bool, time.Time, error) {
	b, err := os.ReadFile(filepath.Join(s.Dir, "now.json"))
	if err != nil {
		return nil, time.Time{}, err
	}
	var n nowFile
	if err := json.Unmarshal(b, &n); err != nil {
		return nil, time.Time{}, err
	}
	out := map[string]bool{}
	for _, name := range n.Connected {
		out[name] = true
	}
	return out, n.At, nil
}
