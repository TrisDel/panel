package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

/* Sharing accounts, store side (1.113.0; decisions 81-88). Two panels are
 * two stores; an exchange is each merging the other's set. */

func panelStore(t *testing.T, origin string) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	st.SetOrigin(origin)
	return st
}

// exchange is one round both ways, as the fleet does it.
func exchange(t *testing.T, a, b *Store) (MergeResult, MergeResult) {
	t.Helper()
	ctx := context.Background()
	sa, err := a.Accounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := b.MergeAccounts(ctx, sa)
	if err != nil {
		t.Fatal(err)
	}
	sb, err := b.Accounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ra, err := a.MergeAccounts(ctx, sb)
	if err != nil {
		t.Fatal(err)
	}
	return ra, rb
}

func userNamed(t *testing.T, st *Store, name string) *User {
	t.Helper()
	us, err := st.ListUsers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for i := range us {
		if us[i].Username == name {
			return &us[i]
		}
	}
	return nil
}

// sameSets says whether two panels share the same accounts, versions aside.
func sameSets(t *testing.T, a, b *Store) {
	t.Helper()
	ctx := context.Background()
	sa, _ := a.Accounts(ctx)
	sb, _ := b.Accounts(ctx)
	norm := func(s AccountSet) string {
		for i := range s.Accounts {
			s.Accounts[i].Updated = 0
		}
		b, _ := json.Marshal(s)
		return string(b)
	}
	if norm(sa) != norm(sb) {
		t.Errorf("the two panels differ:\n%s\n%s", norm(sa), norm(sb))
	}
}

func tick() { time.Sleep(3 * time.Millisecond) }

func TestTwoPanelsSharingHaveOneAccountList(t *testing.T) {
	ctx := context.Background()
	a, b := panelStore(t, "aaaa"), panelStore(t, "bbbb")
	a.CreateUser(ctx, "robin", "Robin", "a-long-enough-passphrase", []string{"admin"})
	b.CreateUser(ctx, "maria", "Maria", "another-long-passphrase", []string{"operator"})
	ra, rb := exchange(t, a, b)
	if len(rb.Applied) != 1 || len(ra.Applied) != 1 {
		t.Errorf("applied: %+v / %+v", ra.Applied, rb.Applied)
	}
	for _, st := range []*Store{a, b} {
		if userNamed(t, st, "robin") == nil || userNamed(t, st, "maria") == nil {
			t.Error("an account did not travel")
		}
	}
	// The password travels as its hash: the same password signs in on both.
	if _, err := b.Authenticate(ctx, "robin", "a-long-enough-passphrase", ""); err != nil {
		t.Errorf("robin cannot sign in on the other panel: %v", err)
	}
	sameSets(t, a, b)
	// And a third, through the second (decision 86).
	c := panelStore(t, "cccc")
	c.CreateUser(ctx, "admin", "", "yet-another-passphrase", []string{"admin"})
	exchange(t, b, c)
	if userNamed(t, c, "robin") == nil {
		t.Error("an account did not travel on through a panel that shares with both")
	}
	exchange(t, a, b)
	if userNamed(t, a, "admin") == nil {
		t.Error("the third panel's account did not reach the first")
	}
	// Nothing left to do: another round applies nothing.
	if ra, rb := exchange(t, a, b); len(ra.Applied)+len(rb.Applied) != 0 {
		t.Errorf("a second round applied %+v / %+v", ra.Applied, rb.Applied)
	}
}

func TestTheLatestChangeWinsAndTheOneItReplacedIsSaid(t *testing.T) {
	ctx := context.Background()
	a, b := panelStore(t, "aaaa"), panelStore(t, "bbbb")
	id, _ := a.CreateUser(ctx, "robin", "", "a-long-enough-passphrase", []string{"admin"})
	exchange(t, a, b)
	bid := userNamed(t, b, "robin").ID
	// Changed on both, neither having seen the other's: B's is later.
	a.SetDisplayName(ctx, id, "From A")
	tick()
	b.SetDisplayName(ctx, bid, "From B")
	ra, rb := exchange(t, a, b)
	if u := userNamed(t, a, "robin"); u.DisplayName != "From B" {
		t.Errorf("A has %q, not the latest change", u.DisplayName)
	}
	if len(ra.Dropped) != 1 || ra.Dropped[0].Name != "robin" || ra.Dropped[0].By != "aaaa" {
		t.Errorf("A does not say its change was dropped: %+v", ra.Dropped)
	}
	if len(rb.Applied) != 0 || len(rb.Dropped) != 0 {
		t.Errorf("B took the older change, or says it dropped one: %+v", rb)
	}
	// A change made after seeing the other replaces it, and drops nothing.
	a.SetDisplayName(ctx, id, "Later, on A")
	if _, rb := exchange(t, a, b); len(rb.Dropped) != 0 || userNamed(t, b, "robin").DisplayName != "Later, on A" {
		t.Errorf("a later change: %+v, %q", rb, userNamed(t, b, "robin").DisplayName)
	}
	sameSets(t, a, b)
}

