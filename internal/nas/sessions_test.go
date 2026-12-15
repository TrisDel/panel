package nas

import (
	"os"
	"strings"
	"testing"
	"time"
)

// Samba's own output, from a real smbd and smbclient: one person, one share.
func TestSessionsFromARealSmbstatus(t *testing.T) {
	b, err := os.ReadFile("testdata/smbstatus-4.19.json")
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseSessions(b)
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	s := got[0]
	if s.User != "anna" || s.Machine != "127.0.0.1" || strings.Join(s.Shares, ",") != "My Films" ||
		!s.Since.Equal(time.Date(2026, 10, 9, 18, 24, 57, 880876000, time.UTC)) {
		t.Errorf("%+v", s)
	}
}

/* Two sessions from one machine are one person there; another machine is
 * another row; IPC$ is no share; signed in with nothing open is a row with
 * no shares; the earliest share opened is since when. */
func TestSessionsAreByPersonAndMachine(t *testing.T) {
	got, err := ParseSessions([]byte(`{"sessions": {
	  "1": {"username": "nas-anna", "remote_machine": "192.168.1.5"},
	  "2": {"username": "nas-anna", "remote_machine": "192.168.1.5"},
	  "3": {"username": "nas-anna", "remote_machine": "192.168.1.9"},
	  "5": {"username": "nas-anna", "remote_machine": "192.168.1.10"},
	  "4": {"username": "nas-ben", "remote_machine": "192.168.1.6"}},
	 "tcons": {
	  "a": {"service": "Photos", "session_id": "1", "connected_at": "2026-10-09T09:20:00+02:00"},
	  "b": {"service": "Films", "session_id": "2", "connected_at": "2026-10-09T07:30:00+00:00"},
	  "c": {"service": "Films", "session_id": "1", "connected_at": "2026-10-09T09:00:00+00:00"},
	  "d": {"service": "IPC$", "session_id": "4", "connected_at": "2026-10-09T06:00:00+00:00"},
	  "e": {"service": "ipc$", "session_id": "3", "connected_at": "2026-10-09T06:00:00+00:00"},
	  "f": {"service": "Music", "session_id": "9", "connected_at": "2026-10-09T06:00:00+00:00"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, s := range got {
		lines = append(lines, s.User+" "+s.Machine+" "+strings.Join(s.Shares, ",")+" "+s.Since.Format("15:04"))
	}
	if strings.Join(lines, "; ") != "anna 192.168.1.10  00:00; anna 192.168.1.5 Films,Photos 07:20; anna 192.168.1.9  00:00; ben 192.168.1.6  00:00" {
		t.Errorf("%q", lines)
	}
	if got, err := ParseSessions([]byte(`{"sessions": {}, "tcons": {}}`)); err != nil || got == nil || len(got) != 0 {
		t.Errorf("nobody: %v %v", got, err)
	}
	if _, err := ParseSessions([]byte("Samba version 4.13")); err == nil {
		t.Error("read what is not JSON")
	}
}
