package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

/* The household page's records (1.125.0; decisions 145-151): the people
 * who live here, which devices are whose, and a few facts kept between
 * requests. */

// Person is one person of the household.
type Person struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Colour   string `json:"colour"`
	Username string `json:"username,omitempty"` // the panel account that is them, if any
	Devices  int    `json:"devices"`
	// Role: RoleGrownUp, RoleChild, or "" -- not said (1.217.0).
	Role string `json:"role"`
}

// A person's role (1.217.0).
const (
	RoleGrownUp = "grown-up"
	RoleChild   = "child"
)

// ErrPersonRole is a role that is neither.
var ErrPersonRole = errors.New("a person is a grown-up or a child")

// PersonColours are the colours a person may have: the panel's own, each
// readable on its wash in both themes.
var PersonColours = []string{"blue", "violet", "green", "amber", "teal", "grey"}

const maxPersonName = 40

// macRE is a hardware address as the panel writes them: six lower-case pairs.
var macRE = regexp.MustCompile(`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`)

var (
	ErrPersonExists  = errors.New("there is already a person with that name")
	ErrPersonMissing = errors.New("there is no such person")
)

func checkPerson(name, colour string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxPersonName {
		return "", fmt.Errorf("a name is 1 to %d characters", maxPersonName)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("a name has no control characters")
		}
	}
	ok := false
	for _, c := range PersonColours {
		ok = ok || c == colour
	}
	if !ok {
		return "", fmt.Errorf("a colour is one of %s", strings.Join(PersonColours, ", "))
	}
	return name, nil
}

// People are the household's people, by name, with how many devices each has.
func (s *Store) People(ctx context.Context) ([]Person, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.id, p.name, p.colour, p.username,
		(SELECT COUNT(*) FROM device_owner d WHERE d.person_id = p.id), p.role
		FROM people p ORDER BY p.name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Person{}
	for rows.Next() {
		var p Person
		if err := rows.Scan(&p.ID, &p.Name, &p.Colour, &p.Username, &p.Devices, &p.Role); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// AddPerson adds one.
func (s *Store) AddPerson(ctx context.Context, name, colour, username string) (Person, error) {
	name, err := checkPerson(name, colour)
	if err != nil {
		return Person{}, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO people (name, colour, username, created_at) VALUES (?, ?, ?, ?)`,
		name, colour, strings.TrimSpace(username), time.Now().Unix())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return Person{}, ErrPersonExists
		}
		return Person{}, err
	}
	id, _ := res.LastInsertId()
	return Person{ID: id, Name: name, Colour: colour, Username: strings.TrimSpace(username)}, nil
}

// UpdatePerson changes one's name, colour and account.
func (s *Store) UpdatePerson(ctx context.Context, id int64, name, colour, username string) error {
	name, err := checkPerson(name, colour)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE people SET name = ?, colour = ?, username = ? WHERE id = ?`,
		name, colour, strings.TrimSpace(username), id)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return ErrPersonExists
		}
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrPersonMissing
	}
	return nil
}

// SetPersonRole says whether one is a grown-up or a child; "" takes it back to the guess.
func (s *Store) SetPersonRole(ctx context.Context, id int64, role string) error {
	if role != "" && role != RoleGrownUp && role != RoleChild {
		return ErrPersonRole
	}
	res, err := s.db.ExecContext(ctx, `UPDATE people SET role = ? WHERE id = ?`, role, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrPersonMissing
	}
	return nil
}

// RemovePerson removes one; their devices belong to the house again.
func (s *Store) RemovePerson(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM people WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrPersonMissing
	}
	return nil
}

// DeviceOwners is every assigned device: hardware address to person.
func (s *Store) DeviceOwners(ctx context.Context) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT mac, person_id FROM device_owner`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var mac string
		var id int64
		if err := rows.Scan(&mac, &id); err != nil {
			return nil, err
		}
		out[mac] = id
	}
	return out, rows.Err()
}

// SetDeviceOwner gives a device to a person, or to the house (0).
func (s *Store) SetDeviceOwner(ctx context.Context, mac string, personID int64) error {
	mac = strings.ToLower(strings.TrimSpace(mac))
	if !macRE.MatchString(mac) {
		return fmt.Errorf("%q is not a hardware address", mac)
	}
	if personID == 0 {
		_, err := s.db.ExecContext(ctx, `DELETE FROM device_owner WHERE mac = ?`, mac)
		return err
	}
	var one int
	if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM people WHERE id = ?`, personID).Scan(&one); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPersonMissing
		}
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO device_owner (mac, person_id) VALUES (?, ?)
		ON CONFLICT(mac) DO UPDATE SET person_id = excluded.person_id`, mac, personID)
	return err
}

// HouseholdGet is one kept fact, or "".
func (s *Store) HouseholdGet(ctx context.Context, k string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT v FROM household_state WHERE k = ?`, k).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// HouseholdSet keeps one fact; "" forgets it.
func (s *Store) HouseholdSet(ctx context.Context, k, v string) error {
	if v == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM household_state WHERE k = ?`, k)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO household_state (k, v) VALUES (?, ?)
		ON CONFLICT(k) DO UPDATE SET v = excluded.v`, k, v)
	return err
}