func TestADeletionTravelsAndAnOldCopyDoesNotBringItBack(t *testing.T) {
	ctx := context.Background()
	a, b := panelStore(t, "aaaa"), panelStore(t, "bbbb")
	a.CreateUser(ctx, "admin", "", "a-long-enough-passphrase", []string{"admin"})
	id, _ := a.CreateUser(ctx, "maria", "", "another-long-passphrase", []string{"operator"})
	exchange(t, a, b)
	old, _ := b.Accounts(ctx) // b's copy, before the deletion
	if err := a.DeleteUser(ctx, id); err != nil {
		t.Fatal(err)
	}
	exchange(t, a, b)
	if userNamed(t, b, "maria") != nil {
		t.Fatal("the deletion did not travel")
	}
	a.MergeAccounts(ctx, old)
	if userNamed(t, a, "maria") != nil {
		t.Fatal("an older copy brought a deleted account back")
	}
	// Made again later, it is newer than its deletion, and travels.
	tick()
	a.CreateUser(ctx, "maria", "", "a-new-long-passphrase", []string{"auditor"})
	exchange(t, a, b)
	if u := userNamed(t, b, "maria"); u == nil || !slices.Equal(u.Roles, []string{"auditor"}) {
		t.Errorf("an account made again did not travel: %+v", u)
	}
	sameSets(t, a, b)
}

func TestAChangeThatWouldLeaveNoAdministratorIsRefused(t *testing.T) {
	ctx := context.Background()
	a, b := panelStore(t, "aaaa"), panelStore(t, "bbbb")
	x, _ := a.CreateUser(ctx, "xavier", "", "a-long-enough-passphrase", []string{"admin"})
	a.CreateUser(ctx, "yvonne", "", "another-long-passphrase", []string{"admin"})
	exchange(t, a, b)
	// Apart: A disables Xavier, B disables Yvonne. Each keeps an admin.
	if err := a.SetDisabled(ctx, x, true); err != nil {
		t.Fatal(err)
	}
	tick()
	if err := b.SetDisabled(ctx, userNamed(t, b, "yvonne").ID, true); err != nil {
		t.Fatal(err)
	}
	ra, _ := exchange(t, a, b)
	if len(ra.Refused) != 1 || ra.Refused[0].Name != "yvonne" || !strings.Contains(ra.Refused[0].What, "no administrator") {
		t.Errorf("A applied a change leaving it no administrator: %+v", ra)
	}
	if u := userNamed(t, a, "yvonne"); u.Disabled {
		t.Error("Yvonne was disabled on A all the same")
	}
}

func TestHomeTravelsAndTheRestOfThePreferencesDoNot(t *testing.T) {
	ctx := context.Background()
	a, b := panelStore(t, "aaaa"), panelStore(t, "bbbb")
	id, _ := a.CreateUser(ctx, "robin", "", "a-long-enough-passphrase", []string{"admin"})
	exchange(t, a, b)
	bid := userNamed(t, b, "robin").ID
	b.SetPrefs(ctx, bid, "core", json.RawMessage(`{"traffic_interface":"eth9"}`))
	b.SetPrefs(ctx, bid, "vpn", json.RawMessage(`{"x":1}`))
	a.SetPrefs(ctx, id, "core", json.RawMessage(`{"home":{"edited":true,"cards":[{"key":"sys/status"}]},"traffic_interface":"eth0"}`))
	exchange(t, a, b)
	got, _ := b.GetPrefs(ctx, bid, "core")
	var m map[string]json.RawMessage
	json.Unmarshal(got, &m)
	if !strings.Contains(string(m["home"]), "sys/status") {
		t.Errorf("the Home layout did not travel: %s", got)
	}
	if string(m["traffic_interface"]) != `"eth9"` {
		t.Errorf("B's own preference was replaced: %s", got)
	}
	if v, _ := a.GetPrefs(ctx, id, "vpn"); v != nil {
		t.Errorf("a module's preferences travelled: %s", v)
	}
	// Changing a preference that is not Home's is not a change to share.
	before, _ := a.Accounts(ctx)
	a.SetPrefs(ctx, id, "core", json.RawMessage(`{"home":{"edited":true,"cards":[{"key":"sys/status"}]},"traffic_interface":"wg0"}`))
	after, _ := a.Accounts(ctx)
	if before.Accounts[0].Ver != after.Accounts[0].Ver {
		t.Error("a preference that is not Home's made a new version of the account")
	}
}

