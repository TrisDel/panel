package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/installer"
)

// osOps is the installer's OS job, as a test says it goes.
type osOps struct {
	installer.Ops
	mu      sync.Mutex
	asked   []string
	result  installer.OSResult
	out     string
	err     error
	restart installer.OSRestart
	// checkErr is what a look answers with: the installer not there yet.
	checkErr error
}

func (o *osOps) OS(ctx context.Context, op string, progress func(string)) (installer.OSResult, string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.asked = append(o.asked, op)
	if op == "check" {
		return installer.OSResult{Restart: o.restart}, "", o.checkErr
	}
	if progress != nil {
		progress("Reading Debian's lists")
	}
	return o.result, o.out, o.err
}

// installs is how many install runs there were.
func (o *osOps) installs() int {
	return strings.Count(o.ops(), "install")
}

func (o *osOps) ops() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.Join(o.asked, " ")
}

type osFixture struct {
	*installFixture
	ops *osOps
	o   *OSUpdates
	now time.Time
}

func newOSFixture(t *testing.T) *osFixture {
	quietAtEnd(t) // 1.138.1: its windows stopped and its background work waited for at its end
	f := newInstallFixture(t)
	ops := &osOps{Ops: f.in.Ops(), out: "2 updates installed; a restart is needed",
		result: installer.OSResult{Installed: []installer.OSPackage{{Name: "libc6", From: "2.41-12", To: "2.41-12+deb13u1"},
			{Name: "openssh-server", From: "1:10.0p1-7", To: "1:10.0p1-7+deb13u1"}},
			Restart: installer.OSRestart{Needed: true, Programs: []string{"sshd"}}}}
	cfg := f.cfg
	cfg.Ops = ops
	f.in = NewInstaller(cfg, f.gate)
	f.reg = NewRegistry()
	of := &osFixture{installFixture: f, ops: ops}
	of.o = NewOSUpdates(OSUpdatesConfig{Installer: f.in, Logger: log.New(io.Discard, "", 0), Hostname: "media",
		Now: func() time.Time { return of.now }})
	RegisterOSUpdatesVerbs(f.reg, of.o)
	return of
}

// at is this machine's slot on 4 October, plus d.
func (f *osFixture) at(d time.Duration) time.Time {
	return time.Date(2026, 10, 4, 0, 0, 0, 0, time.UTC).Add(f.o.Slot() + d)
}

/* settledSince is the OS updates' settlements since seq. Only theirs
 * (1.135.2): the list is the broker's, and another test's commit whose
 * window ran out lands in it whenever its timer fires -- under the whole
 * package's load, now and then during these. */
func settledSince(seq int64) []Settlement {
	_, items, _, _ := settled.since(settled.epoch, seq)
	var out []Settlement
	for _, it := range items {
		if it.Subject == "os" {
			out = append(out, it)
		}
	}
	return out
}

func settledSeq() int64 {
	_, _, seq, _ := settled.since(settled.epoch, 1<<62)
	return seq
}

/* Decision 167: each night in the machine's own slot, once; not before
 * it, not when it has long passed, not while switched off, not while a
 * panel update waits to be confirmed. */
