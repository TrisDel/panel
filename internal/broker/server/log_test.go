package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/broker/proto"
)

func logFixture(t *testing.T, files map[string]string) *Registry {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reg := NewRegistry()
	RegisterLogVerbs(reg, LogsConfig{Dir: dir})
	return reg
}

func readLog(t *testing.T, reg *Registry, args string) map[string]any {
	t.Helper()
	v := find(t, reg, "core.logs.read")
	if err := v.Validate(json.RawMessage(args)); err != nil {
		t.Fatalf("validate: %v", err)
	}
	out, err := v.Run(context.Background(), proto.Request{Args: json.RawMessage(args)})
	if err != nil {
		t.Fatal(err)
	}
	return out.(map[string]any)
}

/* An id, never a path.
 *
 * This is the rule the whole feature rests on: a path parameter would be "read
 * any file the broker can reach" wearing a modest name, and one grant of it
 * would reach the database, the models and /etc/master.passwd.
 */
func TestOnlyDeclaredLogsCanBeRead(t *testing.T) {
	reg := logFixture(t, map[string]string{logSources[0].ID: "one\n"})
	v := find(t, reg, "core.logs.read")

	for _, id := range []string{
		"/etc/master.passwd",
		"../../etc/master.passwd",
		"daemon/../../../etc/passwd",
		"panel.db",
		"",
	} {
		args, _ := json.Marshal(map[string]any{"id": id})
		if err := v.Validate(args); err == nil {
			t.Errorf("%q was accepted as a log id", id)
		}
	}
}

// A caller who guessed a filename is told what the ids are, rather than being
// left to guess again.
func TestARefusalNamesTheLogsThereAre(t *testing.T) {
	reg := logFixture(t, nil)
	v := find(t, reg, "core.logs.read")
	err := v.Validate(json.RawMessage(`{"id":"syslog"}`))
	if err == nil {
		t.Fatal("accepted")
	}
	/* Named against the list rather than a literal, so rewriting the
	 * sources for a different operating system -- which is what 1.45.1
	 * did -- does not silently stop testing this. */
	if !strings.Contains(err.Error(), logSources[0].ID) {
		t.Errorf("the refusal does not say what exists: %v", err)
	}
}

func TestReadsTheEndOfTheLog(t *testing.T) {
	body := ""
	for i := 1; i <= 20; i++ {
		body += fmt.Sprintf("line %d\n", i)
	}
	id := logSources[0].ID
	reg := logFixture(t, map[string]string{id: body})

	got := readLog(t, reg, `{"id":"`+id+`","lines":5}`)
	lines := got["lines"].([]string)
	if len(lines) != 5 {
		t.Fatalf("got %d lines", len(lines))
	}
	// The end, not the beginning: somebody watching a log wants what just
	// happened.
	if lines[4] != "line 20" {
		t.Errorf("last line = %q", lines[4])
	}
	if lines[0] != "line 16" {
		t.Errorf("first line = %q", lines[0])
	}
}

// A search covers the whole tail rather than the part that happened to be sent.
func TestMatchingFiltersBeforeTheCap(t *testing.T) {
	body := ""
	for i := 1; i <= 100; i++ {
		if i%10 == 0 {
			body += fmt.Sprintf("line %d interesting\n", i)
		} else {
			body += fmt.Sprintf("line %d\n", i)
		}
	}
	reg := logFixture(t, map[string]string{logSources[0].ID: body})

	got := readLog(t, reg, `{"id":"`+logSources[0].ID+`","lines":5,"match":"interesting"}`)
	lines := got["lines"].([]string)
	if len(lines) != 5 {
		t.Fatalf("got %d lines: %v", len(lines), lines)
	}
	for _, l := range lines {
		if !strings.Contains(l, "interesting") {
			t.Errorf("a line that does not match came back: %q", l)
		}
	}
}

/* A log that is not there is not an error.
 *
 * A machine that serves no mail has no maillog, and saying "this does not
 * apply here" is different from an empty read, which looks like nothing having
 * happened.
 */
func TestAMissingLogIsReportedAsAbsent(t *testing.T) {
	reg := logFixture(t, map[string]string{logSources[0].ID: "x\n"})
	/* A declared source whose FILE is missing -- which is the case this
	 * tests. An undeclared id is refused by Validate and never reaches
	 * the read, so it would be testing the wrong thing. */
	got := readLog(t, reg, `{"id":"`+logSources[len(logSources)-1].ID+`"}`)
	if present, _ := got["present"].(bool); present {
		t.Error("a log that does not exist was reported as present")
	}
}

// The cap holds however many lines are asked for.
func TestTheLineCountIsCapped(t *testing.T) {
	body := strings.Repeat("a line\n", 2000)
	reg := logFixture(t, map[string]string{logSources[0].ID: body})

	got := readLog(t, reg, `{"id":"`+logSources[0].ID+`","lines":100000}`)
	lines := got["lines"].([]string)
	if len(lines) > MaxLogLines {
		t.Errorf("got %d lines, cap is %d", len(lines), MaxLogLines)
	}
	if truncated, _ := got["truncated"].(bool); !truncated {
		t.Error("a capped read did not say it was capped")
	}
}