func TestRolesAndTheirPermissionsTravel(t *testing.T) {
	ctx := context.Background()
	a, b := panelStore(t, "aaaa"), panelStore(t, "bbbb")
	a.CreateUser(ctx, "admin", "", "a-long-enough-passphrase", []string{"admin"})
	if err := a.AddRoleGrants(ctx, "operator", []string{"apps.control"}); err != nil {
		t.Fatal(err)
	}
	// A role this panel has never had, and an account holding it.
	a.db.Exec(`INSERT INTO roles (name, description, builtin, ver_at, ver_by) VALUES ('family', 'Home users', 0, 5, 'aaaa')`)
	a.db.Exec(`INSERT INTO role_grants (role_id, pattern) SELECT id, 'apps.access' FROM roles WHERE name = 'family'`)
	a.CreateUser(ctx, "kid", "", "a-long-kid-passphrase", []string{"family"})
	exchange(t, a, b)
	roles, _ := b.ListRoles(ctx)
	var op, fam *Role
	for i := range roles {
		switch roles[i].Name {
		case "operator":
			op = &roles[i]
		case "family":
			fam = &roles[i]
		}
	}
	if op == nil || !slices.Contains(op.Grants, "apps.control") {
		t.Errorf("a changed role's permissions did not travel: %+v", op)
	}
	if fam == nil || !slices.Equal(fam.Grants, []string{"apps.access"}) {
		t.Errorf("a role made on the other panel did not travel: %+v", fam)
	}
	if u := userNamed(t, b, "kid"); u == nil || !slices.Equal(u.Roles, []string{"family"}) {
		t.Errorf("an account's role did not come with it: %+v", u)
	}
}

func TestSSHKeysTravelAndSaySo(t *testing.T) {
	ctx := context.Background()
	a, b := panelStore(t, "aaaa"), panelStore(t, "bbbb")
	id, _ := a.CreateUser(ctx, "robin", "", "a-long-enough-passphrase", []string{"admin"})
	b.CreateUser(ctx, "other", "", "another-long-passphrase", []string{"admin"})
	exchange(t, a, b)
	a.SetSSHKeys(ctx, id, []string{"ssh-ed25519 AAAA robin@laptop"})
	_, rb := exchange(t, a, b)
	if !slices.Equal(rb.KeysChanged, []string{"robin"}) {
		t.Errorf("keys changed: %v", rb.KeysChanged)
	}
	set, _ := b.Accounts(ctx)
	for _, x := range set.Accounts {
		if x.Username == "robin" && (x.SSHKeys == nil || len(*x.SSHKeys) != 1) {
			t.Errorf("the keys did not travel: %v", x.SSHKeys)
		}
		// Keys never read on the panel that has the account are not "none".
		if x.Username == "other" && x.SSHKeys != nil {
			t.Errorf("keys never read were sent as %v", *x.SSHKeys)
		}
	}
}