func TestDebiansUpdatesRunOnceANightInTheirSlot(t *testing.T) {
	f := newOSFixture(t)
	slot := f.o.Slot()
	if slot < 2*time.Hour || slot >= 5*time.Hour {
		t.Fatalf("slot %v is not between 02:00 and 05:00", slot)
	}
	other := NewOSUpdates(OSUpdatesConfig{Installer: f.in, Hostname: "raspberrypi"})
	if other.Slot() == slot {
		t.Error("two machines' slots the same minute (the names were chosen to differ)")
	}
	ctx := context.Background()
	f.now = f.at(-time.Minute)
	f.o.Tick(ctx)
	if got := f.ops.ops(); got != "check" {
		t.Fatalf("before the slot: %q", got)
	}
	f.now = f.at(time.Minute)
	f.o.Tick(ctx)
	j := f.wait(t)
	if j.State != "done" || j.Name != "Debian's updates" || j.Action != osAction || j.By != "the nightly updates" ||
		stepTexts(j) != "Reading Debian's lists and installing the updates | Looking at whether a restart is needed" {
		t.Fatalf("%s %s %s %s", j.State, j.Problem, j.By, stepTexts(j))
	}
	f.now = f.at(20 * time.Minute)
	f.o.Tick(ctx)
	if got := f.ops.installs(); got != 1 {
		t.Errorf("the same night again: %d", got)
	}
	// The next night: again. Its slot passed by three hours: not.
	f.now = f.at(24*time.Hour + 3*time.Hour)
	f.o.Tick(ctx)
	if got := f.ops.installs(); got != 1 {
		t.Errorf("long after the slot: %d", got)
	}
	f.now = f.at(48*time.Hour + time.Minute)
	f.o.Tick(ctx)
	f.wait(t)
	if got := f.ops.installs(); got != 2 {
		t.Errorf("the night after: %d", got)
	}
	// Switched off (the operator's option): not.
	if got := f.call(t, "core.os.set", map[string]any{"auto": false}); got["auto"] != false || got["next"] != nil {
		t.Fatalf("off: %v", got)
	}
	f.now = f.at(72*time.Hour + time.Minute)
	f.o.Tick(ctx)
	if got := f.ops.installs(); got != 2 {
		t.Errorf("switched off: %d", got)
	}
	// On again, a panel update waiting to be confirmed: not.
	f.call(t, "core.os.set", map[string]any{"auto": true})
	f.o.cfg.Pending = func() bool { return true }
	f.o.Tick(ctx)
	f.wait(t)
	if got := f.ops.installs(); got != 2 {
		t.Errorf("with an update to confirm: %d", got)
	}
	f.o.cfg.Pending = nil
	f.o.Tick(ctx)
	f.wait(t)
	if got := f.ops.installs(); got != 3 {
		t.Errorf("once it is confirmed: %d", got)
	}
}

// Another job running at the slot: it waits for it, and runs after.
func TestTheNightlyRunWaitsForAJob(t *testing.T) {
	f := newOSFixture(t)
	release := make(chan struct{})
	f.in.startJobOf(Job{Module: "vpn", Name: "VPN", Action: "install"}, []string{"x"}, func(r runner) string { <-release; return "" })
	f.now = f.at(-time.Hour)
	f.o.Tick(context.Background())
	f.now = f.at(time.Minute)
	f.o.Tick(context.Background())
	if got := f.ops.ops(); got != "" {
		t.Errorf("beside another job, not even the look at a restart: %q", got)
	}
	close(release)
	f.wait(t)
	f.o.Tick(context.Background())
	f.wait(t)
	if got := f.ops.ops(); got != "install" {
		t.Errorf("after it: %q", got)
	}
}

/* What a run found is kept and said: the packages, and that a restart is
 * needed (decision 168: asked for, never done); on Activity when it
 * installed something or failed, not for a night with nothing. */
func TestARunIsRecordedAndSaid(t *testing.T) {
	f := newOSFixture(t)
	seq := settledSeq()
	f.now = f.at(time.Hour)
	if got := f.call(t, "core.os.install", map[string]any{}); got["ok"] != true {
		t.Fatalf("install now: %v", got)
	}
	f.wait(t)
	st := f.call(t, "core.os.state", map[string]any{})
	last, _ := st["last"].(map[string]any)
	restart, _ := st["restart"].(map[string]any)
	if st["auto"] != true || last["ok"] != true || last["by"] != "robin" || len(last["installed"].([]any)) != 2 ||
		restart["needed"] != true || st["slot"] == "" {
		t.Fatalf("state: %v", st)
	}
	items := settledSince(seq)
	if len(items) != 1 || items[0].Subject != "os" || items[0].Outcome != "installed" ||
		items[0].Note != "libc6, openssh-server · a restart is needed" || items[0].Actor != "robin" {
		t.Errorf("Activity: %+v", items)
	}
	// Installing now does not count as the night's run.
	if s := f.o.load(); !s.Tried.IsZero() {
		t.Error("an install by hand took the night's place")
	}
	// Nothing to install: recorded, not on Activity.
	seq = settledSeq()
	f.ops.result, f.ops.out = installer.OSResult{}, "nothing to update"
	f.call(t, "core.os.install", map[string]any{})
	f.wait(t)
	if items := settledSince(seq); len(items) != 0 {
		t.Errorf("a night with nothing: %+v", items)
	}
	if st := f.call(t, "core.os.state", map[string]any{}); st["restart"].(map[string]any)["needed"] != false {
		t.Errorf("after a run with no restart needed: %v", st["restart"])
	}
	// A failure: on Activity, the job failed, what was found before kept.
	seq = settledSeq()
	f.ops.err = errors.New("Debian's lists could not be read: Temporary failure resolving 'deb.debian.org'")
	f.call(t, "core.os.install", map[string]any{})
	j := f.wait(t)
	if j.State != "failed" || !strings.Contains(j.Problem, "Temporary failure") {
		t.Errorf("job: %s %s", j.State, j.Problem)
	}
	if items := settledSince(seq); len(items) != 1 || items[0].Outcome != "failed" || !strings.Contains(items[0].Reason, "Temporary failure") {
		t.Errorf("Activity: %+v", items)
	}
}

