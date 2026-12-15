package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/dnslog"
)

/* 1.158.0: today -- asked, blocked, by name and by whom, the devices that
 * asked most, named from the leases; when the log began and why; when
 * the resolver started; and a log that cannot be read said. */
func TestTodayIsSaid(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "dnsmasq.log")
	leases := filepath.Join(dir, "dnsmasq.leases")
	started := time.Date(2026, 10, 9, 0, 0, 1, 0, time.UTC)
	os.WriteFile(logPath, []byte(dnslog.Marker(started, dnslog.AtMidnight)+
		"Oct  9 00:00:03 dnsmasq[9]: query[A] doubleclick.net from 192.168.50.72\n"+
		"Oct  9 00:00:03 dnsmasq[9]: config doubleclick.net is NXDOMAIN\n"+
		"Oct  9 00:00:04 dnsmasq[9]: query[A] example.com from 192.168.50.9\n"), 0o640)
	os.WriteFile(leases, []byte("1791500000 aa:bb:cc:00:00:01 192.168.50.72 tv *\n"), 0o640)
	since := time.Unix(1791400000, 0)
	r := &dnslog.Reader{Path: logPath}
	got := today(r, leases, func() time.Time { return since })
	b, _ := json.Marshal(got)
	want := `{"asking":[{"client":"192.168.50.72","name":"tv","mac":"aa:bb:cc:00:00:01","n":1},{"client":"192.168.50.9","n":1}],` +
		`"blocked":1,"first":"00:00","questions":2,"resolver_since":1791400000,"since":1791504001,` +
		`"top_blocked":[{"by":[{"client":"192.168.50.72","name":"tv","mac":"aa:bb:cc:00:00:01","n":1}],"n":1,"name":"doubleclick.net"}],"why":"at midnight"}`
	if string(b) != want {
		t.Errorf("\n got %s\nwant %s", b, want)
	}
	// A log from before the marker: no since; no resolver: none said.
	os.WriteFile(logPath, []byte("Oct  9 06:12:00 dnsmasq[9]: started\n"), 0o640)
	got = today(&dnslog.Reader{Path: logPath}, filepath.Join(dir, "none"), func() time.Time { return time.Time{} })
	if _, has := got["since"]; has || got["first"] != "06:12" || got["resolver_since"] != nil {
		t.Errorf("no marker: %v", got)
	}
	// No log.
	got = today(&dnslog.Reader{Path: filepath.Join(dir, "none")}, leases, func() time.Time { return since })
	if !strings.HasPrefix(got["unavailable"].(string), "the resolver's log could not be read: ") || got["resolver_since"] != int64(1791400000) {
		t.Errorf("no log: %v", got)
	}
	// Served to a reader only.
	h := handleToday(r, leases, func() time.Time { return since })
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/today", nil)
	req.Header.Set("X-Panel-Grants", "dns.access")
	h(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"questions"`) {
		t.Errorf("served: %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	h(rec, httptest.NewRequest("GET", "/today", nil))
	if rec.Code != 403 {
		t.Errorf("without the grant: %d", rec.Code)
	}
}

// When a process started: its ticks after boot, and the boot.
func TestWhenAProcessStarted(t *testing.T) {
	proc := t.TempDir()
	os.MkdirAll(filepath.Join(proc, "812"), 0o755)
	fields := make([]string, 50)
	for i := range fields {
		fields[i] = "0"
	}
	fields[19] = "123456" // field 22, counted from field 3 after the command
	os.WriteFile(filepath.Join(proc, "812", "stat"), []byte("812 (dns masq) S "+strings.Join(fields[1:], " ")+"\n"), 0o644)
	os.WriteFile(filepath.Join(proc, "stat"), []byte("cpu  1 2 3\nbtime 1791400000\nprocesses 9\n"), 0o644)
	if got := startedAt(proc, 812); got.Unix() != 1791400000+1234 {
		t.Errorf("%v", got.Unix())
	}
	// A command with a ")" in it: counted from the last.
	os.WriteFile(filepath.Join(proc, "812", "stat"), []byte("812 (dns) masq) S "+strings.Join(fields[1:], " ")+"\n"), 0o644)
	if got := startedAt(proc, 812); got.Unix() != 1791400000+1234 {
		t.Errorf("a ) in the command: %v", got.Unix())
	}
	for _, bad := range []string{"812 dnsmasq S 1 2", "812 (dnsmasq) S 1 2 3", ""} {
		os.WriteFile(filepath.Join(proc, "812", "stat"), []byte(bad), 0o644)
		if got := startedAt(proc, 812); !got.IsZero() {
			t.Errorf("%q: %v", bad, got)
		}
	}
	fields[19] = "x"
	os.WriteFile(filepath.Join(proc, "812", "stat"), []byte("812 (dnsmasq) S "+strings.Join(fields[1:], " ")), 0o644)
	if got := startedAt(proc, 812); !got.IsZero() {
		t.Errorf("not a number: %v", got)
	}
	fields[19] = "100"
	os.WriteFile(filepath.Join(proc, "812", "stat"), []byte("812 (dnsmasq) S "+strings.Join(fields[1:], " ")), 0o644)
	os.WriteFile(filepath.Join(proc, "stat"), []byte("cpu 1\n"), 0o644)
	if got := startedAt(proc, 812); !got.IsZero() {
		t.Errorf("no btime: %v", got)
	}
	os.WriteFile(filepath.Join(proc, "stat"), []byte("btime x\n"), 0o644)
	if got := startedAt(proc, 812); !got.IsZero() {
		t.Errorf("btime not a number: %v", got)
	}
	os.Remove(filepath.Join(proc, "stat"))
	if got := startedAt(proc, 812); !got.IsZero() {
		t.Errorf("no /proc/stat: %v", got)
	}
	if got := startedAt(proc, 9); !got.IsZero() {
		t.Errorf("no process: %v", got)
	}
}