func TestTheFirstShareListsWhatDiffersAndKeepsWhatIsChosen(t *testing.T) {
	ctx := context.Background()
	a, b := panelStore(t, "aaaa"), panelStore(t, "bbbb")
	// Both have an admin, with passwords set apart: they clash, even the same password
	// (its hash is salted), and only the person can say which to keep.
	a.CreateUser(ctx, "admin", "Router admin", "a-long-enough-passphrase", []string{"admin"})
	b.CreateUser(ctx, "admin", "Pi admin", "another-long-passphrase", []string{"admin"})
	a.CreateUser(ctx, "maria", "", "a-long-maria-passphrase", []string{"operator"})
	b.CreateUser(ctx, "joe", "", "a-long-joe-passphrase", []string{"auditor"})
	sa, _ := a.Accounts(ctx)
	sb, _ := b.Accounts(ctx)
	cl := Clashes(sa, sb)
	if len(cl) != 1 || cl[0].Name != "admin" || cl[0].Here["display_name"] != "Router admin" || cl[0].There["display_name"] != "Pi admin" {
		t.Fatalf("clashes: %+v", cl)
	}
	b2, _ := json.Marshal(cl)
	if strings.Contains(string(b2), "pw_hash") || strings.Contains(string(b2), "$") {
		t.Errorf("a clash shows a secret: %s", b2)
	}
	// The Pi's admin is kept.
	if err := a.KeepTheirs(ctx, sb, "account", "admin"); err != nil {
		t.Fatal(err)
	}
	exchange(t, a, b)
	if u := userNamed(t, a, "admin"); u.DisplayName != "Pi admin" {
		t.Errorf("the router kept its own admin: %q", u.DisplayName)
	}
	if _, err := a.Authenticate(ctx, "admin", "another-long-passphrase", ""); err != nil {
		t.Errorf("the Pi's admin password does not sign in on the router: %v", err)
	}
	sameSets(t, a, b)
	if userNamed(t, b, "maria") == nil || userNamed(t, a, "joe") == nil {
		t.Error("accounts only one panel had were not copied")
	}
	// Keeping ours: ours wins on the other.
	c := panelStore(t, "cccc")
	c.CreateUser(ctx, "admin", "C admin", "a-long-c-passphrase", []string{"admin"})
	sb2, _ := b.Accounts(ctx)
	if err := c.KeepOurs(ctx, sb2, "account", "admin"); err != nil {
		t.Fatal(err)
	}
	exchange(t, c, b)
	if u := userNamed(t, b, "admin"); u.DisplayName != "C admin" {
		t.Errorf("keeping ours did not win: %q", u.DisplayName)
	}
}

func TestBuiltInRolesNobodyChangedDoNotClash(t *testing.T) {
	ctx := context.Background()
	a, b := panelStore(t, "aaaa"), panelStore(t, "bbbb")
	// As a newer panel's migrations would: a grant the older one lacks.
	a.db.Exec(`INSERT INTO role_grants (role_id, pattern) SELECT id, 'new.thing' FROM roles WHERE name = 'operator'`)
	sa, _ := a.Accounts(ctx)
	sb, _ := b.Accounts(ctx)
	if cl := Clashes(sa, sb); len(cl) != 0 {
		t.Errorf("unchanged built-in roles clash: %+v", cl)
	}
	// Changed on one panel, it does.
	a.AddRoleGrants(ctx, "operator", []string{"apps.control"})
	sa, _ = a.Accounts(ctx)
	if cl := Clashes(sa, sb); len(cl) != 1 || cl[0].Kind != "role" {
		t.Errorf("a changed role does not clash: %+v", cl)
	}
}