// Whether a restart is needed is looked at when nothing is due, then not again for six hours.
func TestTheRestartIsLookedAtNowAndThen(t *testing.T) {
	f := newOSFixture(t)
	f.ops.restart = installer.OSRestart{Needed: true, Kernel: "6.12.57+deb13-amd64", Running: "6.12.48+deb13-amd64"}
	f.now = f.at(10 * time.Hour)
	f.o.Tick(context.Background())
	if r := f.o.load().Restart; !r.Needed || r.Kernel == "" {
		t.Fatalf("%+v", r)
	}
	f.ops.restart = installer.OSRestart{}
	f.now = f.now.Add(time.Hour)
	f.o.Tick(context.Background())
	if got := f.ops.ops(); got != "check" {
		t.Errorf("an hour later: %q", got)
	}
	f.now = f.now.Add(6 * time.Hour)
	f.o.Tick(context.Background())
	if r := f.o.load().Restart; r.Needed {
		t.Errorf("after the restart: %+v", r)
	}
	// What the job says about it, in words.
	if w := restartWords(installer.OSRestart{Needed: true, Kernel: "6.12.57+deb13-amd64", Programs: []string{"a", "b", "c", "d", "e"}}); w !=
		"a restart is needed: a new kernel, 6.12.57+deb13-amd64; a, b, c, d and 1 more running an old copy of an updated library" {
		t.Errorf("%q", w)
	}
}

// What the verbs take.
func TestTheOSVerbsTakeOnlyWhatTheySay(t *testing.T) {
	f := newOSFixture(t)
	set, _ := f.reg.Lookup("core.os.set")
	for _, bad := range []string{`{}`, `{"auto":"yes"}`, `{"auto":true,"at":"03:00"}`, `[]`} {
		if set.Validate(json.RawMessage(bad)) == nil {
			t.Errorf("set took %s", bad)
		}
	}
	for _, name := range []string{"core.os.state", "core.os.install"} {
		v, _ := f.reg.Lookup(name)
		if v.Validate(json.RawMessage(`{"x":1}`)) == nil || !v.CoreOnly {
			t.Errorf("%s", name)
		}
	}
	_ = proto.Actor{}
}

/* After the restart (1.129.1, the operator's first morning): the record
 * says a restart is needed, from the run an hour before; the broker that
 * starts after the restart looks at once, not six hours later, and Home
 * stops asking. Until a look works it looks each minute. */
func TestARestartIsNotAskedForAgainAfterIt(t *testing.T) {
	f := newOSFixture(t)
	f.now = f.at(time.Hour)
	f.call(t, "core.os.install", map[string]any{})
	f.wait(t)
	if r := f.o.load().Restart; !r.Needed {
		t.Fatalf("after the run: %+v", r)
	}
	// The machine restarts: a new broker, the same record, an hour on.
	f.ops.restart = installer.OSRestart{Running: "6.12.57+deb13-amd64"}
	after := NewOSUpdates(OSUpdatesConfig{Installer: f.in, Logger: log.New(io.Discard, "", 0), Hostname: "media",
		Now: func() time.Time { return f.now }})
	f.now = f.at(2 * time.Hour)
	f.ops.checkErr = errors.New("the installer is not there yet")
	after.Tick(context.Background())
	if r := after.load().Restart; !r.Needed {
		t.Fatalf("changed by a look that failed: %+v", r)
	}
	f.ops.checkErr = nil
	f.now = f.now.Add(time.Minute)
	after.Tick(context.Background())
	if r := after.load().Restart; r.Needed {
		t.Errorf("still asked for after the restart: %+v", r)
	}
	if st := after.State(); st["restart"].(installer.OSRestart).Needed {
		t.Errorf("the page still says so: %v", st["restart"])
	}
	// Looked once, it waits its six hours again.
	n := strings.Count(f.ops.ops(), "check")
	f.now = f.now.Add(time.Minute)
	after.Tick(context.Background())
	if got := strings.Count(f.ops.ops(), "check"); got != n {
		t.Errorf("looked again a minute later: %d looks", got)
	}
}
