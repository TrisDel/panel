package server

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"panel/internal/broker/proto"
)

func waitSettled(t *testing.T, epoch string, after, waitMS int64) (string, int64, []Settlement) {
	t.Helper()
	reg := NewRegistry()
	RegisterSettledVerbs(reg)
	v, _ := reg.Lookup("core.settled.wait")
	args, _ := json.Marshal(settledArgs{Epoch: epoch, After: after, WaitMS: waitMS})
	if err := v.Validate(args); err != nil {
		t.Fatal(err)
	}
	got, err := v.Run(context.Background(), proto.Request{Args: args})
	if err != nil {
		t.Fatal(err)
	}
	m := got.(map[string]any)
	return m["epoch"].(string), m["seq"].(int64), m["items"].([]Settlement)
}

/* What became of a change reaches the web tier: kept, undone by the window
 * running out (which no request of the web tier's sees), and applied with
 * no window at all. */
func TestEveryChangesOutcomeIsReported(t *testing.T) {
	epoch, seq, _ := waitSettled(t, "", 0, 0)
	m, _ := newManager(t, &fakePfctl{})
	m.name = "fw"

	info, err := m.Commit("# kept\n", time.Minute, "robin", "open port 8080")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Confirm(info.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Commit("# left\n", 100*time.Millisecond, "robin", "close ssh"); err != nil {
		t.Fatal(err)
	}
	/* The feed is the process's: another test's window may run out while
	 * this one waits (seen, 1.111.1). This test reads its own, "fw". */
	mine := func(items []Settlement) []Settlement {
		var out []Settlement
		for _, it := range items {
			if it.Subject == "fw" {
				out = append(out, it)
			}
		}
		return out
	}
	// Waiting: the answer comes when the window runs out, not at the end
	// of the wait.
	start := time.Now()
	var items []Settlement
	seq2 := seq + 1
	for len(items) == 0 && time.Since(start) < 5*time.Second {
		var got []Settlement
		_, seq2, got = waitSettled(t, epoch, seq2, 5000)
		items = mine(got)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("the wait did not end with the undo: %v", time.Since(start))
	}
	if len(items) != 1 || items[0].Outcome != "undone" || items[0].Reason != "not confirmed within the window" ||
		items[0].Subject != "fw" || items[0].Note != "close ssh" {
		t.Fatalf("%+v", items)
	}
	_, _, all := waitSettled(t, epoch, seq, 0)
	all = mine(all)
	if len(all) != 2 || all[0].Outcome != "kept" || all[0].Actor != "robin" {
		t.Errorf("%+v", all)
	}
	if _, err := m.CommitWith("# a comment\n", CommitOpts{NoConfirm: true, Actor: "robin", Note: "renamed"}); err != nil {
		t.Fatal(err)
	}
	if _, _, got := waitSettled(t, epoch, seq2, 0); len(mine(got)) != 1 || mine(got)[0].Outcome != "applied" {
		t.Errorf("%+v", got)
	}
	// Another epoch -- a broker started since -- is answered from the start.
	if e, _, got := waitSettled(t, "older", seq2+1, 0); e != epoch || len(got) < 3 {
		t.Errorf("a new broker's feed from the start: %s %d", e, len(got))
	}
}

func TestTheSettledFeedKeepsItsNewest(t *testing.T) {
	f := &settledFeed{epoch: "e", notify: make(chan struct{})}
	for i := 0; i < settledKeep+10; i++ {
		f.add(Settlement{Subject: "x"})
	}
	if _, items, seq, _ := f.since("e", 0); len(items) != settledKeep || items[0].Seq != 11 || seq != int64(settledKeep+10) {
		t.Errorf("%d items from %d, seq %d", len(items), items[0].Seq, seq)
	}
}

// A firewall change says what it added and took away (1.199.6).
func TestLineChanges(t *testing.T) {
	old := "# panel-mode: router\n# written 1\ntable inet panel {\n  chain forward {\n    ct state established accept\n    iifname \"eth1\" ether saddr aa:bb:cc:dd:ee:ff drop\n  }\n}\n"
	new := "# panel-mode: router\n# written 2\ntable inet panel {\n  chain forward {\n    ip daddr 203.0.113.7 drop\n    ct state established accept\n  }\n}\n"
	got := lineChanges(old, new)
	want := []string{"- iifname \"eth1\" ether saddr aa:bb:cc:dd:ee:ff drop", "+ ip daddr 203.0.113.7 drop"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("%q", got)
	}
	if n := lineChanges(old, old); len(n) != 0 {
		t.Fatalf("no change: %q", n)
	}
	var big strings.Builder
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&big, "rule %d\n", i)
	}
	long := lineChanges("", big.String())
	if len(long) != changesMax || long[changesMax-1] != "… and 61 more lines" {
		t.Fatalf("%d, %q", len(long), long[len(long)-1])
	}
}