func TestEveryChangeHereIsANewVersion(t *testing.T) {
	ctx := context.Background()
	st := panelStore(t, "aaaa")
	id, _ := st.CreateUser(ctx, "robin", "", "a-long-enough-passphrase", []string{"admin"})
	st.CreateUser(ctx, "spare", "", "another-long-passphrase", []string{"admin"})
	touched := 0
	st.OnAccountsChanged(func() { touched++ })
	ver := func() Stamp {
		s, _ := st.Accounts(ctx)
		for _, a := range s.Accounts {
			if a.Username == "robin" {
				return a.Ver
			}
		}
		return Stamp{}
	}
	// In this order: Home is cleared after it is set.
	for _, c := range []struct {
		name   string
		change func() error
	}{
		{"password", func() error { return st.SetPassword(ctx, id, "a-new-long-passphrase") }},
		{"name", func() error { return st.SetDisplayName(ctx, id, "T") }},
		{"roles", func() error { return st.SetRoles(ctx, id, []string{"admin", "auditor"}) }},
		{"disabled", func() error { return st.SetDisabled(ctx, id, true) }},
		{"two-factor", func() error { return st.EnrolTOTP(ctx, id, "JBSWY3DPEHPK3PXP") }},
		{"ssh keys", func() error { return st.SetSSHKeys(ctx, id, []string{"ssh-ed25519 AAAA x"}) }},
		{"home", func() error { return st.SetPrefs(ctx, id, "core", json.RawMessage(`{"home":{"cards":[]}}`)) }},
		{"home cleared", func() error { return st.DeletePrefs(ctx, id, "core") }},
	} {
		name, change := c.name, c.change
		before, n := ver(), touched
		tick()
		if err := change(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if after := ver(); !after.After(before) || after.By != "aaaa" {
			t.Errorf("%s: version %+v after %+v", name, after, before)
		}
		if touched == n {
			t.Errorf("%s: nobody was told", name)
		}
	}
	before := touched
	st.AddRoleGrants(ctx, "auditor", []string{"x.read"})
	if touched == before {
		t.Error("a role's change: nobody was told")
	}
}

// A panel whose clock is behind still makes a change later than the one
// it replaces: the Pi keeps no time when off (decision 85).
func TestAChangeIsLaterThanTheOneItReplacesWhateverTheClock(t *testing.T) {
	ctx := context.Background()
	st := panelStore(t, "aaaa")
	id, _ := st.CreateUser(ctx, "robin", "", "a-long-enough-passphrase", []string{"admin"})
	future := time.Now().Add(time.Hour).UnixMilli()
	st.db.Exec(`UPDATE users SET ver_at = ?, ver_by = 'zzzz' WHERE id = ?`, future, id)
	st.SetDisplayName(ctx, id, "T")
	s, _ := st.Accounts(ctx)
	if v := s.Accounts[0].Ver; !v.After(Stamp{At: future, By: "zzzz"}) || v.By != "aaaa" {
		t.Errorf("a change here is %+v, not later than %d", v, future)
	}
	// And a deletion is later than the account it deletes.
	st.CreateUser(ctx, "spare", "", "another-long-passphrase", []string{"admin"})
	st.DeleteUser(ctx, id)
	s, _ = st.Accounts(ctx)
	for _, a := range s.Accounts {
		if a.Username == "robin" && (!a.Deleted || a.Ver.At <= future+1) {
			t.Errorf("the deletion is %+v", a)
		}
	}
}

/* Found in review (1.113.0), each a test. */

// An account whose role is not here is refused, not taken without it --
// which would then take the role away on the panel it came from.
func TestAnAccountWhoseRoleIsMissingIsRefusedNotStripped(t *testing.T) {
	ctx := context.Background()
	b := panelStore(t, "bbbb")
	b.CreateUser(ctx, "admin", "", "a-long-enough-passphrase", []string{"admin"})
	set := AccountSet{Accounts: []SharedAccount{{Username: "eve", PwHash: "$x$y", Roles: []string{"ops"},
		Ver: Stamp{At: time.Now().UnixMilli(), By: "aaaa"}}}}
	res, _ := b.MergeAccounts(ctx, set)
	if len(res.Refused) != 1 || !strings.Contains(res.Refused[0].What, "ops") || userNamed(t, b, "eve") != nil {
		t.Errorf("an account without its role: %+v, %+v", res, userNamed(t, b, "eve"))
	}
	// With its role, it is taken.
	set.Roles = []SharedRole{{Name: "ops", Grants: []string{"sys.access"}, Ver: Stamp{At: 1, By: "aaaa"}}}
	if res, _ := b.MergeAccounts(ctx, set); len(res.Refused) != 0 || userNamed(t, b, "eve") == nil {
		t.Errorf("with its role: %+v", res)
	}
}

// Full control stays held here, whatever arrives: not only a member of
// the admin role, but "**" itself.
func TestNothingThatArrivesTakesAwayFullControl(t *testing.T) {
	ctx := context.Background()
	b := panelStore(t, "bbbb")
	b.CreateUser(ctx, "admin", "", "a-long-enough-passphrase", []string{"admin"})
	res, _ := b.MergeAccounts(ctx, AccountSet{Roles: []SharedRole{{Name: "admin", Grants: []string{"core.log.read"},
		Ver: Stamp{At: time.Now().UnixMilli(), By: "aaaa"}}}})
	if len(res.Refused) != 1 {
		t.Errorf("a role that lost ** was taken: %+v", res)
	}
	// A grant that is not a permission is not taken either.
	res, _ = b.MergeAccounts(ctx, AccountSet{Roles: []SharedRole{{Name: "auditor", Grants: []string{"core..broken"},
		Ver: Stamp{At: time.Now().UnixMilli(), By: "aaaa"}}}})
	roles, _ := b.ListRoles(ctx)
	for _, r := range roles {
		if r.Name == "auditor" && slices.Contains(r.Grants, "core..broken") {
			t.Error("an invalid grant was taken")
		}
	}
}

// Deleted on one panel and there on the other is a choice at the first
// share, not a deletion that wins on its version.
func TestADeletionAndAnAccountClashAtTheFirstShare(t *testing.T) {
	ctx := context.Background()
	a, b := panelStore(t, "aaaa"), panelStore(t, "bbbb")
	a.CreateUser(ctx, "admin", "", "a-long-enough-passphrase", []string{"admin"})
	b.CreateUser(ctx, "admin", "", "a-long-enough-passphrase", []string{"admin"})
	id, _ := a.CreateUser(ctx, "bob", "", "a-long-bob-passphrase", []string{"auditor"})
	a.DeleteUser(ctx, id)
	b.CreateUser(ctx, "bob", "Bob", "another-bob-passphrase", []string{"auditor"})
	sa, _ := a.Accounts(ctx)
	sb, _ := b.Accounts(ctx)
	var bob *Clash
	for _, c := range Clashes(sa, sb) {
		if c.Name == "bob" {
			c := c
			bob = &c
		}
	}
	if bob == nil || bob.Here["deleted"] != true {
		t.Fatalf("bob deleted here and there on B does not clash: %+v", bob)
	}
	if err := a.KeepTheirs(ctx, sb, "account", "bob"); err != nil {
		t.Fatal(err)
	}
	exchange(t, a, b)
	if userNamed(t, b, "bob") == nil || userNamed(t, a, "bob") == nil {
		t.Error("keeping B's bob lost it")
	}
	// Keeping the deletion instead deletes it on both.
	c := panelStore(t, "cccc")
	c.CreateUser(ctx, "admin", "", "a-long-enough-passphrase", []string{"admin"})
	cid, _ := c.CreateUser(ctx, "bob", "", "a-long-bob-passphrase", []string{"auditor"})
	c.DeleteUser(ctx, cid)
	sb, _ = b.Accounts(ctx)
	if err := c.KeepOurs(ctx, sb, "account", "bob"); err != nil {
		t.Fatal(err)
	}
	exchange(t, c, b)
	if userNamed(t, b, "bob") != nil {
		t.Error("keeping the deletion did not delete bob on the other panel")
	}
}

// "Keep this panel's" wins even over a version from a clock ahead of ours.
func TestKeepingOursWinsOverAClockAhead(t *testing.T) {
	ctx := context.Background()
	a, b := panelStore(t, "aaaa"), panelStore(t, "bbbb")
	a.CreateUser(ctx, "admin", "Ours", "a-long-enough-passphrase", []string{"admin"})
	b.CreateUser(ctx, "admin", "Theirs", "a-long-enough-passphrase", []string{"admin"})
	b.db.Exec(`UPDATE users SET ver_at = ? WHERE username = 'admin'`, time.Now().Add(3*time.Hour).UnixMilli())
	sb, _ := b.Accounts(ctx)
	if err := a.KeepOurs(ctx, sb, "account", "admin"); err != nil {
		t.Fatal(err)
	}
	exchange(t, a, b)
	if u := userNamed(t, b, "admin"); u.DisplayName != "Ours" {
		t.Errorf("the choice lost to a clock ahead: %q", u.DisplayName)
	}
}

// A version from more than a day ahead is refused.
func TestAVersionFromFarAheadIsRefused(t *testing.T) {
	ctx := context.Background()
	b := panelStore(t, "bbbb")
	b.CreateUser(ctx, "admin", "", "a-long-enough-passphrase", []string{"admin"})
	far := time.Now().Add(400 * 24 * time.Hour).UnixMilli()
	res, _ := b.MergeAccounts(ctx, AccountSet{Accounts: []SharedAccount{{Username: "eve", PwHash: "$x$y",
		Ver: Stamp{At: far, By: "aaaa"}}}})
	if len(res.Refused) != 1 || !strings.Contains(res.Refused[0].What, "ahead") || userNamed(t, b, "eve") != nil {
		t.Errorf("a version from far ahead: %+v", res)
	}
}

// "No keys" from a panel says nothing about keys this one never read.
func TestNoKeysDoesNotEmptyKeysNeverRead(t *testing.T) {
	ctx := context.Background()
	b := panelStore(t, "bbbb")
	b.CreateUser(ctx, "robin", "", "a-long-enough-passphrase", []string{"admin"})
	none := []string{}
	res, _ := b.MergeAccounts(ctx, AccountSet{Accounts: []SharedAccount{{Username: "robin", PwHash: "$x$y",
		Roles: []string{"admin"}, SSHKeys: &none, Ver: Stamp{At: time.Now().UnixMilli() + 5, By: "aaaa"}}}})
	if len(res.Applied) != 1 || len(res.KeysChanged) != 0 {
		t.Errorf("no keys over keys never read: %+v", res)
	}
	some := []string{"ssh-ed25519 AAAA x"}
	res, _ = b.MergeAccounts(ctx, AccountSet{Accounts: []SharedAccount{{Username: "robin", PwHash: "$x$y",
		Roles: []string{"admin"}, SSHKeys: &some, Ver: Stamp{At: time.Now().UnixMilli() + 10, By: "aaaa"}}}})
	if len(res.KeysChanged) != 1 {
		t.Errorf("keys that arrived are not given to the machine: %+v", res)
	}
}

/* Second review (1.113.0). */

// A change that arrives keeps an enabled member of the admin role too, as
// a change made here must: or nobody could be disabled or deleted here.
func TestAnArrivingChangeKeepsAnAdministratorInTheAdminRole(t *testing.T) {
	ctx := context.Background()
	b := panelStore(t, "bbbb")
	b.CreateUser(ctx, "root", "", "a-long-enough-passphrase", []string{"admin"})
	b.db.Exec(`INSERT INTO roles (name, description, builtin) VALUES ('boss', '', 0)`)
	b.db.Exec(`INSERT INTO role_grants (role_id, pattern) SELECT id, '**' FROM roles WHERE name = 'boss'`)
	res, _ := b.MergeAccounts(ctx, AccountSet{Accounts: []SharedAccount{{Username: "root", PwHash: "$x$y",
		Roles: []string{"boss"}, Ver: Stamp{At: time.Now().UnixMilli() + 5, By: "aaaa"}}}})
	if len(res.Refused) != 1 {
		t.Errorf("the last admin moved out of the admin role: %+v", res)
	}
}

// A clock that was ahead does not split an item for good: this panel's
// own versions are dated now again, and the other panels take them.
func TestAClockThatWasAheadHeals(t *testing.T) {
	ctx := context.Background()
	a, b := panelStore(t, "aaaa"), panelStore(t, "bbbb")
	id, _ := a.CreateUser(ctx, "root", "", "a-long-enough-passphrase", []string{"admin"})
	exchange(t, a, b)
	year := time.Now().Add(365 * 24 * time.Hour).UnixMilli()
	a.db.Exec(`UPDATE users SET ver_at = ? WHERE id = ?`, year, id) // edited while the clock was a year ahead
	a.SetDisplayName(ctx, id, "from A")
	_, rb := exchange(t, a, b)
	if len(rb.Refused) != 1 {
		t.Fatalf("B took a version a year ahead: %+v", rb)
	}
	if n, err := a.HealClock(ctx); err != nil || n != 1 {
		t.Fatalf("healed %d: %v", n, err)
	}
	exchange(t, a, b)
	if u := userNamed(t, b, "root"); u.DisplayName != "from A" {
		t.Errorf("after healing, B has %q", u.DisplayName)
	}
	// Another panel's versions are not this one's to heal.
	b.db.Exec(`UPDATE users SET ver_at = ?, ver_by = 'cccc' WHERE username = 'root'`, year)
	if n, _ := b.HealClock(ctx); n != 0 {
		t.Errorf("healed %d versions made elsewhere", n)
	}
}

// "No keys" over keys never read leaves them unknown, to be read.
func TestNoKeysLeavesKeysNeverReadUnknown(t *testing.T) {
	ctx := context.Background()
	b := panelStore(t, "bbbb")
	b.CreateUser(ctx, "robin", "", "a-long-enough-passphrase", []string{"admin"})
	none := []string{}
	b.MergeAccounts(ctx, AccountSet{Accounts: []SharedAccount{{Username: "robin", PwHash: "$x$y",
		Roles: []string{"admin"}, SSHKeys: &none, Ver: Stamp{At: time.Now().UnixMilli() + 5, By: "aaaa"}}}})
	if names, _ := b.SSHKeysUnknown(ctx); !slices.Contains(names, "robin") {
		t.Error("no keys from elsewhere made keys never read here known as none")
	}
}
