package server

import (
	"encoding/json"
	"log/syslog"
	"os"
	"sync"
	"time"
)

// AuditRecord is one line of the root tier's own trail.
//
// The broker deliberately does not write to the panel database. The API tier
// owns that file, and a tier you are trying to hold accountable must not be
// able to edit the record of what it asked for.
type AuditRecord struct {
	TS       time.Time `json:"ts"`
	Tier     string    `json:"tier"`
	PeerUID  uint32    `json:"peer_uid"`
	Module   string    `json:"module"`
	Verb     string    `json:"verb"`
	Actor    string    `json:"actor"`
	ActorID  int64     `json:"actor_id,omitempty"`
	ReqID    string    `json:"request_id,omitempty"`
	Remote   string    `json:"remote_addr,omitempty"`
	ArgsHash string    `json:"args_sha256,omitempty"`
	// ArgsWithheld says the verb is Sensitive, so no hash was taken.
	ArgsWithheld bool   `json:"args_withheld,omitempty"`
	Result       string `json:"result"`
	Detail       string `json:"detail,omitempty"`
	Elapsed      int64  `json:"elapsed_ms"`

	// Set only on summary records.
	Calls int `json:"calls,omitempty"`
	/* WindowSec is the span from the first counted call to the last, not
	 * the flush interval.
	 *
	 * Those are close but never equal: the flush interval is
	 * SummaryWindow (five minutes) and the span is however long the calls
	 * actually took, which is shorter by whatever gap sits at each end.
	 * The name suggests the former and means the latter, which is part of
	 * why a truncated "295" read as a plausible-looking "2" rather than
	 * as obvious nonsense -- see the note above this type.
	 *
	 * Not renamed: the field is in shipped audit trails and anything
	 * reading them would break. Stated here instead.
	 */
	WindowSec int   `json:"window_sec,omitempty"`
	Since     int64 `json:"since,omitempty"`
}

/* Auditor writes append-only JSON lines and mirrors them to syslog. Ship the
 * syslog stream off the host: a trail a compromised machine can rewrite is
 * not a trail.
 *
 * # READING THESE RECORDS
 *
 * A summary record is ~200 bytes, which is wider than a terminal. `tail`
 * cuts it, and the cut lands mid-field:
 *
 *	... "calls":60,"window_sec":2
 *	... "calls":60,"window_sec":}
 *
 * Neither is what was written -- the first is "295" with two digits gone,
 * the second lost the value entirely. Both have been read as bugs in this
 * file: once as syslog truncating records (wrong, corrected at 1.0.4), and
 * once as WindowSec being miscalculated (also wrong -- 60 calls from a
 * five-second poll span ~295 seconds, and noticing that arithmetic did not
 * fit is what stopped a correct calculation being "fixed").
 *
 * So: measure before diagnosing.
 *
 *	awk 'END {print length($0)}' broker-audit.log
 *	python3 -c 'import json,sys; print(sum(1 for l in open(sys.argv[1]) if not _ok(l)))' ...
 *
 * The second must test whether each line PARSES, not whether it starts with
 * a brace and ends with one. It used to be:
 *
 *	awk '!/^\{.*\}$/ {n++} END {print n+0}' broker-audit.log
 *
 * and that cannot see what it was written for. A line cut mid-field and
 * ending in a brace -- which is exactly the shape a truncated record takes
 * on a narrow terminal -- matches `^{.*}$` and is counted as sound. It was
 * run at 1.71.3 on a record that read
 *
 *	... "remote_addr":"10.0.2.2","args_sha256}
 *
 * and answered zero, i.e. "the file is fine", about a line that is not
 * valid JSON. The answer happened to be right about the FILE and was
 * arrived at without the check being able to tell. **A check that cannot
 * distinguish the two cases must not be offered as the thing that
 * distinguishes them.**
 *
 * Something that actually parses each line:
 *
 *	python3 -c 'import json,sys
 *	bad=[i for i,l in enumerate(open(sys.argv[1]),1)
 *	     if l.strip() and not _try(l)]
 *	print(len(bad), bad[:5])' broker-audit.log
 *
 * or, without python on the appliance, jq:
 *
 *	jq -e . broker-audit.log >/dev/null || echo "at least one record is not JSON"
 *
 * # GETTING ONE FIELD OUT WITHOUT THE TERMINAL IN THE WAY
 *
 * The reason these records get cut is that they are wider than the window.
 * Asking for the field instead of the line avoids the problem entirely:
 *
 *	grep core.backup.restore broker-audit.log | tr ',' '\n' | grep -E 'result|detail'
 */
