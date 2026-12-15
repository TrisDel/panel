package dnslog

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A marker reads back: when, to the second and in its zone, and why.
func TestAMarkerReadsBack(t *testing.T) {
	at := time.Date(2026, 10, 9, 0, 0, 3, 0, time.FixedZone("CEST", 2*3600))
	m := Marker(at, AtMidnight)
	if m != "Oct  9 00:00:03 panel: this log was started 2026-10-09T00:00:03+02:00, at midnight\n" {
		t.Errorf("%q", m)
	}
	got, why, ok := ParseMarker(m)
	if !ok || !got.Equal(at) || why != AtMidnight {
		t.Errorf("%v %q %v", got, why, ok)
	}
	for _, bad := range []string{"", "Oct  9 00:00:03 dnsmasq[9]: started", "Oct  9 00:00:03 panel: this log was started yesterday, at midnight"} {
		if _, _, ok := ParseMarker(bad); ok {
			t.Errorf("read %q", bad)
		}
	}
}

/* The keeper: a log from before it is kept for today; copies logrotate
 * kept go; past its size it is started again, the same owner and mode, a
 * marker first, dnsmasq told; at a new day again, and Midnight called;
 * a keeper starting later reads the day from the marker. */
func TestTheLogIsKeptToToday(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dnsmasq.log")
	os.WriteFile(path, []byte("Oct  9 06:00:00 dnsmasq[9]: started\n"), 0o640)
	os.Chmod(path, 0o640)
	// A reader holding the log from the start reads the new day after it is emptied.
	r := &Reader{Path: path}
	r.Look(1, 1)
	loc := time.FixedZone("CEST", 2*3600)
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, loc)
	reopened, midnights := 0, 0
	var logged bytes.Buffer
	k := &Keeper{Path: path, Max: 1000, Now: func() time.Time { return now },
		Reopen:   func() error { reopened++; return nil },
		Midnight: func(context.Context) { midnights++ },
		Logger:   log.New(&logged, "", 0)}
	ctx := context.Background()
	if why := k.Tick(ctx); why != "" || reopened != 0 {
		t.Fatalf("a log from before, at noon: %q, reopened %d", why, reopened)
	}
	if b, _ := os.ReadFile(path); !strings.Contains(string(b), "started") {
		t.Errorf("the morning was thrown away: %q", b)
	}
	// Past its size.
	os.WriteFile(path, bytes.Repeat([]byte("Oct  9 12:00:00 dnsmasq[9]: query[A] a.example from 10.0.0.2\n"), 20), 0o640)
	now = now.Add(time.Minute)
	if why := k.Tick(ctx); why != TooBig || reopened != 1 || midnights != 0 {
		t.Fatalf("too big: %q, reopened %d, midnights %d", why, reopened, midnights)
	}
	b, _ := os.ReadFile(path)
	if string(b) != Marker(now, TooBig) {
		t.Errorf("the new log: %q", b)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", fi.Mode().Perm())
	}
	// The same file, emptied: a reader holding it reads the new day.
	if !strings.Contains(logged.String(), "started the DNS log again, it reached 200 MB") {
		t.Errorf("not said: %s", logged.String())
	}
	// Under its size, the same day: left.
	if why := k.Tick(ctx); why != "" || reopened != 1 {
		t.Errorf("again: %q", why)
	}
	// Midnight.
	now = time.Date(2026, 10, 10, 0, 0, 30, 0, loc)
	if why := k.Tick(ctx); why != AtMidnight || reopened != 2 || midnights != 1 {
		t.Fatalf("midnight: %q, reopened %d, midnights %d", why, reopened, midnights)
	}
	if b, _ := os.ReadFile(path); string(b) != Marker(now, AtMidnight) {
		t.Errorf("at midnight: %q", b)
	}
	if got, _ := r.Look(1, 1); got.Why != AtMidnight || got.Questions != 0 {
		t.Errorf("the reader, after midnight: %+v", got)
	}
	if why := k.Tick(ctx); why != "" || midnights != 1 {
		t.Errorf("twice at midnight: %q", why)
	}
	// A keeper started later the same day reads the day from the marker; the next day starts again.
	k2 := &Keeper{Path: path, Max: 1000, Now: func() time.Time { return now }}
	if why := k2.Tick(ctx); why != "" {
		t.Errorf("the same day, after a restart: %q", why)
	}
	now = now.Add(24 * time.Hour)
	k3 := &Keeper{Path: path, Max: 1000, Now: func() time.Time { return now }}
	if why := k3.Tick(ctx); why != AtMidnight {
		t.Errorf("a day later, after a restart: %q", why)
	}
	// dnsmasq not told: said, and the log is still new.
	os.WriteFile(path, bytes.Repeat([]byte("x"), 2000), 0o640)
	k3.Reopen = func() error { return errors.New("no such process") }
	k3.Logger = log.New(&logged, "", 0)
	if why := k3.Tick(ctx); why != TooBig || !strings.Contains(logged.String(), "dnsmasq was not told to reopen its log: no such process") {
		t.Errorf("not told: %q %s", why, logged.String())
	}
	// No log at all: none is made, and midnight still comes.
	os.Remove(path)
	m4 := 0
	k4 := &Keeper{Path: path, Now: func() time.Time { return now.Add(48 * time.Hour) }, Midnight: func(context.Context) { m4++ }}
	k4.day = now.Format("2006-01-02")
	if why := k4.Tick(ctx); why != "" || m4 != 1 {
		t.Errorf("no log: %q, midnights %d", why, m4)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("a log was made where there was none")
	}
	// A log that cannot be written (a directory where it should be): said, nothing called.
	sub := filepath.Join(dir, "ro")
	rop := filepath.Join(sub, "dnsmasq.log")
	os.MkdirAll(filepath.Join(rop, "in"), 0o700)
	ro := &Keeper{Path: rop, Max: 1, Now: func() time.Time { return now }, Logger: log.New(&logged, "", 0),
		Midnight: func(context.Context) { t.Error("midnight without a new log") }}
	ro.day = "2000-01-01"
	if why := ro.Tick(ctx); why != "" || !strings.Contains(logged.String(), "could not be started again at midnight") || ro.day != "2000-01-01" {
		t.Errorf("unwritable: %q", why)
	}
	ro.day = now.Format("2006-01-02")
	if why := ro.Tick(ctx); why != "" || !strings.Contains(logged.String(), "the DNS log could not be started again: ") {
		t.Errorf("unwritable, too big: %q", why)
	}
	// A line dnsmasq wrote before the marker: the marker is still found -- yesterday's, so started again.
	os.WriteFile(path, []byte("Oct 10 00:00:00 dnsmasq[9]: query[A] a.example from 10.0.0.2\n"+Marker(now.Add(-24*time.Hour), AtMidnight)), 0o640)
	k5 := &Keeper{Path: path, Max: 1000, Now: func() time.Time { return now }}
	if why := k5.Tick(ctx); why != AtMidnight || k5.day != now.Format("2006-01-02") {
		t.Errorf("the marker second: %q %s", why, k5.day)
	}
	// The marker's day is the house's: 23:30 UTC is tomorrow here.
	late := time.Date(2026, 10, 12, 23, 30, 0, 0, time.UTC)
	os.WriteFile(path, []byte(Marker(late, AtMidnight)), 0o640)
	kz := &Keeper{Path: path, Max: 1000, Now: func() time.Time { return time.Date(2026, 10, 13, 12, 0, 0, 0, loc) }}
	if why := kz.Tick(ctx); why != "" || kz.day != "2026-10-13" {
		t.Errorf("a marker in another zone: %q %s", why, kz.day)
	}
	os.WriteFile(path, []byte(strings.Repeat("Oct 10 00:00:00 dnsmasq[9]: x\n", markerLines)+Marker(now.Add(-24*time.Hour), AtMidnight)), 0o640)
	k6 := &Keeper{Path: path, Max: 100000, Now: func() time.Time { return now }}
	if why := k6.Tick(ctx); why != "" || k6.day != now.Format("2006-01-02") {
		t.Errorf("a marker too far in is not looked for: %q %s", why, k6.day)
	}
}

