package store

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

/* Whether a device follows its person's rules, and the room of one
 * nobody owns (1.216.0; schema 0034). */

// DeviceRules is every answer given, by hardware address: true, the device is free of its person's rules.
func (s *Store) DeviceRules(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT mac, free FROM device_rules`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var mac string
		var free int
		if err := rows.Scan(&mac, &free); err != nil {
			return nil, err
		}
		out[mac] = free != 0
	}
	return out, rows.Err()
}

// SetDeviceFree records the answer for a device: free of its person's rules, or not.
func (s *Store) SetDeviceFree(ctx context.Context, mac string, free bool, by string) error {
	mac = strings.ToLower(strings.TrimSpace(mac))
	if !macRE.MatchString(mac) {
		return errors.New(mac + " is not a hardware address")
	}
	v := 0
	if free {
		v = 1
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO device_rules (mac, free, set_by, set_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(mac) DO UPDATE SET free = excluded.free, set_by = excluded.set_by, set_at = excluded.set_at`,
		mac, v, by, time.Now().Unix())
	return err
}

// MaxRoomName is the longest a room's name may be.
const MaxRoomName = 30

// ErrRoomName is a room's name that will not do.
var ErrRoomName = errors.New("a room's name is up to 30 characters")

// DeviceRooms is every room given, by hardware address.
func (s *Store) DeviceRooms(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT mac, room FROM device_rooms`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var mac, room string
		if err := rows.Scan(&mac, &room); err != nil {
			return nil, err
		}
		out[mac] = room
	}
	return out, rows.Err()
}

// SetDeviceRoom puts a device in a room; "" takes it out of any.
func (s *Store) SetDeviceRoom(ctx context.Context, mac, room, by string) error {
	mac = strings.ToLower(strings.TrimSpace(mac))
	if !macRE.MatchString(mac) {
		return errors.New(mac + " is not a hardware address")
	}
	room = strings.Join(strings.Fields(room), " ")
	if utf8.RuneCountInString(room) > MaxRoomName || strings.ContainsAny(room, "<>\x00") {
		return ErrRoomName
	}
	if room == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM device_rooms WHERE mac = ?`, mac)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO device_rooms (mac, room, set_by, set_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(mac) DO UPDATE SET room = excluded.room, set_by = excluded.set_by, set_at = excluded.set_at`,
		mac, room, by, time.Now().Unix())
	return err
}
