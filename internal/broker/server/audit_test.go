package server

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/broker/proto"
)

/* dispatchForAudit runs one verb through the real dispatcher and returns the
 * record it wrote.
 *
 * Through dispatch() rather than by calling Run directly, because the thing
 * under test is what the DISPATCHER records -- a test that called the verb
 * and then read its own Detail function would prove only that the function
 * works, which was never in doubt.
 */
func dispatchForAudit(t *testing.T, v *Verb, args string) AuditRecord {
	t.Helper()
	reg := NewRegistry()
	reg.Add(v)
	a, path := newTestAuditor(t)
	srv, err := New(Config{
		SocketPath: filepath.Join(t.TempDir(), "b.sock"),
		Registry:   reg,
		Auditor:    a,
		Logger:     log.New(io.Discard, "", 0),
		Callers:    []Caller{{UID: 9, Module: "core"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	resp := srv.dispatch(9, []string{"core"}, proto.Request{
		ID: "1", Verb: v.Name, Args: json.RawMessage(args),
	})
	_ = resp
	a.Flush()
	recs := readRecords(t, path)
	if len(recs) == 0 {
		t.Fatal("the dispatcher wrote no audit record at all")
	}
	return recs[len(recs)-1]
}

func readRecords(t *testing.T, path string) []AuditRecord {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []AuditRecord
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		if line == "" {
			continue
		}
		var r AuditRecord
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("unparseable audit line %q: %v", line, err)
		}
		out = append(out, r)
	}
	return out
}

func newTestAuditor(t *testing.T) (*Auditor, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "audit.log")
	a, err := NewAuditor(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a, path
}

func TestOrdinaryCallsAreRecordedInFull(t *testing.T) {
	a, path := newTestAuditor(t)
	for i := 0; i < 3; i++ {
		a.Note(AuditRecord{Verb: "core.ping", Actor: "robin", Result: "ok"}, false)
	}
	recs := readRecords(t, path)
	if len(recs) != 3 {
		t.Fatalf("got %d records, want one per call", len(recs))
	}
}

func TestHighVolumeCallsAreCountedNotRecorded(t *testing.T) {
	a, path := newTestAuditor(t)
	for i := 0; i < 500; i++ {
		a.Note(AuditRecord{Verb: "pf.stats.read", Actor: "robin", Result: "ok"}, true)
	}
	if _, err := os.Stat(path); err == nil {
		if recs := readRecords(t, path); len(recs) != 0 {
			t.Fatalf("500 polls wrote %d records; they should have been counted", len(recs))
		}
	}

	a.Flush()
	recs := readRecords(t, path)
	if len(recs) != 1 {
		t.Fatalf("expected a single summary, got %d records", len(recs))
	}
	if recs[0].Result != "ok-summary" || recs[0].Calls != 500 {
		t.Errorf("summary is wrong: %+v", recs[0])
	}
	if recs[0].Verb != "pf.stats.read" || recs[0].Actor != "robin" {
		t.Errorf("summary lost the verb or the actor: %+v", recs[0])
	}
}

// The most interesting thing a trail can contain is a flood of refusals.
// Counting those would be exactly backwards.
func TestFailuresAreNeverSummarised(t *testing.T) {
	a, path := newTestAuditor(t)
	for i := 0; i < 20; i++ {
		a.Note(AuditRecord{Verb: "pf.stats.read", Actor: "mallory", Result: "denied"}, true)
	}
	recs := readRecords(t, path)
	if len(recs) != 20 {
		t.Fatalf("got %d records; every refusal must be recorded", len(recs))
	}
}

func TestSummariesAreKeptPerActor(t *testing.T) {
	a, path := newTestAuditor(t)
	for i := 0; i < 5; i++ {
		a.Note(AuditRecord{Verb: "pf.stats.read", Actor: "robin", Result: "ok"}, true)
	}
	for i := 0; i < 7; i++ {
		a.Note(AuditRecord{Verb: "pf.stats.read", Actor: "someone-else", Result: "ok"}, true)
	}
	a.Flush()

	byActor := map[string]int{}
	for _, r := range readRecords(t, path) {
		byActor[r.Actor] = r.Calls
	}
	if byActor["robin"] != 5 || byActor["someone-else"] != 7 {
		t.Errorf("counts were merged across actors: %v", byActor)
	}
}

func TestCloseFlushesPendingCounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	a, err := NewAuditor(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 9; i++ {
		a.Note(AuditRecord{Verb: "pf.stats.read", Actor: "robin", Result: "ok"}, true)
	}
	// A shutdown must not discard what has been counted but not yet flushed.
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	recs := readRecords(t, path)
	if len(recs) != 1 || recs[0].Calls != 9 {
		t.Fatalf("counts were lost on close: %+v", recs)
	}
}

func TestSummaryFlushesOnItsOwn(t *testing.T) {
	a, path := newTestAuditor(t)
	/* The loop already waiting on the five-minute default when the window
	 * is set (1.189.2): it must take the new one at once. It was a race --
	 * under the whole suite's load the loop got there first now and then,
	 * and this waited out its three seconds. Made certain here. */
	time.Sleep(50 * time.Millisecond)
	a.SetWindow(100 * time.Millisecond)
	a.Note(AuditRecord{Verb: "pf.stats.read", Actor: "robin", Result: "ok"}, true)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the summary was never flushed without an explicit call")
}

func TestASuccessfulCommitRecordsWhatItWas(t *testing.T) {
	/* The audit trail said a ruleset was committed and never what the
	 * commit was for.
	 *
	 * `ArgsHash` is deliberate and stays -- the trail records that a
	 * ruleset was committed, not the ruleset. But a successful record
	 * carried an EMPTY detail, so every commit of every subject looked
	 * identical: a verb, an actor, and a hash nobody can reverse.
	 *
	 * Found while adding rule reordering at 1.56.0. The page was
	 * composing a careful sentence naming what moved past what, handing
	 * it to the commit as `note`, and the note was kept in memory for the
	 * length of the confirmation countdown and then dropped -- so the one
	 * change most likely to need reconstructing afterwards left the least
	 * behind. A message that is built and never stored is indistinguishable
	 * from one that was never built.
	 */
	v := &Verb{
		Name: "core.tcommit", Module: "core", Mutates: true,
		Detail: func(args json.RawMessage) string {
			var a struct {
				Note string `json:"note"`
			}
			json.Unmarshal(args, &a)
			return a.Note
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return map[string]any{"ok": true}, nil
		},
	}
	rec := dispatchForAudit(t, v, `{"note":"moved rule_3 above rule_1 in the input chain"}`)
	if rec.Result != "ok" {
		t.Fatalf("the call did not succeed: %+v", rec)
	}
	if !strings.Contains(rec.Detail, "moved rule_3 above rule_1") {
		t.Fatalf("the audit record does not say what the change was: %q", rec.Detail)
	}
}

func TestAVerbWithoutDetailRecordsNothingExtra(t *testing.T) {
	// Opt-in. A verb that says nothing gets the behaviour it had.
	v := &Verb{
		Name: "core.tquiet", Module: "core",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return map[string]any{"ok": true}, nil
		},
	}
	rec := dispatchForAudit(t, v, `{"note":"ignore me"}`)
	if rec.Detail != "" {
		t.Fatalf("a verb with no Detail recorded %q", rec.Detail)
	}
}

func TestAPanickingDetailDoesNotFailTheCall(t *testing.T) {
	/* The work is done by the time Detail runs; only the description is
	 * left. Failing a completed commit because the sentence describing it
	 * threw would be the tail wagging the dog -- and Detail runs on
	 * caller-supplied arguments in the root process, so it is reachable
	 * from outside.
	 */
	v := &Verb{
		Name: "core.tboom", Module: "core",
		Detail: func(args json.RawMessage) string {
			panic("detail exploded")
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return map[string]any{"ok": true}, nil
		},
	}
	rec := dispatchForAudit(t, v, `{}`)
	if rec.Result != "ok" {
		t.Fatalf("a panic in Detail failed a call that had succeeded: %+v", rec)
	}
	if rec.Detail != "" {
		t.Fatalf("a panicking Detail still recorded %q", rec.Detail)
	}
}

func TestANoteWithAControlCharacterIsRefused(t *testing.T) {
	/* The audit log is one JSON object per line. The encoder escapes what
	 * it writes, so this is not the last line of defence -- but a reader
	 * that splits on newlines and a value that contains one are a bad
	 * pair to rely on an encoder to keep apart, and the note became
	 * persisted caller-supplied text at 1.56.0.
	 */
	if err := validNote("moved a rule\ninto another log line"); err == nil {
		t.Fatal("a note containing a newline was accepted")
	}
	if err := validNote(strings.Repeat("x", MaxNoteLen+1)); err == nil {
		t.Fatal("an oversized note was accepted")
	}
	if err := validNote("moved \u201cblock the lab\u201d above \u201cestablished\u201d in the input chain"); err != nil {
		t.Fatalf("the note a move actually writes was refused: %v", err)
	}
	if err := validNote(""); err != nil {
		t.Fatalf("an absent note was refused: %v", err)
	}
}