// The default size is MaxBytes.
func TestTheDefaultSizeIs200MB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dnsmasq.log")
	f, _ := os.Create(path)
	f.Truncate(MaxBytes)
	f.Close()
	now := time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC)
	k := &Keeper{Path: path, Now: func() time.Time { return now }}
	if why := k.Tick(context.Background()); why != "" {
		t.Errorf("at 200 MB: %q", why)
	}
	os.WriteFile(path+"x", nil, 0o600)
	f, _ = os.OpenFile(path, os.O_WRONLY, 0)
	f.Truncate(MaxBytes + 1)
	f.Close()
	if why := k.Tick(context.Background()); why != TooBig {
		t.Errorf("past 200 MB: %q", why)
	}
}

// dnsmasq is told by its pid file: SIGUSR2; no file is nothing to tell; nonsense is said.
func TestReopenSignalsByThePidFile(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	pidFile := filepath.Join(dir, "dnsmasq.pid")
	os.WriteFile(pidFile, []byte(fmt.Sprintf("%d\n", cmd.Process.Pid)), 0o600)
	if err := ReopenPid(pidFile)(); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.Sys().(syscall.WaitStatus).Signal() != syscall.SIGUSR2 {
		t.Errorf("not SIGUSR2: %v", err)
	}
	if err := ReopenPid(filepath.Join(dir, "none"))(); err != nil {
		t.Errorf("no pid file: %v", err)
	}
	for _, bad := range []string{"x", "1", "0"} {
		os.WriteFile(pidFile, []byte(bad), 0o600)
		if err := ReopenPid(pidFile)(); err == nil {
			t.Errorf("took %q", bad)
		}
	}
	// A process that has gone: nothing to tell.
	os.WriteFile(pidFile, []byte(fmt.Sprint(cmd.Process.Pid)), 0o600)
	if err := ReopenPid(pidFile)(); err != nil {
		t.Errorf("gone: %v", err)
	}
}