type summaryKey struct{ verb, actor string }

type summaryVal struct {
	calls int
	first time.Time
	last  time.Time
	uid   uint32
	mod   string
}

type Auditor struct {
	mu   sync.Mutex
	f    *os.File
	slog *syslog.Writer

	window  time.Duration
	pending map[summaryKey]*summaryVal
	done    chan struct{}
	closed  bool
	// reset wakes the flush loop when the window changes (1.189.2).
	reset chan struct{}
}

// SummaryWindow is how often counted read-only calls are flushed.
const SummaryWindow = 5 * time.Minute

func NewAuditor(path string) (*Auditor, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	a := &Auditor{
		f:       f,
		window:  SummaryWindow,
		pending: map[summaryKey]*summaryVal{},
		done:    make(chan struct{}),
		reset:   make(chan struct{}, 1),
	}
	// Syslog is best effort. Losing it must not stop the broker from running,
	// but the local file write is mandatory.
	if w, err := syslog.New(syslog.LOG_AUTHPRIV|syslog.LOG_NOTICE, "panel-brokerd"); err == nil {
		a.slog = w
	}
	go a.flushLoop()
	return a, nil
}

// SetWindow adjusts the summary interval. Intended for tests.
//
// The loop is woken to take it at once (1.189.2). It started waiting the
// moment the auditor was made, and when it got there first it waited out
// the five-minute default before reading the new one: the test asking for
// a tenth of a second failed under load, now and then, for that.
func (a *Auditor) SetWindow(d time.Duration) {
	a.mu.Lock()
	a.window = d
	a.mu.Unlock()
	select {
	case a.reset <- struct{}{}:
	default: // already woken
	}
}

// Note records a completed call.
//
// A successful call to a verb marked HighVolume is counted; everything else is
// written out in full. Failures and refusals are never summarised, whatever
// the verb: a flood of denials is the most interesting thing the trail can
// contain, and counting it would be exactly backwards.
func (a *Auditor) Note(r AuditRecord, summarise bool) {
	if !summarise || r.Result != "ok" {
		a.Write(r)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	k := summaryKey{verb: r.Verb, actor: r.Actor}
	v, ok := a.pending[k]
	if !ok {
		v = &summaryVal{first: time.Now(), uid: r.PeerUID, mod: r.Module}
		a.pending[k] = v
	}
	v.calls++
	v.last = time.Now()
}

func (a *Auditor) flushLoop() {
	for {
		a.mu.Lock()
		w := a.window
		a.mu.Unlock()

		t := time.NewTimer(w)
		select {
		case <-a.done:
			t.Stop()
			return
		case <-a.reset:
			t.Stop() // the window changed: waited again from now, with it
		case <-t.C:
			a.Flush()
		}
	}
}

// Flush writes a summary record for each counted verb and clears the counters.
func (a *Auditor) Flush() {
	a.mu.Lock()
	if len(a.pending) == 0 {
		a.mu.Unlock()
		return
	}
	pending := a.pending
	a.pending = map[summaryKey]*summaryVal{}
	a.mu.Unlock()

	for k, v := range pending {
		a.Write(AuditRecord{
			TS:        v.last,
			PeerUID:   v.uid,
			Module:    v.mod,
			Verb:      k.verb,
			Actor:     k.actor,
			Result:    "ok-summary",
			Calls:     v.calls,
			Since:     v.first.Unix(),
			WindowSec: int(v.last.Sub(v.first).Seconds()),
		})
	}
}

func (a *Auditor) Write(r AuditRecord) {
	if r.TS.IsZero() {
		r.TS = time.Now()
	}
	r.Tier = "broker"
	line, err := json.Marshal(r)
	if err != nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.f.Write(append(line, '\n'))
	a.f.Sync()
	if a.slog != nil {
		a.slog.Notice(string(line))
	}
}

func (a *Auditor) Close() error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	close(a.done)
	a.mu.Unlock()

	// Anything counted but not yet flushed still has to reach the trail.
	a.Flush()

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.slog != nil {
		a.slog.Close()
	}
	return a.f.Close()
}
