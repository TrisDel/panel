package server

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"

	"panel/internal/broker/proto"
)

/* What became of each change (1.100.0; design/appliances.md, decisions
 * 40 B and 41): applied with no window, kept, or undone -- and why.
 *
 * Home's Activity card says "Firewall rules undone: not confirmed in time".
 * The web tier sees a change being asked for, and a person confirming or
 * undoing it, but not a window running out: that happens here, on a timer,
 * with nobody's request in flight. So every commit manager reports what
 * became of its changes to one feed, and the web tier waits on it with
 * core.settled.wait -- a long poll, so the moment reaches the page when it
 * happens rather than on somebody's next tick.
 *
 * In memory, the newest settledKeep. The web tier keeps its own record; this
 * only has to hold what it has not collected yet. An epoch (when this broker
 * started) tells the caller that the numbering began again, so it asks from
 * the start -- which is how a rollback done at start-up, for a change whose
 * window ran out while the broker was down, still reaches the page.
 */

const settledKeep = 64

// Settlement is one change's outcome.
type Settlement struct {
	Seq     int64     `json:"seq"`
	At      time.Time `json:"at"`
	Subject string    `json:"subject"` // the commit manager: "fw", "dhcp", "wg", "interfaces"
	Scope   string    `json:"scope,omitempty"`
	Outcome string    `json:"outcome"` // "applied", "kept" or "undone"
	Reason  string    `json:"reason,omitempty"`
	Actor   string    `json:"actor,omitempty"`
	Note    string    `json:"note,omitempty"`
	Failed  bool      `json:"failed,omitempty"` // an undo that did not complete
	// Changes are the lines the change added ("+ ...") and took away
	// ("- "), comments and blank lines left out (1.199.6): the firewall's.
	Changes []string `json:"changes,omitempty"`
}

// changesMax bounds the lines a settlement carries.
const changesMax = 40

/* lineChanges is what new has that old hasn't ("+ ") and old has that new
 * hasn't ("- "), each line trimmed, comment lines, braces and blank lines
 * left out, in the order they appear; at most changesMax, the last saying
 * how many more. Lines that only moved are not changes. */
func lineChanges(old, new string) []string {
	lines := func(s string) []string {
		var out []string
		for _, l := range strings.Split(s, "\n") {
			l = strings.TrimSpace(l)
			if l == "" || strings.HasPrefix(l, "#") || l == "}" || l == "{" {
				continue
			}
			out = append(out, l)
		}
		return out
	}
	count := func(ls []string) map[string]int {
		m := map[string]int{}
		for _, l := range ls {
			m[l]++
		}
		return m
	}
	o, n := lines(old), lines(new)
	oc, nc := count(o), count(n)
	var out []string
	for _, l := range o {
		if nc[l] > 0 {
			nc[l]--
			continue
		}
		out = append(out, "- "+l)
	}
	for _, l := range n {
		if oc[l] > 0 {
			oc[l]--
			continue
		}
		out = append(out, "+ "+l)
	}
	if len(out) > changesMax {
		more := len(out) - (changesMax - 1)
		out = append(out[:changesMax-1], "… and "+strconv.Itoa(more)+" more lines")
	}
	return out
}

type settledFeed struct {
	mu     sync.Mutex
	epoch  string
	seq    int64
	items  []Settlement
	notify chan struct{} // closed and replaced on every addition
}

var settled = &settledFeed{
	epoch:  strconv.FormatInt(time.Now().UnixNano(), 36),
	notify: make(chan struct{}),
}

func (f *settledFeed) add(s Settlement) {
	f.mu.Lock()
	f.seq++
	s.Seq = f.seq
	if s.At.IsZero() {
		s.At = time.Now()
	}
	f.items = append(f.items, s)
	if len(f.items) > settledKeep {
		f.items = append([]Settlement(nil), f.items[len(f.items)-settledKeep:]...)
	}
	close(f.notify)
	f.notify = make(chan struct{})
	f.mu.Unlock()
}

// since is what came after seq, and the channel that closes on the next.
func (f *settledFeed) since(epoch string, seq int64) (string, []Settlement, int64, <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if epoch != f.epoch {
		seq = 0
	}
	var out []Settlement
	for _, s := range f.items {
		if s.Seq > seq {
			out = append(out, s)
		}
	}
	return f.epoch, out, f.seq, f.notify
}

// settledWaitMax bounds one wait, well inside the call timeout (30s).
const settledWaitMax = 20 * time.Second

// RegisterSettledVerbs installs core.settled.wait.
func RegisterSettledVerbs(reg *Registry) {
	reg.Add(&Verb{
		Name:   "core.settled.wait",
		Module: "core",
		/* The web tier's alone: it decides who may read the result. */
		CoreOnly: true,
		Summary:  "Wait for a change to be applied, kept or undone, and say what became of it.",
		/* Asked again as soon as it answers, all day: counted, not a line
		 * each. */
		HighVolume: true,
		Validate: func(args json.RawMessage) error {
			var a settledArgs
			if len(args) > 0 {
				if err := json.Unmarshal(args, &a); err != nil {
					return proto.Errorf(proto.CodeBadArgs, "args must be an object")
				}
			}
			if a.After < 0 || a.WaitMS < 0 || len(a.Epoch) > 32 {
				return proto.Errorf(proto.CodeBadArgs, "after, wait_ms and epoch must be sensible")
			}
			return nil
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a settledArgs
			if len(req.Args) > 0 {
				json.Unmarshal(req.Args, &a)
			}
			wait := time.Duration(a.WaitMS) * time.Millisecond
			if wait > settledWaitMax {
				wait = settledWaitMax
			}
			epoch, items, seq, next := settled.since(a.Epoch, a.After)
			if len(items) == 0 && wait > 0 {
				t := time.NewTimer(wait)
				defer t.Stop()
				select {
				case <-next:
					epoch, items, seq, _ = settled.since(a.Epoch, a.After)
				case <-t.C:
				case <-ctx.Done():
				}
			}
			if items == nil {
				items = []Settlement{}
			}
			return map[string]any{"epoch": epoch, "seq": seq, "items": items}, nil
		},
	})
}

type settledArgs struct {
	Epoch  string `json:"epoch"`
	After  int64  `json:"after"`
	WaitMS int64  `json:"wait_ms"`
}