const today = `Oct  9 00:00:01 panel: this log was started 2026-10-09T00:00:01+02:00, at midnight
Oct  9 00:00:02 dnsmasq[9]: query[A] www.youtube.com from 192.168.50.72
Oct  9 00:00:02 dnsmasq[9]: forwarded www.youtube.com to 127.0.2.1
Oct  9 00:00:02 dnsmasq[9]: reply www.youtube.com is 142.250.74.110
Oct  9 00:00:03 dnsmasq[9]: query[A] DoubleClick.net from 192.168.50.72
Oct  9 00:00:03 dnsmasq[9]: config doubleclick.net is NXDOMAIN
Oct  9 00:00:04 dnsmasq[9]: query[AAAA] doubleclick.net from 192.168.50.23
Oct  9 00:00:04 dnsmasq[9]: config doubleclick.net is NXDOMAIN
Oct  9 00:00:05 dnsmasq[9]: query[A] doubleclick.net from 192.168.50.72
Oct  9 00:00:05 dnsmasq[9]: config doubleclick.net is NXDOMAIN
Oct  9 00:00:06 dnsmasq[9]: query[A] no-such.invalid from 192.168.50.23
Oct  9 00:00:06 dnsmasq[9]: reply no-such.invalid is NXDOMAIN
Oct  9 00:00:07 dnsmasq[9]: query[A] app-measurement.com from 192.168.50.20
Oct  9 00:00:07 dnsmasq[9]: config app-measurement.com is NXDOMAIN
Oct  9 00:00:08 dnsmasq[9]: config panel.home.arpa is 192.168.50.1
Oct  9 00:00:09 dnsmasq[9]: config never-asked.example is NXDOMAIN
Oct  9 00:00:10 dnsmasq-dhcp[9]: DHCPACK(eth1) 192.168.50.72 aa:bb:cc:00:00:01 tv
Oct  9 00:00:11 dnsmasq[9]: query[A] broken
`

/* A day: the marker, the questions and the blocks -- by name, by whom --
 * an upstream "no such name" not a block, the devices that asked most. */
