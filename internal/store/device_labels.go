package store

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

/* A device's name and kind as somebody gave them (1.197.0; decision 390):
 * five phones that all call themselves "iPhone" told apart, and a plug the
 * panel could only guess at called a plug. Shown in place of the device's
 * own name and the panel's guess, everywhere a device is named. */

// DeviceLabel is what was given for one device.
type DeviceLabel struct {
	MAC   string    `json:"mac"`
	Name  string    `json:"name,omitempty"`
	Kind  string    `json:"kind,omitempty"`
	SetBy string    `json:"set_by,omitempty"`
	SetAt time.Time `json:"set_at"`
}

// DeviceKind is a kind a device may be given, with its words.
type DeviceKind struct {
	ID    string `json:"id"`
	Words string `json:"words"`
}

// DeviceKinds are the kinds to choose from, in the order offered.
var DeviceKinds = []DeviceKind{
	{"phone", "Phone"}, {"tablet", "Tablet"}, {"laptop", "Laptop"}, {"computer", "Computer"},
	{"tv", "TV or streamer"}, {"speaker", "Speaker"}, {"console", "Game console"}, {"watch", "Watch"},
	{"camera", "Camera"}, {"doorbell", "Doorbell"}, {"printer", "Printer"}, {"plug", "Smart plug"},
	{"light", "Light"}, {"thermostat", "Thermostat"}, {"sensor", "Sensor"}, {"hub", "Smart home hub"},
	{"appliance", "Appliance"}, {"car", "Car or charger"}, {"network", "Network gear"}, {"storage", "Storage"},
	{"other", "Other"},
}

// KindWords is a kind's words, or "".
func KindWords(id string) string {
	for _, k := range DeviceKinds {
		if k.ID == id {
			return k.Words
		}
	}
	return ""
}

var labelMACRE = regexp.MustCompile(`^([0-9a-f]{2}:){5}[0-9a-f]{2}$`)

// ErrDeviceLabel is a label that will not do.
var ErrDeviceLabel = errors.New("a device's name is up to 40 characters, and its kind one of those offered")

// DeviceLabels is every label given, by hardware address.
func (s *Store) DeviceLabels(ctx context.Context) (map[string]DeviceLabel, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT mac, name, kind, set_by, set_at FROM device_labels`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]DeviceLabel{}
	for rows.Next() {
		var l DeviceLabel
		var at int64
		if err := rows.Scan(&l.MAC, &l.Name, &l.Kind, &l.SetBy, &at); err != nil {
			return nil, err
		}
		l.SetAt = time.Unix(at, 0)
		out[l.MAC] = l
	}
	return out, rows.Err()
}

/* SetDeviceLabel names a device and says what it is; neither (both empty)
 * takes the label away, and the device is called what it calls itself
 * again. */
func (s *Store) SetDeviceLabel(ctx context.Context, mac, name, kind, by string, now time.Time) error {
	mac = strings.ToLower(strings.TrimSpace(mac))
	name, kind = strings.TrimSpace(name), strings.TrimSpace(kind)
	if !labelMACRE.MatchString(mac) {
		return ErrDeviceLabel
	}
	if name == "" && kind == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM device_labels WHERE mac = ?`, mac)
		return err
	}
	if utf8.RuneCountInString(name) > 40 || strings.IndexFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return ErrDeviceLabel
	}
	if kind != "" && KindWords(kind) == "" {
		return ErrDeviceLabel
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO device_labels (mac, name, kind, set_by, set_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(mac) DO UPDATE SET name = excluded.name, kind = excluded.kind, set_by = excluded.set_by, set_at = excluded.set_at`,
		mac, name, kind, by, now.Unix())
	return err
}
