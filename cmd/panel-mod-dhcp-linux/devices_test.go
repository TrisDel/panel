package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/devid"
	"panel/internal/dnsmasqleases"
)

/* The page reads l.address, l.mac, l.hostname as it always has, and
 * l.device beside them (1.91.8). Embedding keeps the old fields where they
 * were; this is the check that it did. */
func TestALeaseCarriesItsDeviceBesideItsOwnFields(t *testing.T) {
	seen := t.TempDir()
	os.WriteFile(filepath.Join(seen, "02-00-00-00-00-01"),
		[]byte("options=1,3,6,12,15,28,42\nvendor=udhcp 1.36.1\nhostname=\nseen=1\n"), 0o644)
	ident := &devid.Identifier{OUIDir: t.TempDir(), SeenDir: seen}

	got := withDevices([]dnsmasqleases.Lease{
		{Address: "192.168.50.150", MAC: "02:00:00:00:00:01", Hostname: "thing"},
		{Address: "192.168.50.151", IAID: "12345"}, // IPv6: no MAC, no device
	}, ident)
	b, _ := json.Marshal(got)
	s := string(b)
	for _, want := range []string{`"address":"192.168.50.150"`, `"mac":"02:00:00:00:00:01"`,
		`"hostname":"thing"`, `"device":{`, `"kind":"Embedded Linux device"`, `"private_mac":true`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in %s", want, s)
		}
	}
	if strings.Count(s, `"device"`) != 1 {
		t.Errorf("a lease with nothing to say about its device carried one anyway: %s", s)
	}
}