func TestADayIsCounted(t *testing.T) {
	var d Day
	d.Feed(today)
	if d.Questions != 6 || d.Blocked != 5 || d.Why != AtMidnight || d.Started.Unix() != 1791496801 || d.First != "00:00" {
		t.Fatalf("%+v", d)
	}
	got := fmt.Sprint(d.TopBlocked(10))
	if got != "[{doubleclick.net 3 [{192.168.50.72 2} {192.168.50.23 1}]} {app-measurement.com 1 [{192.168.50.20 1}]} {never-asked.example 1 []}]" {
		t.Errorf("blocked: %s", got)
	}
	if got := fmt.Sprint(d.TopBlocked(1)); got != "[{doubleclick.net 3 [{192.168.50.72 2} {192.168.50.23 1}]}]" {
		t.Errorf("the top one: %s", got)
	}
	if got := fmt.Sprint(d.Asking(2)); got != "[{192.168.50.72 3} {192.168.50.23 2}]" {
		t.Errorf("asking: %s", got)
	}
	// A line before the marker: both read, the marker not a question.
	var m Day
	m.Feed("Oct  9 00:00:00 dnsmasq[9]: query[A] a.example from 10.0.0.2\n" + Marker(time.Unix(1791496801, 0), AtMidnight))
	if m.Questions != 1 || m.Why != AtMidnight || m.First != "00:00" {
		t.Errorf("before the marker: %+v", m)
	}
	// Without a marker: no start, the first line's time.
	var e Day
	e.Feed("Oct  9 06:12:01 dnsmasq[9]: started, version 2.90\n")
	if !e.Started.IsZero() || e.First != "06:12" {
		t.Errorf("%+v", e)
	}
	// Who asked: the three most.
	var f Day
	for i, c := range []string{"a", "b", "b", "c", "c", "c", "d", "d", "d", "d"} {
		f.Feed(fmt.Sprintf("Oct  9 0%d:00:00 dnsmasq[9]: query[A] x.example from %s\nOct  9 0%d:00:00 dnsmasq[9]: config x.example is NXDOMAIN\n", i%10, c, i%10))
	}
	if got := fmt.Sprint(f.TopBlocked(1)[0].By); got != "[{d 4} {c 3} {b 2}]" {
		t.Errorf("by: %s", got)
	}
}

// Bounded: names, devices, who asked.
func TestADayIsBounded(t *testing.T) {
	var d Day
	var b strings.Builder
	for i := 0; i < mostNames+5; i++ {
		fmt.Fprintf(&b, "Oct  9 00:00:00 dnsmasq[9]: config n%d.example is NXDOMAIN\n", i)
	}
	d.Feed(b.String())
	d.Feed("Oct  9 00:00:00 dnsmasq[9]: config n0.example is NXDOMAIN\n")
	if d.Blocked != mostNames+6 || len(d.blocked) != mostNames || d.blocked["n0.example"].n != 2 {
		t.Errorf("names: %d blocked, %d kept", d.Blocked, len(d.blocked))
	}
	b.Reset()
	for i := 0; i < mostClients+5; i++ {
		fmt.Fprintf(&b, "Oct  9 00:00:00 dnsmasq[9]: query[A] a.example from 10.0.%d.%d\n", i/250, i%250)
	}
	d.Feed(b.String())
	d.Feed("Oct  9 00:00:00 dnsmasq[9]: query[A] a.example from 10.0.0.0\n")
	if len(d.asking) != mostClients || d.asking["10.0.0.0"] != 2 || d.Questions != mostClients+6 {
		t.Errorf("clients: %d, %d", len(d.asking), d.asking["10.0.0.0"])
	}
	b.Reset()
	for i := 0; i < mostAsks; i++ {
		fmt.Fprintf(&b, "Oct  9 00:00:00 dnsmasq[9]: query[A] q%d.example from 10.0.0.1\n", i)
	}
	d.Feed(b.String())
	if len(d.lastAsk) > mostAsks {
		t.Errorf("who asked: %d", len(d.lastAsk))
	}
	d.Feed("Oct  9 00:00:00 dnsmasq[9]: query[A] last.example from 10.0.0.9\n")
	if len(d.lastAsk) != 2 || d.lastAsk["last.example"] != "10.0.0.9" {
		t.Errorf("who asked, started again: %d", len(d.lastAsk))
	}
}

/* The reader: what was added only; a line not yet ended waits; a new file
 * (the keeper's) or a shorter one starts the day again; a big file over
 * several looks. */
