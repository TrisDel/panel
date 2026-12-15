package store

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

/* People and whose devices are whose (1.125.0): names unique and sane,
 * a colour from the panel's set, a removed person's devices back to the
 * house, an unknown person refused, and the household role made with only
 * its page, its actions and the live updates. */
func TestPeopleAndOwners(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()
	anna, err := s.AddPerson(ctx, "  Anna ", "blue", "anna")
	if err != nil || anna.Name != "Anna" || anna.ID == 0 {
		t.Fatalf("add: %+v %v", anna, err)
	}
	if _, err := s.AddPerson(ctx, "Anna", "green", ""); !errors.Is(err, ErrPersonExists) {
		t.Errorf("a second Anna: %v", err)
	}
	if _, err := s.AddPerson(ctx, "Robin", "pink", ""); err == nil {
		t.Error("a colour not in the set was taken")
	}
	if _, err := s.AddPerson(ctx, "", "blue", ""); err == nil {
		t.Error("an empty name was taken")
	}
	if _, err := s.AddPerson(ctx, "a\x07b", "blue", ""); err == nil {
		t.Error("a control character was taken")
	}
	robin, _ := s.AddPerson(ctx, "Robin", "violet", "robin")

	if err := s.SetDeviceOwner(ctx, "AA:BB:CC:DD:EE:01", anna.ID); err != nil {
		t.Fatal(err)
	}
	s.SetDeviceOwner(ctx, "aa:bb:cc:dd:ee:02", anna.ID)
	s.SetDeviceOwner(ctx, "aa:bb:cc:dd:ee:03", robin.ID)
	if err := s.SetDeviceOwner(ctx, "aa:bb:cc:dd:ee:02", robin.ID); err != nil { // moved
		t.Fatal(err)
	}
	if err := s.SetDeviceOwner(ctx, "not-a-mac", anna.ID); err == nil {
		t.Error("a bad hardware address was taken")
	}
	if err := s.SetDeviceOwner(ctx, "aa:bb:cc:dd:ee:09", 999); !errors.Is(err, ErrPersonMissing) {
		t.Errorf("an unknown person: %v", err)
	}
	own, _ := s.DeviceOwners(ctx)
	if own["aa:bb:cc:dd:ee:01"] != anna.ID || own["aa:bb:cc:dd:ee:02"] != robin.ID || len(own) != 3 {
		t.Errorf("owners: %v", own)
	}
	people, _ := s.People(ctx)
	if len(people) != 2 || people[0].Name != "Anna" || people[0].Devices != 1 || people[1].Devices != 2 || people[0].Username != "anna" {
		t.Errorf("people: %+v", people)
	}
	// Back to the house.
	s.SetDeviceOwner(ctx, "aa:bb:cc:dd:ee:03", 0)
	if err := s.RemovePerson(ctx, robin.ID); err != nil {
		t.Fatal(err)
	}
	own, _ = s.DeviceOwners(ctx)
	if len(own) != 1 {
		t.Errorf("a removed person's devices did not go back to the house: %v", own)
	}
	if err := s.UpdatePerson(ctx, anna.ID, "Anna B", "teal", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdatePerson(ctx, 999, "X", "teal", ""); !errors.Is(err, ErrPersonMissing) {
		t.Errorf("updating nobody: %v", err)
	}

	// Kept facts.
	s.HouseholdSet(ctx, "ads_until", "123")
	if v, _ := s.HouseholdGet(ctx, "ads_until"); v != "123" {
		t.Errorf("kept: %q", v)
	}
	s.HouseholdSet(ctx, "ads_until", "")
	if v, _ := s.HouseholdGet(ctx, "ads_until"); v != "" {
		t.Errorf("forgotten: %q", v)
	}

	// The role.
	roles, err := s.ListRoles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range roles {
		// Recent kept for who read it with the audit trail (1.171.0): its own permission now.
		if r.Name == "auditor" && !strings.Contains(" "+strings.Join(r.Grants, " ")+" ", " core.activity.read ") {
			t.Errorf("the auditor lost Activity's Recent: %v", r.Grants)
		}
		if r.Name == "operator" && strings.Contains(strings.Join(r.Grants, " "), "core.activity.read") {
			t.Errorf("the operator, who never read the audit trail, was given Recent: %v", r.Grants)
		}
		if r.Name == "household" {
			found = true
			/* Its page and its actions, and since 1.171.0 (decisions
			 * 304-306) the main pages to look at: nothing that writes,
			 * no accounts, logs, audit trail, VPN or Wi-Fi. */
			want := "apps.access containers.access core.activity.read core.event.subscribe core.household.act core.household.read core.module.read nas.access net.access sys.access"
			if !r.Builtin || strings.Join(r.Grants, " ") != want || !strings.HasPrefix(r.Description, "The household page first, and the main pages to look at") {
				t.Errorf("household role: %+v", r)
			}
		}
	}
	if !found {
		t.Error("no household role")
	}
}

/* The household role already here before 0017 runs (1.125.1): taken from
 * a panel that updated first, which shares its roles. The migration must
 * not stop at the name -- on the operator's router it did, and panel-api
 * never started. Made by undoing 0017 on a fresh database and putting the
 * role back the way a merge from another panel would. */
func TestHouseholdRoleArrivedFirst(t *testing.T) {
	path := filepath.Join(t.TempDir(), "panel.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, q := range []string{
		`DELETE FROM schema_migrations WHERE name LIKE '%0017_household.sql'`,
		// people's role (0035) is a column of the table dropped here: made again with it.
		`DELETE FROM schema_migrations WHERE name LIKE '%0035_person_role.sql'`,
		`DROP TABLE device_owner`, `DROP TABLE people`, `DROP TABLE household_state`,
		`DELETE FROM roles WHERE name = 'household'`,
	} {
		if _, err := st.db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// As MergeAccounts writes a role another panel shares: not built in, its grants.
	if err := applyRoleTx2(ctx, st, SharedRole{Name: "household", Description: "from the media box",
		Grants: []string{"core.household.read", "core.household.act", "core.event.subscribe"}}); err != nil {
		t.Fatal(err)
	}
	st.Close()

	st, err = Open(path)
	if err != nil {
		t.Fatalf("the update stops at a role another panel shared first: %v", err)
	}
	defer st.Close()
	var builtin, grants int
	st.db.QueryRowContext(ctx, `SELECT builtin FROM roles WHERE name = 'household'`).Scan(&builtin)
	st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM role_grants rg JOIN roles r ON r.id = rg.role_id WHERE r.name = 'household'`).Scan(&grants)
	if builtin != 1 || grants != 3 {
		t.Errorf("household: builtin %d, %d grants", builtin, grants)
	}
	if _, err := st.People(ctx); err != nil {
		t.Errorf("people: %v", err)
	}
}

func applyRoleTx2(ctx context.Context, st *Store, r SharedRole) error {
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := applyRoleTx(ctx, tx, r); err != nil {
		return err
	}
	return tx.Commit()
}

/* Every migration after accounts came to be shared (0013) that makes a
 * role must take one already there (1.125.1): the panel may have it from
 * another, updated first. A role made with a plain INSERT, or grants
 * without OR IGNORE, stops panel-api at start on the second panel. */
func TestRolesMadeByMigrationsTolerateSharedOnes(t *testing.T) {
	entries, err := fs.Glob(schemaFS, "schema/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	roleIns := regexp.MustCompile(`(?is)INSERT\s+INTO\s+roles\b.*?;`)
	grantIns := regexp.MustCompile(`(?i)INSERT\s+INTO\s+role_grants\b`)
	for _, name := range entries {
		if filepath.Base(name) <= "0013" {
			continue
		}
		b, _ := schemaFS.ReadFile(name)
		body := string(b)
		for _, ins := range roleIns.FindAllString(body, -1) {
			if !strings.Contains(strings.ToUpper(ins), "ON CONFLICT") {
				t.Errorf("%s makes a role with no ON CONFLICT: a panel that took it from another stops here", name)
			}
		}
		if grantIns.MatchString(body) {
			t.Errorf("%s adds role grants without OR IGNORE", name)
		}
	}
}
