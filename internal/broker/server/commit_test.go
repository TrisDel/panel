package server

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakePfctl struct {
	refuse    string // non-empty: -nf reports this and fails
	failApply bool
	applied   []string // contents loaded, in order
}

func newManager(t *testing.T, pf *fakePfctl) (*CommitManager, string) {
	t.Helper()
	quietAtEnd(t) // 1.138.1: its windows stopped and its background work waited for at its end
	dir := t.TempDir()
	conf := filepath.Join(dir, "pf.conf")
	if err := os.WriteFile(conf, []byte("# the ruleset that was there before\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := NewCommitManager(CommitConfig{
		ConfPath: conf,
		StateDir: filepath.Join(dir, "state"),
		Logger:   log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	m.check = func(path string) (string, error) {
		if pf.refuse != "" {
			return pf.refuse, errors.New("pfctl refused it")
		}
		return "", nil
	}
	m.apply = func(path string) error {
		body, _ := os.ReadFile(path)
		pf.applied = append(pf.applied, string(body))
		if pf.failApply {
			return errors.New("pfctl could not load it")
		}
		return nil
	}
	return m, conf
}

func installed(t *testing.T, conf string) string {
	t.Helper()
	b, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// rename(2) cannot cross a filesystem, and /var is commonly separate from
// /etc. A candidate staged in the state directory could never be installed.
func TestCandidateIsStagedBesideTheTarget(t *testing.T) {
	pf := &fakePfctl{}
	m, conf := newManager(t, pf)

	tmp, err := m.writeTemp("# candidate\n")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmp)

	if filepath.Dir(tmp) != filepath.Dir(conf) {
		t.Errorf("candidate staged in %s but the target is in %s; rename would fail across filesystems",
			filepath.Dir(tmp), filepath.Dir(conf))
	}
}

func TestCommitInstallsAndArms(t *testing.T) {
	pf := &fakePfctl{}
	m, conf := newManager(t, pf)

	info, err := m.Commit("# a new ruleset\n", time.Minute, "robin", "")
	if err != nil {
		t.Fatal(err)
	}
	if info.Token == "" || info.Remaining <= 0 {
		t.Errorf("commit should return a token and a deadline: %+v", info)
	}
	if !strings.Contains(installed(t, conf), "a new ruleset") {
		t.Error("the new ruleset was not installed")
	}
	if m.Pending() == nil {
		t.Error("the commit should be awaiting confirmation")
	}
}

// A ruleset that will not parse must not reach the file at all.
func TestRefusedRulesetNeverTouchesTheFile(t *testing.T) {
	pf := &fakePfctl{refuse: "syntax error at line 3"}
	m, conf := newManager(t, pf)

	before := installed(t, conf)
	_, err := m.Commit("this is not pf syntax\n", time.Minute, "robin", "")
	if err == nil {
		t.Fatal("a ruleset pfctl refuses must not be committed")
	}
	if !strings.Contains(err.Error(), "syntax error at line 3") {
		t.Errorf("the reason pfctl gave should be reported: %v", err)
	}
	if installed(t, conf) != before {
		t.Error("the installed ruleset was modified despite the refusal")
	}
	if m.Pending() != nil {
		t.Error("nothing should be awaiting confirmation")
	}
}

// Passing the check and then failing to load is the nastiest case: the file has
// already been replaced.
func TestFailureToLoadRestoresWhatWasThere(t *testing.T) {
	pf := &fakePfctl{failApply: true}
	m, conf := newManager(t, pf)

	before := installed(t, conf)
	if _, err := m.Commit("# a new ruleset\n", time.Minute, "robin", ""); err == nil {
		t.Fatal("expected the load to fail")
	}
	if got := installed(t, conf); got != before {
		t.Errorf("the previous ruleset was not restored, file now reads %q", got)
	}
	if m.Pending() != nil {
		t.Error("a failed commit must not be left awaiting confirmation")
	}
}

func TestConfirmCancelsTheRollback(t *testing.T) {
	pf := &fakePfctl{}
	m, conf := newManager(t, pf)

	info, err := m.Commit("# a new ruleset\n", 150*time.Millisecond, "robin", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Confirm(info.Token); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)

	if !strings.Contains(installed(t, conf), "a new ruleset") {
		t.Error("a confirmed ruleset was rolled back anyway")
	}
	if m.Pending() != nil {
		t.Error("nothing should still be pending after confirmation")
	}
}

// The property the whole design exists for: a change nobody confirms undoes
// itself, without anyone having to reach the machine.
func TestUnconfirmedCommitRollsItselfBack(t *testing.T) {
	pf := &fakePfctl{}
	m, conf := newManager(t, pf)

	before := installed(t, conf)
	if _, err := m.Commit("# a ruleset that locks you out\n", 150*time.Millisecond, "robin", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(installed(t, conf), "locks you out") {
		t.Fatal("the ruleset should be live during the window")
	}

	time.Sleep(500 * time.Millisecond)

	if got := installed(t, conf); got != before {
		t.Errorf("the ruleset was not restored, file reads %q", got)
	}
	if m.Pending() != nil {
		t.Error("the pending state should be gone")
	}
	// The restore has to reach pf, not just the file.
	if len(pf.applied) < 2 || !strings.Contains(pf.applied[len(pf.applied)-1], "there before") {
		t.Errorf("the previous ruleset was written but never loaded: %v", pf.applied)
	}
}

func TestWrongTokenDoesNotConfirm(t *testing.T) {
	pf := &fakePfctl{}
	m, _ := newManager(t, pf)

	if _, err := m.Commit("# a new ruleset\n", time.Minute, "robin", ""); err != nil {
		t.Fatal(err)
	}
	if err := m.Confirm("not-the-token"); err == nil {
		t.Fatal("a wrong token must not confirm a commit")
	}
	if m.Pending() == nil {
		t.Error("the commit should still be awaiting confirmation")
	}
}

func TestOneCommitAtATime(t *testing.T) {
	pf := &fakePfctl{}
	m, _ := newManager(t, pf)

	if _, err := m.Commit("# first\n", time.Minute, "robin", ""); err != nil {
		t.Fatal(err)
	}
	_, err := m.Commit("# second\n", time.Minute, "someone-else", "")
	if err == nil {
		t.Fatal("a second commit while one is unconfirmed must be refused")
	}
	if !strings.Contains(err.Error(), "robin") {
		t.Errorf("the refusal should name who is holding the window: %v", err)
	}
}

func TestManualRollback(t *testing.T) {
	pf := &fakePfctl{}
	m, conf := newManager(t, pf)

	before := installed(t, conf)
	if _, err := m.Commit("# a new ruleset\n", time.Minute, "robin", ""); err != nil {
		t.Fatal(err)
	}
	if err := m.Rollback("changed my mind"); err != nil {
		t.Fatal(err)
	}
	if got := installed(t, conf); got != before {
		t.Errorf("rollback did not restore, file reads %q", got)
	}
}

// If the broker dies during the window, the rollback still has to happen. That
// is why the pending state is on disk and not only in memory.
func TestRestartRollsBackAWindowThatHasPassed(t *testing.T) {
	pf := &fakePfctl{}
	m, conf := newManager(t, pf)

	before := installed(t, conf)
	if _, err := m.Commit("# a ruleset that locks you out\n", 10*time.Second, "robin", ""); err != nil {
		t.Fatal(err)
	}
	// Simulate the process dying: drop the in-memory state and the timer,
	// leaving only what was written to disk.
	m.mu.Lock()
	m.timer.Stop()
	m.timer, m.pending = nil, nil
	m.mu.Unlock()

	// Rewrite the record with a deadline in the past, as it would look after
	// the machine had been down for a while.
	stale := filepath.Join(m.stateDir, "pending.json")
	body, err := os.ReadFile(stale)
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	edited := replaceDeadline(string(body), past)
	if err := os.WriteFile(stale, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}

	m.Recover()

	if got := installed(t, conf); got != before {
		t.Errorf("a window that expired while the broker was down was not rolled back: %q", got)
	}
	if m.Pending() != nil {
		t.Error("the pending record should have been cleared")
	}
}

func TestRestartResumesAWindowStillOpen(t *testing.T) {
	pf := &fakePfctl{}
	m, conf := newManager(t, pf)

	if _, err := m.Commit("# a new ruleset\n", 400*time.Millisecond, "robin", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.timer.Stop()
	m.timer, m.pending = nil, nil
	m.mu.Unlock()

	m.Recover()
	if m.Pending() == nil {
		t.Fatal("a window still open should be resumed, not forgotten")
	}
	time.Sleep(700 * time.Millisecond)
	if strings.Contains(installed(t, conf), "a new ruleset") {
		t.Error("the resumed timer never fired")
	}
}

func replaceDeadline(body, iso string) string {
	start := strings.Index(body, `"deadline":"`)
	if start < 0 {
		return body
	}
	start += len(`"deadline":"`)
	end := strings.Index(body[start:], `"`)
	return body[:start] + iso + body[start+end:]
}

// The broker is pledged without "fattr", so any call that changes a file's
// attributes kills it. Setting the mode at creation avoids needing it, and
// also means installing a ruleset does not change who can read the file.
func TestCandidateTakesTheModeOfWhatItReplaces(t *testing.T) {
	pf := &fakePfctl{}
	m, conf := newManager(t, pf)

	if err := os.Chmod(conf, 0o644); err != nil {
		t.Fatal(err)
	}
	tmp, err := m.writeTemp("# candidate\n")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmp)

	fi, err := os.Stat(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o644 {
		t.Errorf("candidate is mode %o, want 644 to match the file it replaces", got)
	}

	if _, err := m.Commit("# a new ruleset\n", time.Minute, "robin", ""); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(conf)
	if err != nil {
		t.Fatal(err)
	}
	if got := after.Mode().Perm(); got != 0o644 {
		t.Errorf("installing a ruleset changed the file mode to %o", got)
	}
}

// A pledge violation kills the process at the syscall, so nothing deferred
// runs and a candidate ruleset is left beside the live one. Nothing is in
// flight at startup, so anything found then is debris.
func TestStartupClearsCandidatesLeftByACrash(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "pf.conf")
	if err := os.WriteFile(conf, []byte("# live\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".panel-candidate-1.conf", ".panel-candidate-2.conf"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("# orphan\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Something that merely looks similar must be left alone.
	keep := filepath.Join(dir, "pf.conf.bak")
	os.WriteFile(keep, []byte("# not ours\n"), 0o600)

	if _, err := NewCommitManager(CommitConfig{
		ConfPath: conf, StateDir: filepath.Join(dir, "state"),
		Logger: log.New(io.Discard, "", 0),
	}); err != nil {
		t.Fatal(err)
	}

	left, _ := filepath.Glob(filepath.Join(dir, ".panel-candidate-*.conf"))
	if len(left) != 0 {
		t.Errorf("%d candidate(s) survived startup: %v", len(left), left)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("an unrelated file was removed: %v", err)
	}
	if _, err := os.Stat(conf); err != nil {
		t.Errorf("the live ruleset was removed: %v", err)
	}
}

func TestExtendPushesTheDeadlineOut(t *testing.T) {
	m, _ := newManager(t, &fakePfctl{})
	p, err := m.Commit("body", 30*time.Second, "tester", "a change")
	if err != nil {
		t.Fatal(err)
	}
	first := p.Deadline

	got, err := m.Extend(p.Token, 60*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Deadline.After(first) {
		t.Fatalf("the deadline did not move: %v then %v", first, got.Deadline)
	}
}

func TestExtendCannotHoldAChangeForEver(t *testing.T) {
	/* The ceiling is anchored to the COMMIT, not to now.
	 *
	 * A change nobody can confirm is live for the whole window, and
	 * repeated extension would make that unbounded -- the safety property
	 * the whole mechanism exists for, given away by a convenience button.
	 */
	m, _ := newManager(t, &fakePfctl{})
	p, err := m.Commit("body", 30*time.Second, "tester", "a change")
	if err != nil {
		t.Fatal(err)
	}
	var last time.Time
	for i := 0; i < 50; i++ {
		got, err := m.Extend(p.Token, MaxConfirmWindow)
		if got != nil {
			last = got.Deadline
		}
		_ = err
	}
	ceiling := time.Now().Add(MaxConfirmWindow)
	if last.After(ceiling.Add(time.Second)) {
		t.Fatalf("fifty extensions pushed the deadline to %v, past the "+
			"%s ceiling", last, MaxConfirmWindow)
	}
}

func TestExtendSaysSoWhenItCannotGoFurther(t *testing.T) {
	// A button that appears to work and does not is worse than one that
	// says why it cannot.
	m, _ := newManager(t, &fakePfctl{})
	p, _ := m.Commit("body", MaxConfirmWindow, "tester", "a change")
	if _, err := m.Extend(p.Token, time.Minute); err == nil {
		t.Fatal("extending a commit already at the ceiling reported success")
	}
}

func TestExtendRefusesTheWrongToken(t *testing.T) {
	m, _ := newManager(t, &fakePfctl{})
	if _, err := m.Commit("body", 30*time.Second, "tester", "a change"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Extend("not-the-token", time.Minute); err == nil {
		t.Fatal("extending with the wrong token reported success")
	}
}

func TestExtendWithNothingPendingSaysSo(t *testing.T) {
	m, _ := newManager(t, &fakePfctl{})
	if _, err := m.Extend("anything", time.Minute); err == nil {
		t.Fatal("extending with nothing pending reported success")
	}
}

/* 1.96.0: a change keeps its model where it says, and whoever made it is
 * told when it is confirmed or undone -- switching Router off is a
 * firewall change, and undoing it switches Router back on. */
func TestAChangeKeepsItsModelWhereItSays(t *testing.T) {
	m, _ := newManager(t, &fakePfctl{})
	info, err := m.CommitWith("x", CommitOpts{Window: time.Minute, Model: []byte(`{"host":1}`), ModelFile: "host.json"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Confirm(info.Token); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(m.ModelPathFor("host.json")); err != nil || string(b) != `{"host":1}` {
		t.Errorf("host.json: %q %v", b, err)
	}
	if _, err := os.Stat(m.ModelPath()); err == nil {
		t.Error("model.json was written too")
	}
	// Never outside the state directory.
	for _, bad := range []string{"../x.json", "/etc/x.json", ".hidden"} {
		if m.ModelPathFor(bad) != m.ModelPath() {
			t.Errorf("%q -> %s", bad, m.ModelPathFor(bad))
		}
	}
}

func TestWhoeverMadeAChangeIsToldHowItEnded(t *testing.T) {
	m, _ := newManager(t, &fakePfctl{})
	var told []string
	m.OnSettled(func(scope string, confirmed bool) {
		told = append(told, fmt.Sprintf("%s=%v", scope, confirmed))
	})
	info, _ := m.CommitWith("a", CommitOpts{Window: time.Minute, Scope: "router:off"})
	m.Confirm(info.Token)
	m.CommitWith("b", CommitOpts{Window: time.Minute, Scope: "router:on"})
	m.Rollback("pressed")
	m.CommitWith("c", CommitOpts{Window: 60 * time.Millisecond, Scope: "router:off"})
	time.Sleep(300 * time.Millisecond)
	if strings.Join(told, " ") != "router:off=true router:on=false router:off=false" {
		t.Errorf("told %v", told)
	}
}