// The listing says which logs name people, so the tier above can decide who
// may open them.
func TestSensitiveLogsAreMarked(t *testing.T) {
	reg := logFixture(t, map[string]string{logSources[0].ID: "x\n", sensitiveID(): "y\n"})
	v := find(t, reg, "core.logs.list")
	out, err := v.Run(context.Background(), proto.Request{Args: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	logs := out.(map[string]any)["logs"].([]map[string]any)

	seen := map[string]bool{}
	for _, l := range logs {
		seen[l["id"].(string)] = l["sensitive"].(bool)
	}
	if seen["authlog"] != true {
		t.Error("authlog is not marked as naming people")
	}
	if seen[logSources[0].ID] != false {
		t.Error("daemon is marked sensitive, which would put it behind the wrong permission")
	}
	if !Sensitive(sensitiveID()) || Sensitive(logSources[0].ID) {
		t.Error("Sensitive() disagrees with the listing")
	}
}

// A viewer polls, and a trail recording every poll drowns the entries that
// matter.
func TestReadingIsHighVolume(t *testing.T) {
	reg := logFixture(t, nil)
	if v := find(t, reg, "core.logs.read"); !v.HighVolume {
		t.Error("reading a log is not marked HighVolume")
	}
}

/* The ids these tests need, taken from the list rather than written out.
 *
 * They were OpenBSD's names -- daemon, authlog, maillog -- so rewriting
 * the sources for Linux broke five tests that were describing a machine
 * this panel does not run on. Derived now, so the next rewrite moves them
 * with it.
 */
func sensitiveID() string {
	for _, s := range logSources {
		if s.Sensitive {
			return s.ID
		}
	}
	return ""
}

/* Debian keeps the system's messages and sign-ins in the journal, with no
 * syslog file (1.118.0, the operator's decision): a source with no file is
 * read from journalctl, with its own fixed arguments. */
func journalFixture(t *testing.T, files map[string]string) (*Registry, string) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600)
	}
	asked := filepath.Join(dir, "asked")
	bin := filepath.Join(t.TempDir(), "journalctl")
	os.WriteFile(bin, []byte("#!/bin/sh\necho \"$*\" >> '"+asked+"'\n"+
		"for i in 1 2 3 4 5; do echo \"Oct 02 14:0$i:00 pi sshd[81$i]: line $i\"; done\n"), 0o755)
	reg := NewRegistry()
	RegisterLogVerbs(reg, LogsConfig{Dir: dir, Journalctl: bin})
	return reg, asked
}

func TestALogWithNoFileIsReadFromTheJournal(t *testing.T) {
	reg, asked := journalFixture(t, map[string]string{"panel": "x\n"})
	got := readLog(t, reg, `{"id":"authlog","lines":3}`)
	lines, _ := got["lines"].([]string)
	if got["present"] != true || got["from"] != "journal" || len(lines) != 3 || !strings.HasSuffix(lines[2], "line 5") {
		t.Fatalf("authlog from the journal: %v", got)
	}
	b, _ := os.ReadFile(asked)
	if !strings.Contains(string(b), "--facility=auth,authpriv") || !strings.Contains(string(b), "--lines=3") {
		t.Errorf("journalctl was asked: %s", b)
	}
	// A match keeps only the lines with it.
	got = readLog(t, reg, `{"id":"messages","match":"line 2"}`)
	if l, _ := got["lines"].([]string); len(l) != 1 || !strings.Contains(l[0], "line 2") {
		t.Errorf("matching: %v", got["lines"])
	}
	// Listed as there, from the journal.
	v := find(t, reg, "core.logs.list")
	out, _ := v.Run(context.Background(), proto.Request{Args: json.RawMessage(`{}`)})
	for _, e := range out.(map[string]any)["logs"].([]map[string]any) {
		if e["id"] == "authlog" && (e["present"] != true || e["from"] != "journal") {
			t.Errorf("listed: %v", e)
		}
	}
}

/* A file, where there is one, is read as before; and a source with no
 * journal form (the panel's own log) stays absent without its file. */
func TestAFileIsPreferredAndOnlyDeclaredSourcesUseTheJournal(t *testing.T) {
	reg, asked := journalFixture(t, map[string]string{"messages": "from the file\n"})
	got := readLog(t, reg, `{"id":"messages"}`)
	if got["from"] == "journal" || fmt.Sprint(got["lines"]) != "[from the file]" {
		t.Errorf("messages with a file: %v", got)
	}
	got = readLog(t, reg, `{"id":"panel"}`)
	if got["present"] != false {
		t.Errorf("the panel's log without its file: %v", got)
	}
	if b, _ := os.ReadFile(asked); len(b) != 0 {
		t.Errorf("journalctl was run for a source with a file, or with no journal form: %s", b)
	}
}
