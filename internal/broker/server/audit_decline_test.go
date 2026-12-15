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

	"panel/internal/broker/proto"
)

/* A verb that refuses must not be recorded as one that acted.
 *
 * Sixty-five places in this package decline by returning
 * `{"ok": false, "problem": ...}` with a nil error: the call worked, the
 * answer is no. Every one of them was audited as `"result":"ok"` beside the
 * verb's Detail -- and Detail is computed from the ARGUMENTS, so it says
 * what was asked for, not what happened. A refused restore was written as
 *
 *	"result":"ok","detail":"restored the configuration from a backup"
 *
 * which is a false sentence in an append-only trail, and was read as
 * evidence a restore had been applied.
 */
func auditLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("a record is not valid JSON: %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

func serverWithAuditor(t *testing.T, reg *Registry, callers []Caller) (*Server, string) {
	t.Helper()
	a, path := newTestAuditor(t)
	srv, err := New(Config{
		SocketPath: filepath.Join(t.TempDir(), "b.sock"),
		Registry:   reg,
		Auditor:    a,
		Logger:     log.New(io.Discard, "", 0),
		Callers:    callers,
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv, path
}

func TestARefusedVerbIsAuditedAsDeclined(t *testing.T) {
	reg := NewRegistry()
	reg.Add(&Verb{
		Name:   "core.pretend",
		Module: "core",
		Detail: func(json.RawMessage) string { return "did the thing" },
		Run: func(context.Context, proto.Request) (any, error) {
			return map[string]any{"ok": false, "problem": "already waiting"}, nil
		},
	})
	srv, path := serverWithAuditor(t, reg, []Caller{{UID: 5, Module: "core"}})

	resp := srv.dispatch(5, []string{"core"}, proto.Request{ID: "1", Verb: "core.pretend"})
	// The CALL succeeded and the payload still carries the refusal: the API
	// tier reads ok/problem, and changing that would break every caller.
	if !resp.OK {
		t.Fatalf("a decline is still a successful call: %+v", resp.Error)
	}

	recs := auditLines(t, path)
	if len(recs) != 1 {
		t.Fatalf("expected one record, got %d", len(recs))
	}
	if got := recs[0]["result"]; got != "declined" {
		t.Errorf(`result = %v, want "declined"`, got)
	}
	if got, _ := recs[0]["detail"].(string); got != "already waiting" {
		t.Errorf("detail = %q; the trail must carry the reason, not the verb's "+
			"description of what it was asked to do", got)
	}
	if got, _ := recs[0]["detail"].(string); strings.Contains(got, "did the thing") {
		t.Error("the trail claims the verb acted when it refused")
	}
}

// And the ordinary path is untouched: a verb that acts is still "ok" with
// its own description beside it.
func TestAnAcceptedVerbIsStillAuditedAsOk(t *testing.T) {
	reg := NewRegistry()
	reg.Add(&Verb{
		Name:   "core.doit",
		Module: "core",
		Detail: func(json.RawMessage) string { return "did the thing" },
		Run: func(context.Context, proto.Request) (any, error) {
			return map[string]any{"ok": true, "wrote": []string{"panel.conf"}}, nil
		},
	})
	srv, path := serverWithAuditor(t, reg, []Caller{{UID: 5, Module: "core"}})
	srv.dispatch(5, []string{"core"}, proto.Request{ID: "1", Verb: "core.doit"})

	recs := auditLines(t, path)
	if len(recs) != 1 {
		t.Fatalf("expected one record, got %d", len(recs))
	}
	if got := recs[0]["result"]; got != "ok" {
		t.Errorf(`result = %v, want "ok"`, got)
	}
	if got, _ := recs[0]["detail"].(string); got != "did the thing" {
		t.Errorf("detail = %q", got)
	}
}

/* A read verb carries no `ok` field at all and has not declined.
 *
 * Treating a missing `ok` as false would turn every ordinary read in the
 * panel into a refusal in the trail, which is the opposite failure and a
 * louder one.
 */
func TestAResultWithNoOkFieldIsNotADecline(t *testing.T) {
	reg := NewRegistry()
	reg.Add(&Verb{
		Name:   "core.read",
		Module: "core",
		Run: func(context.Context, proto.Request) (any, error) {
			return map[string]any{"rules": []string{"a", "b"}}, nil
		},
	})
	srv, path := serverWithAuditor(t, reg, []Caller{{UID: 5, Module: "core"}})
	srv.dispatch(5, []string{"core"}, proto.Request{ID: "1", Verb: "core.read"})

	recs := auditLines(t, path)
	if got := recs[0]["result"]; got != "ok" {
		t.Errorf(`a read with no "ok" field was recorded as %v`, got)
	}
}

/* A refusal is never summarised, which is the whole point of labelling it.
 *
 * Auditor.Note declines to summarise anything whose Result is not "ok", with
 * a comment saying why: a flood of denials is the most interesting thing the
 * trail can contain. Calling refusals "ok" fed them straight to the
 * summariser, so that policy was written, correct, and bypassed.
 */
func TestARefusalIsNeverSummarised(t *testing.T) {
	reg := NewRegistry()
	reg.Add(&Verb{
		Name:       "core.busy",
		Module:     "core",
		HighVolume: true,
		Run: func(context.Context, proto.Request) (any, error) {
			return map[string]any{"ok": false, "problem": "no"}, nil
		},
	})
	srv, path := serverWithAuditor(t, reg, []Caller{{UID: 5, Module: "core"}})
	for i := 0; i < 3; i++ {
		srv.dispatch(5, []string{"core"}, proto.Request{ID: "1", Verb: "core.busy"})
	}

	recs := auditLines(t, path)
	if len(recs) != 3 {
		t.Fatalf("3 refusals of a HighVolume verb produced %d records; "+
			"refusals must be written in full, never counted", len(recs))
	}
}
