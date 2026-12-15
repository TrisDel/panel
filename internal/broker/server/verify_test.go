package server

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"
)

/* A reload that is accepted is not a daemon that survived it.
 *
 * unbound-control(8) exits 0 once the daemon has taken the command. Re-reading
 * the file happens after that, and a configuration it cannot init kills it --
 * which is what happened here on 30 July: removing the last blocklist took
 * "module-config" out of the file, unbound died re-initialising its module
 * chain, the reload had already reported success, and nothing restarted it.
 *
 * The commit path saw a clean apply and armed the rollback timer against a
 * resolver that was no longer running.
 */

// daemon is a file standing in for a running process. The apply script can kill
// it, the verify script reports whether it is alive, and the recover script
// starts it again -- which is what rcctl(8) does.
type daemon struct {
	dir     string
	aliveAt string
}

func newDaemon(t *testing.T) *daemon {
	t.Helper()
	d := &daemon{dir: t.TempDir()}
	d.aliveAt = filepath.Join(d.dir, "alive")
	if err := os.WriteFile(d.aliveAt, []byte("running\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return d
}

// script writes an executable shell script and returns the command line for it.
func (d *daemon) script(t *testing.T, name, body string) []string {
	t.Helper()
	p := filepath.Join(d.dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{p}
}

func (d *daemon) alive() bool {
	_, err := os.Stat(d.aliveAt)
	return err == nil
}

// managerOver builds a manager whose apply, verify and recover are real
// commands, so runApply is exercised rather than replaced.
func managerOver(t *testing.T, d *daemon, apply, verify, recover []string) (*CommitManager, string) {
	t.Helper()
	dir := t.TempDir()
	conf := filepath.Join(dir, "resolver.conf")
	if err := os.WriteFile(conf, []byte("# what was there before\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := NewCommitManager(CommitConfig{
		Name:       "resolver",
		ConfPath:   conf,
		StateDir:   filepath.Join(dir, "state"),
		Logger:     log.New(io.Discard, "", 0),
		CheckCmd:   d.script(t, "check", "exit 0"),
		ApplyCmd:   apply,
		VerifyCmd:  verify,
		RecoverCmd: recover,
	})
	if err != nil {
		t.Fatal(err)
	}
	return m, conf
}

// The incident itself. The reload succeeds, the daemon dies anyway, and the
// commit must notice and put it back rather than reporting success.
func TestReloadThatKillsTheDaemonIsCaught(t *testing.T) {
	d := newDaemon(t)
	m, conf := managerOver(t, d,
		d.script(t, "apply", "rm -f "+d.aliveAt+"; exit 0"),
		d.script(t, "verify", "test -f "+d.aliveAt),
		d.script(t, "recover", "echo running > "+d.aliveAt),
	)

	if _, err := m.Commit("# the new configuration\n", time.Minute, "robin", "removed the last blocklist"); err != nil {
		t.Fatalf("the commit should have recovered and gone on: %v", err)
	}
	if !d.alive() {
		t.Error("the daemon was left dead after a commit that reported success")
	}
	if got := installed(t, conf); got != "# the new configuration\n" {
		t.Errorf("the new configuration should still be installed, got %q", got)
	}
}

// If it will not come back, the commit has to fail and leave the machine on the
// configuration it had, rather than on one nothing is running.
func TestDaemonThatWillNotComeBackFailsTheCommit(t *testing.T) {
	d := newDaemon(t)
	m, conf := managerOver(t, d,
		d.script(t, "apply", "rm -f "+d.aliveAt+"; exit 0"),
		d.script(t, "verify", "test -f "+d.aliveAt),
		d.script(t, "recover", "exit 0"), // claims success, starts nothing
	)

	if _, err := m.Commit("# the new configuration\n", time.Minute, "robin", "removed the last blocklist"); err == nil {
		t.Fatal("a commit that left nothing running reported success")
	}
	if got := installed(t, conf); got != "# what was there before\n" {
		t.Errorf("the previous configuration should have been put back, got %q", got)
	}
}

// A healthy commit must not pay for any of this: verify passes, recover is
// never run, and the new file stays.
func TestHealthyCommitDoesNotRecover(t *testing.T) {
	d := newDaemon(t)
	ran := filepath.Join(d.dir, "recover-ran")
	m, conf := managerOver(t, d,
		d.script(t, "apply", "exit 0"),
		d.script(t, "verify", "test -f "+d.aliveAt),
		d.script(t, "recover", "touch "+ran),
	)

	if _, err := m.Commit("# the new configuration\n", time.Minute, "robin", "a change"); err != nil {
		t.Fatalf("a healthy commit failed: %v", err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("recovery ran on a commit that was fine")
	}
	if got := installed(t, conf); got != "# the new configuration\n" {
		t.Errorf("installed = %q", got)
	}
}

// Subjects with nothing to verify -- pf loads its own file, so there is no
// daemon to ask -- must behave exactly as before.
func TestNoVerifyCommandBehavesAsBefore(t *testing.T) {
	d := newDaemon(t)
	m, conf := managerOver(t, d,
		d.script(t, "apply", "exit 0"),
		nil,
		nil,
	)

	if _, err := m.Commit("# the new configuration\n", time.Minute, "robin", "a change"); err != nil {
		t.Fatalf("a commit with no verify step failed: %v", err)
	}
	if got := installed(t, conf); got != "# the new configuration\n" {
		t.Errorf("installed = %q", got)
	}
}

// unbound accepted the reload at 11:15:22 and did not die until 11:15:24. A
// check that asks once, immediately, gets a healthy answer from a daemon that
// is already doomed -- which is exactly what happened on 31 July with the
// verify step in place. Liveness is a state that has to hold, not an instant.
func TestDaemonThatDiesShortlyAfterTheReloadIsCaught(t *testing.T) {
	d := newDaemon(t)
	m, conf := managerOver(t, d,
		// Detached, so the reload returns at once and the death lands after
		// it -- the ordering unbound actually showed.
		d.script(t, "apply", "( sleep 1; rm -f "+d.aliveAt+" ) >/dev/null 2>&1 & exit 0"),
		d.script(t, "verify", "test -f "+d.aliveAt),
		d.script(t, "recover", "echo running > "+d.aliveAt),
	)

	if _, err := m.Commit("# the new configuration\n", time.Minute, "robin", "added a blocklist"); err != nil {
		t.Fatalf("the commit should have recovered: %v", err)
	}
	// Look after the death has had time to land. A commit that returns before
	// the daemon has finished dying has not established anything.
	time.Sleep(1500 * time.Millisecond)
	if !d.alive() {
		t.Error("the daemon died after the reload and the commit reported success")
	}
	if got := installed(t, conf); got != "# the new configuration\n" {
		t.Errorf("installed = %q", got)
	}
}

// A subject with no validator has to say so, and then work.
//
// An interface configuration has no dry run -- no pfctl -nf, no
// unbound-checkconf -- so CheckCmd is empty. That was refused as a
// misconfiguration and every commit failed with "the ruleset was refused:" and
// nothing after the colon, while the check beside it returned 200.
func TestASubjectWithNoValidatorCanCommit(t *testing.T) {
	d := newDaemon(t)
	dir := t.TempDir()
	conf := filepath.Join(dir, "hostname.em1")
	if err := os.WriteFile(conf, []byte("inet 10.0.0.1 255.255.255.0\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	m, err := NewCommitManager(CommitConfig{
		Name:        "hostname.em1",
		ConfPath:    conf,
		StateDir:    filepath.Join(dir, "state"),
		Logger:      log.New(io.Discard, "", 0),
		NoValidator: true,
		ApplyCmd:    d.script(t, "apply", "exit 0"),
		VerifyCmd:   d.script(t, "verify", "test -f "+d.aliveAt),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Commit("inet 10.0.0.12 255.255.255.0\n", time.Minute, "robin", "em1: 10.0.0.12"); err != nil {
		t.Fatalf("a subject that declared it has no validator was still refused: %v", err)
	}
	if got := installed(t, conf); got != "inet 10.0.0.12 255.255.255.0\n" {
		t.Errorf("installed = %q", got)
	}
}

// And the guard still bites where it should: a subject that has a validator
// and loses it must not quietly commit unchecked.
func TestAMissingValidatorIsStillRefusedWhenNotDeclared(t *testing.T) {
	d := newDaemon(t)
	dir := t.TempDir()
	conf := filepath.Join(dir, "pf.conf")
	if err := os.WriteFile(conf, []byte("block all\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := NewCommitManager(CommitConfig{
		Name:     "pf",
		ConfPath: conf,
		StateDir: filepath.Join(dir, "state"),
		Logger:   log.New(io.Discard, "", 0),
		ApplyCmd: d.script(t, "apply", "exit 0"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Commit("pass all\n", time.Minute, "robin", "a change"); err == nil {
		t.Fatal("a subject with no validator and no declaration committed unchecked")
	}
	if got := installed(t, conf); got != "block all\n" {
		t.Errorf("the previous file should be untouched, got %q", got)
	}
}