func TestTheReaderReadsWhatWasAdded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dnsmasq.log")
	r := &Reader{Path: path}
	if _, err := r.Look(5, 5); err == nil {
		t.Error("no file, no error")
	}
	os.WriteFile(path, []byte(today), 0o640)
	got, err := r.Look(5, 5)
	if err != nil || got.Questions != 6 || got.Blocked != 5 || len(got.Top) != 3 || len(got.Asking) != 3 || got.Why != AtMidnight || got.First != "00:00" {
		t.Fatalf("%+v %v", got, err)
	}
	if got, _ := r.Look(1, 1); len(got.Top) != 1 || len(got.Asking) != 1 {
		t.Errorf("at most: %+v", got)
	}
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	io.WriteString(f, "Oct  9 01:00:00 dnsmasq[9]: query[A] half")
	f.Close()
	if got, _ := r.Look(5, 5); got.Questions != 6 {
		t.Errorf("half a line counted: %d", got.Questions)
	}
	f, _ = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	io.WriteString(f, ".example from 10.0.0.5\n")
	f.Close()
	if got, _ := r.Look(5, 5); got.Questions != 7 {
		t.Errorf("the line ended: %d", got.Questions)
	}
	// The keeper's new file: a new inode.
	tmp := path + ".new"
	os.WriteFile(tmp, []byte(Marker(time.Date(2026, 10, 9, 14, 3, 0, 0, time.UTC), TooBig)+"Oct  9 14:03:01 dnsmasq[9]: query[A] a.example from 10.0.0.5\n"), 0o640)
	os.Rename(tmp, path)
	if got, _ := r.Look(5, 5); got.Questions != 1 || got.Why != TooBig || got.First != "14:03" {
		t.Errorf("a new file: %+v", got)
	}
	// The same file, shorter.
	os.WriteFile(path, []byte("Oct  9 15:00:00 dnsmasq[9]: started\n"), 0o640)
	if got, _ := r.Look(5, 5); got.Questions != 0 || got.First != "15:00" || got.Why != "" {
		t.Errorf("shorter: %+v", got)
	}
	// The same file, emptied and grown past where it was read: it begins otherwise, a new day.
	os.WriteFile(path, []byte(strings.Repeat("Oct  9 16:00:00 dnsmasq[9]: query[A] b.example from 10.0.0.6\n", 3)), 0o640)
	if got, _ := r.Look(5, 5); got.Questions != 3 || got.First != "16:00" {
		t.Errorf("emptied and grown: %+v", got)
	}
	// Cut back to a beginning of itself: shorter, a new day.
	os.WriteFile(path, []byte("Oct  9 16:00:00 dnsmasq[9]: query[A] b.example from 10.0.0.6\n"), 0o640)
	if got, _ := r.Look(5, 5); got.Questions != 1 {
		t.Errorf("cut back: %+v", got)
	}
	os.WriteFile(path, []byte(strings.Repeat("Oct  9 16:00:00 dnsmasq[9]: query[A] b.example from 10.0.0.6\n", 3)), 0o640)
	r.Look(5, 5)
	// Grown on as it began: read on.
	f, _ = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	io.WriteString(f, "Oct  9 16:00:01 dnsmasq[9]: query[A] c.example from 10.0.0.6\n")
	f.Close()
	if got, _ := r.Look(5, 5); got.Questions != 4 {
		t.Errorf("grown: %+v", got)
	}
	// A short beginning that grew is remembered whole: a file that begins
	// with the same first line and then otherwise is another day.
	short := "Oct  9 17:00:00 dnsmasq[9]: started\n"
	os.WriteFile(path, []byte(short), 0o640)
	r3 := &Reader{Path: path}
	r3.Look(5, 5)
	os.WriteFile(path, []byte(short+strings.Repeat("Oct  9 17:00:01 dnsmasq[9]: query[A] x.example from 10.0.0.7\n", 6)), 0o640)
	if got, _ := r3.Look(5, 5); got.Questions != 6 {
		t.Errorf("grown: %+v", got)
	}
	os.WriteFile(path, []byte(short+strings.Repeat("Oct  9 18:00:01 dnsmasq[9]: query[A] "+strings.Repeat("y", 150)+".example from 10.0.0.8\n", 3)), 0o640)
	if got, _ := r3.Look(5, 5); got.Questions != 3 {
		t.Errorf("the same first line, then another day: %+v", got)
	}
	// Over several looks.
	was := readMost
	readMost = 100
	defer func() { readMost = was }()
	os.WriteFile(path, []byte(today), 0o640)
	r2 := &Reader{Path: path}
	looks := 0
	for {
		got, _ := r2.Look(5, 5)
		looks++
		if got.Blocked == 5 || looks > 100 {
			break
		}
	}
	if looks < 5 || looks > 20 {
		t.Errorf("%d looks", looks)
	}
	if got, _ := r2.Look(5, 5); got.Questions != 6 || len(got.Top) != 3 {
		t.Errorf("over several looks: %+v", got)
	}
}
