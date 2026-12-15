package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

/* The household's records, from one panel to another (1.203.0, decision
 * 413): people keep their ids, so a schedule kept under "pause.person.N"
 * still names its person; replaced as a set; an older backup's blob, the
 * accounts alone, leaves them as they are. */
func TestTheHouseholdMovesWithTheBackup(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1793260000, 0)
	old, _ := testStore(t)
	gone, err := old.AddPerson(ctx, "Removed", "blue", "")
	if err != nil {
		t.Fatal(err)
	}
	mila, err := old.AddPerson(ctx, "Mila", "teal", "")
	if err != nil {
		t.Fatal(err)
	}
	old.RemovePerson(ctx, gone.ID) // so Mila's id is 2, not 1: kept, not renumbered
	old.SetDeviceOwner(ctx, "aa:bb:cc:00:00:23", mila.ID)
	old.SetDeviceLabel(ctx, "aa:bb:cc:00:00:23", "Mila's iPad", "tablet", "robin", now)
	old.SetDevicePlaces(ctx, []string{"aa:bb:cc:00:00:23"}, "home", "robin", now)
	old.HouseholdSet(ctx, "schedule.person.2", `{"school nights":"21:00"}`)
	recs, err := old.ExportRecordsForBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	users, _ := old.ExportUsersForBackup(ctx)
	blob, _ := json.Marshal(map[string]any{"users": users, "records": recs})

	// The new panel: its own person and a device it named, to be replaced.
	fresh, err := Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if _, err := fresh.AddPerson(ctx, "Someone", "blue", ""); err != nil {
		t.Fatal(err)
	}
	fresh.SetDeviceLabel(ctx, "ff:ff:ff:00:00:01", "theirs", "", "x", now)
	u, r, err := ParseBackupBlob(blob)
	if err != nil || len(u) != 1 || r == nil {
		t.Fatalf("the blob: %v %v %v", u, r, err)
	}
	if err := fresh.ReplaceUsersFromBackup(ctx, u); err != nil {
		t.Fatal(err)
	}
	if err := fresh.ReplaceRecordsFromBackup(ctx, r); err != nil {
		t.Fatal(err)
	}
	people, _ := fresh.People(ctx)
	if len(people) != 1 || people[0].Name != "Mila" || people[0].ID != mila.ID || mila.ID != 2 {
		t.Errorf("people: %+v (Mila was %d)", people, mila.ID)
	}
	labels, _ := fresh.DeviceLabels(ctx)
	if len(labels) != 1 || labels["aa:bb:cc:00:00:23"].Name != "Mila's iPad" {
		t.Errorf("labels: %+v", labels)
	}
	places, _ := fresh.DevicePlaces(ctx)
	if places["aa:bb:cc:00:00:23"].Place != "home" {
		t.Errorf("places: %+v", places)
	}
	if v, _ := fresh.HouseholdGet(ctx, "schedule.person.2"); v != `{"school nights":"21:00"}` {
		t.Errorf("the schedule: %q", v)
	}
	var owner int64
	fresh.db.QueryRowContext(ctx, `SELECT person_id FROM device_owner WHERE mac = ?`, "aa:bb:cc:00:00:23").Scan(&owner)
	if owner != mila.ID {
		t.Errorf("the iPad belongs to %d, not Mila (%d)", owner, mila.ID)
	}

	// An older backup: the accounts alone, and the records left as they are.
	oldShape, _ := json.Marshal(users)
	u, r, err = ParseBackupBlob(oldShape)
	if err != nil || len(u) != 1 || r != nil {
		t.Fatalf("an older blob: %v %v %v", u, r, err)
	}
	if err := fresh.ReplaceRecordsFromBackup(ctx, r); err != nil {
		t.Fatal(err)
	}
	if people, _ := fresh.People(ctx); len(people) != 1 {
		t.Error("an older backup took the people away")
	}

	// A device given to a person the backup doesn't have: refused, nothing changed.
	bad := &BackupRecords{People: []BackupPerson{{ID: 9, Name: "X"}}, Owners: []BackupOwner{{MAC: "aa:bb:cc:00:00:99", PersonID: 4}}}
	if err := fresh.ReplaceRecordsFromBackup(ctx, bad); err == nil {
		t.Error("an owner with no person was taken")
	}
	if people, _ := fresh.People(ctx); len(people) != 1 || people[0].Name != "Mila" {
		t.Error("a refused set changed something")
	}
}
