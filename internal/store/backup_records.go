package store

import (
	"context"
	"encoding/json"
	"fmt"
)

/* The household's records in a backup (1.203.0; design/appliances.md,
 * decision 413).
 *
 * The operator, moving his router from a NanoPi R5S to a Protectli FW2B:
 * a backup carried the settings and the accounts and nothing he had told
 * panel about his home -- every device unnamed after a restore, the
 * people and their devices gone, the pause schedules and daily internet
 * time with them. These are the tables that hold it.
 *
 * People keep their ids: the schedules and internet time in
 * household_state are kept under a person's id ("pause.person.3"), and
 * device_owner names it. Restored as a set, like the accounts: what the
 * backup has replaces what is here.
 *
 * Not here, deliberately: what was seen (net_device_seen, the traffic,
 * the outages, the activity) -- a record of one machine, like the audit
 * trail -- and each account's view preferences (user_prefs), kept by an
 * account's id, which a restore of the accounts doesn't keep. */

// BackupRecords is the household's tables, as a backup carries them.
type BackupRecords struct {
	People    []BackupPerson   `json:"people"`
	Owners    []BackupOwner    `json:"owners"`
	Labels    []BackupLabel    `json:"labels"`
	Places    []BackupPlace    `json:"places"`
	Household []BackupKeyValue `json:"household"`
}

type BackupPerson struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Colour    string `json:"colour,omitempty"`
	Username  string `json:"username,omitempty"`
	CreatedAt int64  `json:"created_at"`
}

type BackupOwner struct {
	MAC      string `json:"mac"`
	PersonID int64  `json:"person_id"`
}

type BackupLabel struct {
	MAC   string `json:"mac"`
	Name  string `json:"name,omitempty"`
	Kind  string `json:"kind,omitempty"`
	SetBy string `json:"set_by,omitempty"`
	SetAt int64  `json:"set_at"`
}

type BackupPlace struct {
	MAC   string `json:"mac"`
	Place string `json:"place"`
	SetBy string `json:"set_by,omitempty"`
	SetAt int64  `json:"set_at"`
}

type BackupKeyValue struct {
	K string `json:"k"`
	V string `json:"v"`
}

// ExportRecordsForBackup reads the household's tables.
func (s *Store) ExportRecordsForBackup(ctx context.Context) (*BackupRecords, error) {
	r := &BackupRecords{People: []BackupPerson{}, Owners: []BackupOwner{}, Labels: []BackupLabel{},
		Places: []BackupPlace{}, Household: []BackupKeyValue{}}
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, colour, username, created_at FROM people ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p BackupPerson
		if err := rows.Scan(&p.ID, &p.Name, &p.Colour, &p.Username, &p.CreatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		r.People = append(r.People, p)
	}
	rows.Close()
	rows, err = s.db.QueryContext(ctx, `SELECT mac, person_id FROM device_owner ORDER BY mac`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var o BackupOwner
		if err := rows.Scan(&o.MAC, &o.PersonID); err != nil {
			rows.Close()
			return nil, err
		}
		r.Owners = append(r.Owners, o)
	}
	rows.Close()
	rows, err = s.db.QueryContext(ctx, `SELECT mac, name, kind, set_by, set_at FROM device_labels ORDER BY mac`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var l BackupLabel
		if err := rows.Scan(&l.MAC, &l.Name, &l.Kind, &l.SetBy, &l.SetAt); err != nil {
			rows.Close()
			return nil, err
		}
		r.Labels = append(r.Labels, l)
	}
	rows.Close()
	rows, err = s.db.QueryContext(ctx, `SELECT mac, place, set_by, set_at FROM device_places ORDER BY mac`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p BackupPlace
		if err := rows.Scan(&p.MAC, &p.Place, &p.SetBy, &p.SetAt); err != nil {
			rows.Close()
			return nil, err
		}
		r.Places = append(r.Places, p)
	}
	rows.Close()
	rows, err = s.db.QueryContext(ctx, `SELECT k, v FROM household_state ORDER BY k`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var kv BackupKeyValue
		if err := rows.Scan(&kv.K, &kv.V); err != nil {
			rows.Close()
			return nil, err
		}
		r.Household = append(r.Household, kv)
	}
	rows.Close()
	return r, rows.Err()
}

/* ReplaceRecordsFromBackup puts the household's tables as the backup has
 * them, in one transaction: all of them, or none. An owner naming a person
 * the backup doesn't have is refused rather than left dangling. */
func (s *Store) ReplaceRecordsFromBackup(ctx context.Context, r *BackupRecords) error {
	if r == nil {
		return nil
	}
	ids := map[int64]bool{}
	for _, p := range r.People {
		if p.Name == "" {
			return fmt.Errorf("a person in the backup has no name")
		}
		ids[p.ID] = true
	}
	for _, o := range r.Owners {
		if !ids[o.PersonID] {
			return fmt.Errorf("the backup gives %s to a person it doesn't have", o.MAC)
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{`DELETE FROM device_owner`, `DELETE FROM people`, `DELETE FROM device_labels`,
		`DELETE FROM device_places`, `DELETE FROM household_state`} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	for _, p := range r.People {
		if _, err := tx.ExecContext(ctx, `INSERT INTO people (id, name, colour, username, created_at) VALUES (?, ?, ?, ?, ?)`,
			p.ID, p.Name, p.Colour, p.Username, p.CreatedAt); err != nil {
			return fmt.Errorf("putting back %s: %w", p.Name, err)
		}
	}
	for _, o := range r.Owners {
		if _, err := tx.ExecContext(ctx, `INSERT INTO device_owner (mac, person_id) VALUES (?, ?)`, o.MAC, o.PersonID); err != nil {
			return err
		}
	}
	for _, l := range r.Labels {
		if _, err := tx.ExecContext(ctx, `INSERT INTO device_labels (mac, name, kind, set_by, set_at) VALUES (?, ?, ?, ?, ?)`,
			l.MAC, l.Name, l.Kind, l.SetBy, l.SetAt); err != nil {
			return err
		}
	}
	for _, p := range r.Places {
		if _, err := tx.ExecContext(ctx, `INSERT INTO device_places (mac, place, set_by, set_at) VALUES (?, ?, ?, ?)`,
			p.MAC, p.Place, p.SetBy, p.SetAt); err != nil {
			return err
		}
	}
	for _, kv := range r.Household {
		if _, err := tx.ExecContext(ctx, `INSERT INTO household_state (k, v) VALUES (?, ?)`, kv.K, kv.V); err != nil {
			return err
		}
	}
	return tx.Commit()
}

/* ParseBackupBlob reads the database's part of a backup: since 1.203.0
 * {"users": [...], "records": {...}}; before, the accounts alone, whose
 * records are nil -- left as they are here. */
func ParseBackupBlob(raw []byte) ([]BackupUser, *BackupRecords, error) {
	var users []BackupUser
	if len(raw) > 0 && raw[0] == '{' {
		var both struct {
			Users   []BackupUser   `json:"users"`
			Records *BackupRecords `json:"records"`
		}
		if err := json.Unmarshal(raw, &both); err != nil {
			return nil, nil, err
		}
		return both.Users, both.Records, nil
	}
	if err := json.Unmarshal(raw, &users); err != nil {
		return nil, nil, err
	}
	return users, nil, nil
}
