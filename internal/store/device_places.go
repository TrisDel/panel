package store

import (
	"context"
	"errors"
	"strings"
	"time"
)

/* Where a device belongs (1.199.0; decisions 401-405): nothing new is
 * trusted until somebody says. A device with a place is sorted; one with
 * none -- and nobody it belongs to -- is new. */

// The places a device may be sorted into.
const (
	PlaceHome     = "home"
	PlaceIsolated = "isolated"
	PlaceGuest    = "guest"
	PlaceBlocked  = "blocked"
)

// ValidPlace says whether p is one of them.
func ValidPlace(p string) bool {
	switch p {
	case PlaceHome, PlaceIsolated, PlaceGuest, PlaceBlocked:
		return true
	}
	return false
}

// DevicePlace is one device's.
type DevicePlace struct {
	MAC   string    `json:"mac"`
	Place string    `json:"place"`
	SetBy string    `json:"set_by,omitempty"`
	SetAt time.Time `json:"set_at"`
}

// ErrDevicePlace is a device or a place that will not do.
var ErrDevicePlace = errors.New("a device's hardware address, and home, isolated, guest or blocked")

// DevicePlaces is every device sorted, by hardware address.
func (s *Store) DevicePlaces(ctx context.Context) (map[string]DevicePlace, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT mac, place, set_by, set_at FROM device_places`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]DevicePlace{}
	for rows.Next() {
		var p DevicePlace
		var at int64
		if err := rows.Scan(&p.MAC, &p.Place, &p.SetBy, &at); err != nil {
			return nil, err
		}
		p.SetAt = time.Unix(at, 0).UTC()
		out[p.MAC] = p
	}
	return out, rows.Err()
}

/* SetDevicePlaces sorts each of macs into place, in one go -- the first
 * look's many at once; "" takes the place away, and the device is new
 * again. */
func (s *Store) SetDevicePlaces(ctx context.Context, macs []string, place, by string, now time.Time) error {
	if len(macs) == 0 || len(macs) > 500 || (place != "" && !ValidPlace(place)) {
		return ErrDevicePlace
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, m := range macs {
		m = strings.ToLower(strings.TrimSpace(m))
		if !labelMACRE.MatchString(m) {
			return ErrDevicePlace
		}
		if place == "" {
			_, err = tx.ExecContext(ctx, `DELETE FROM device_places WHERE mac = ?`, m)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO device_places (mac, place, set_by, set_at) VALUES (?, ?, ?, ?)
				ON CONFLICT(mac) DO UPDATE SET place = excluded.place, set_by = excluded.set_by, set_at = excluded.set_at`,
				m, place, by, now.Unix())
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
