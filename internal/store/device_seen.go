package store

import (
	"context"
	"strings"
	"time"
)

// DeviceSeen is when the panel last saw one device, and where.
//
// FirstSeen is kept as well as LastSeen because "new on this network" is a
// question the clients page will want to answer and cannot reconstruct
// later: once a device has been seen twice, the information that its first
// sighting was five minutes ago is gone unless it was written down the
// first time.
type DeviceSeen struct {
	MAC       string    `json:"mac"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`

	// LastAddr and LastIface are where the device was when it was last
	// seen, so a device currently absent from the neighbour table can be
	// shown with the address it last held rather than as a bare MAC.
	// Overwritten on each sighting; not a history.
	LastAddr  string `json:"last_addr,omitempty"`
	LastIface string `json:"last_iface,omitempty"`

	/* Name is what the device called itself over DHCP.
	 *
	 * From the device, so neither unique nor trustworthy -- a label, and
	 * every page uses it as one. Nothing keys on it. */
	Name string `json:"name,omitempty"`
}

// RecordDevicesSeen marks every MAC in the batch as seen now, inserting a
// row for any it has not seen before and updating last_ts for the rest.
//
// A batch rather than one call per device: the caller has the whole
// neighbour table in hand, every device in it was seen at the same moment,
// and a transaction means a reader never observes half a sweep.
//
// addrs and ifaces are optional per-MAC detail, keyed the same way; a MAC
// absent from either keeps whatever was recorded before rather than having
// it blanked. That matters because presence and address come from the same
// sweep but a device can legitimately be present with no usable address.
//
// It says which of them it had never seen (1.100.0: Home's Activity card
// says "a new device"), and whether it had seen none at all before -- the
// first sweep of a fresh install, when every device is new and a line for
// each would say nothing.
func (s *Store) RecordDevicesSeen(ctx context.Context, macs []string, addrs, ifaces, names map[string]string) (added []string, wasEmpty bool, err error) {
	if len(macs) == 0 {
		return nil, false, nil
	}
	now := time.Now().Unix()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()

	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM net_device_seen`).Scan(&count); err != nil {
		return nil, false, err
	}
	known, err := tx.PrepareContext(ctx, `SELECT COUNT(*) FROM net_device_seen WHERE mac = ?`)
	if err != nil {
		return nil, false, err
	}
	defer known.Close()

	// ON CONFLICT rather than a read-then-write: the insert and the update
	// are one statement, so two sweeps racing cannot interleave into a lost
	// first_ts. COALESCE on the excluded value keeps a previously-recorded
	// address when this sweep has none for that MAC.
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO net_device_seen (mac, first_ts, last_ts, last_addr, last_iface, name)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(mac) DO UPDATE SET
			last_ts    = excluded.last_ts,
			last_addr  = CASE WHEN excluded.last_addr  = '' THEN net_device_seen.last_addr  ELSE excluded.last_addr  END,
			/* A sighting with no name leaves the stored one alone: the
			 * neighbour table reports a device whether or not DHCP gave
			 * it a name, so overwriting would erase the name every time
			 * the device was seen by ARP alone. */
			name       = CASE WHEN excluded.name       = '' THEN net_device_seen.name       ELSE excluded.name       END,
			last_iface = CASE WHEN excluded.last_iface = '' THEN net_device_seen.last_iface ELSE excluded.last_iface END`)
	if err != nil {
		return nil, false, err
	}
	defer stmt.Close()

	seen := map[string]bool{}
	for _, mac := range macs {
		mac = strings.ToLower(strings.TrimSpace(mac))
		if mac == "" || seen[mac] {
			continue
		}
		seen[mac] = true
		var n int
		if err := known.QueryRowContext(ctx, mac).Scan(&n); err != nil {
			return nil, false, err
		}
		if n == 0 {
			added = append(added, mac)
		}
		if _, err := stmt.ExecContext(ctx, mac, now, now, addrs[mac], ifaces[mac], names[mac]); err != nil {
			return nil, false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return added, count == 0, nil
}

// DevicesSeen returns every device the panel has ever recorded, most
// recently seen first.
//
// No retention window and no pruning, deliberately. A device seen once a
// year ago is still the answer to "have I ever seen this MAC", and the
// table grows by one row per distinct device that has ever been on the
// network -- bounded by how many devices exist, not by time. If that ever
// needs a limit it should be a deliberate "forget devices not seen in N
// months" policy with its own reasoning, not a retention window copied
// from net_traffic, which prunes for a completely different reason (rows
// per interface per minute, unbounded in time).
func (s *Store) DevicesSeen(ctx context.Context) ([]DeviceSeen, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT mac, first_ts, last_ts, last_addr, last_iface, COALESCE(name, '')
		   FROM net_device_seen
		  ORDER BY last_ts DESC, mac ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []DeviceSeen
	for rows.Next() {
		var d DeviceSeen
		var first, last int64
		if err := rows.Scan(&d.MAC, &first, &last, &d.LastAddr, &d.LastIface, &d.Name); err != nil {
			return nil, err
		}
		d.FirstSeen = time.Unix(first, 0).UTC()
		d.LastSeen = time.Unix(last, 0).UTC()
		out = append(out, d)
	}
	return out, rows.Err()
}

/* DevicesSeenCounts is the Home Clients card's view of the record
 * (1.189.0): how many devices it holds, how many were last seen at or after
 * weekAgo and first seen at or after hourAgo, and when each of macs was last
 * seen, of those it holds. Counted by SQLite rather than by reading every
 * row there has ever been into memory -- which the card did every two
 * seconds, of a table that is never pruned. */
func (s *Store) DevicesSeenCounts(ctx context.Context, macs []string, weekAgo, hourAgo time.Time) (recorded, week, joined int, lastOf map[string]time.Time, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(last_ts >= ?), 0), COALESCE(SUM(first_ts >= ?), 0) FROM net_device_seen`,
		ceilUnix(weekAgo), ceilUnix(hourAgo)).Scan(&recorded, &week, &joined)
	if err != nil {
		return 0, 0, 0, nil, err
	}
	lastOf = map[string]time.Time{}
	// A few hundred at a time, well inside SQLite's limit on parameters.
	for len(macs) > 0 {
		n := min(len(macs), 400)
		args := make([]any, n)
		for i, m := range macs[:n] {
			args[i] = strings.ToLower(strings.TrimSpace(m))
		}
		rows, qerr := s.db.QueryContext(ctx,
			`SELECT mac, last_ts FROM net_device_seen WHERE mac IN (?`+strings.Repeat(",?", n-1)+`)`, args...)
		if qerr != nil {
			return 0, 0, 0, nil, qerr
		}
		for rows.Next() {
			var mac string
			var last int64
			if err := rows.Scan(&mac, &last); err != nil {
				rows.Close()
				return 0, 0, 0, nil, err
			}
			lastOf[mac] = time.Unix(last, 0).UTC()
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return 0, 0, 0, nil, err
		}
		rows.Close()
		macs = macs[n:]
	}
	return recorded, week, joined, lastOf, nil
}

/* ceilUnix is t in whole seconds, rounded up: the record keeps seconds, and
 * "at or after t" of a time with a fraction is at or after the next second
 * -- as comparing the times themselves said. */
func ceilUnix(t time.Time) int64 {
	u := t.Unix()
	if t.Nanosecond() > 0 {
		u++
	}
	return u
}

// DeviceSeenByMAC indexes DevicesSeen for joining against a client list
// already keyed on the hardware address.
func (s *Store) DeviceSeenByMAC(ctx context.Context) (map[string]DeviceSeen, error) {
	list, err := s.DevicesSeen(ctx)
	if err != nil {
		return nil, err
	}
	byMAC := make(map[string]DeviceSeen, len(list))
	for _, d := range list {
		byMAC[d.MAC] = d
	}
	return byMAC, nil
}

/* ForgetDevice forgets a device that is gone (1.224.0; the operator,
 * 2 December 2026: "Sometimes I want to remove or reassign a device that
 * is offline"): when it was seen, its name, whose it is, where it
 * belongs, its rules and its rooms. Its data use stays, so the month's
 * totals and each person's do not change after the fact (his "2. Yes").
 * Says whether there was anything to forget. */
func (s *Store) ForgetDevice(ctx context.Context, mac string) (bool, error) {
	mac = strings.ToLower(mac)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	any := false
	for _, t := range []string{"net_device_seen", "device_labels", "device_owner", "device_places", "device_rules", "device_rooms"} {
		res, err := tx.ExecContext(ctx, `DELETE FROM `+t+` WHERE mac = ?`, mac)
		if err != nil {
			return false, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			any = true
		}
	}
	return any, tx.Commit()
}
