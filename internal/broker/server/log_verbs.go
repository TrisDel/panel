package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"panel/internal/broker/proto"
)

/* Reading the machine's logs.
 *
 * THE RULE THIS RESTS ON: an id, never a path.
 *
 * logs.read("daemon"), not logs.read("/var/log/daemon"). A path parameter is
 * "read any file the broker can reach" wearing a modest name, and it would be
 * the most powerful verb in the panel by a wide margin -- one grant of it and
 * somebody can read the database, the models, /etc/master.passwd. The list is
 * declared here and the caller chooses from it.
 *
 *
 * WHY EVERYTHING GOES THROUGH THIS, EVEN THE WORLD-READABLE ONES
 *
 * OpenBSD's modes are mixed: messages and wtmp are 644, daemon and authlog are
 * 640 root:wheel, secure and cron/log are 600. A module could read messages
 * directly with no privilege at all.
 *
 * It does not, for three reasons. Reading some logs one way and some another
 * makes the feature's behaviour depend on file modes a site can change, and
 * somebody who hardens to 640 across the board gets a viewer that silently
 * shows nothing -- and empty reads as "nothing happened", which is the worst
 * failure a log viewer has. "Can read logs" is a permission an operator
 * understands; "can read logs except the 640 ones" is not. And the alternative,
 * putting a _panel account in wheel, grants far more than log reading and is
 * invisible to whoever reads the permission list later.
 *
 *
 * WHAT THIS ASSUMES OF EVERYTHING ELSE
 *
 * That the panel's own log lines say what happened and never what it was. The
 * audit trail was built that way; the daemon log holds it today only because
 * nobody has broken it. scripts/log-discipline-check.py is what makes that
 * deliberate, and it exists because this verb does: before a viewer, a careless
 * line needed a root shell to read; after one, it needs a permission.
 */

/* Sensitive reports whether an id names a log that needs the stronger
 * permission. Exported because the tier that enforces permissions is the API,
 * not the broker: this is the one place that knows which logs name people, and
 * a second list up there would be a second list that drifts.
 */
func Sensitive(id string) bool {
	src := findLog(id)
	return src != nil && src.Sensitive
}

// LogIDs is the declared list, for a caller that wants to say what exists.
func LogIDs() []string { return logIDs() }

// A log the panel will show, and why it is worth showing.
type logSource struct {
	ID   string
	Path string
	// What it is, in the words somebody looking for a problem would use.
	About string
	// Sensitive marks a log that names people and their failures. It is read
	// through a separate permission: somebody who may watch the daemons is not
	// thereby somebody who may read who failed to log in.
	Sensitive bool
	/* Journal, when not nil, is what journalctl is asked for this log on
	 * a machine that has no such file but keeps a journal (1.118.0, the
	 * operator's decision): Debian 12 and 13 keep the system's messages
	 * and sign-ins there, with no syslog daemon writing files. Fixed
	 * arguments, chosen here; the caller still names only the id. */
	Journal []string
}

/* The declared list.
 *
 * Adding to it is a deliberate act, which is the point. pflog is deliberately
 * absent: it is a pcap, not text, and would need tcpdump to render -- a
 * different feature wearing this one's clothes.
 */
/* The list, rewritten for the system this actually runs on.
 *
 * It was OpenBSD's: daemon, authlog, maillog, xferlog -- names from a
 * different operating system. So the Logs page offered six sources of
 * which one existed, and the rest read
 * as a panel that could not find its own machine's logs.
 *
 * And the panel's OWN logs were not on it. Every error message in this
 * tree that says "check /var/log/panel/panel.log" was pointing somewhere
 * the panel itself would not show you, which is the most useful file on
 * the machine for anybody who has opened this page.
 */
var logSources = []logSource{
	/* First, because it is why somebody is here. Every "check the log"
	 * message in this tree names this file. */
	{ID: "panel", Path: "/var/log/panel/panel.log",
		About: "This panel: its daemons starting, failing and reloading."},

	/* The privileged helper's record of every change made through the
	 * panel. Sensitive because it names who did what. */
	{ID: "audit", Path: "/var/log/panel/broker-audit.log", Sensitive: true,
		About: "Every change made through this panel, and by whom."},

	/* Where a syslog daemon writes everything -- the kernel, the daemons,
	 * and anything without a log of its own; on Debian, with no syslog
	 * daemon, the whole journal. */
	{ID: "messages", Path: "/var/log/messages", Journal: []string{},
		About: "The kernel, the daemons, and anything without a log of its own."},

	/* dnsmasq is pointed at its own file by the DNS module -- see
	 * dnsmasqconf's LogFacility -- so it is the one service with a log
	 * the panel put there itself. */
	{ID: "dnsmasq", Path: "/var/log/dnsmasq.log",
		About: "DNS and DHCP: queries answered, leases handed out."},

	/* The file where rsyslog or syslog-ng splits auth out; on Debian, with
	 * neither, the journal's auth facilities. */
	{ID: "authlog", Path: "/var/log/auth.log", Sensitive: true,
		Journal: []string{"--facility=auth,authpriv"},
		About:   "Who signed in: SSH, sudo and the console."},
}

// MaxLogLines caps one read.
//
// A log viewer asks repeatedly and a log is unbounded, so the answer has to be
// bounded by something other than the file's length.
const MaxLogLines = 500

// MaxLogBytes caps the scan regardless of the line count, since a log with one
// enormous line is still a log.
const MaxLogBytes = 2 << 20

// LogsConfig configures the verbs.
type LogsConfig struct {
	// Dir, when set, replaces /var/log. For the tests.
	Dir string
	/* Journalctl is the journal's reader, when the machine has one; ""
	 * when it has not (and for tests, with Dir), and then only files are
	 * read. */
	Journalctl string
}

/* journalLines is the end of the journal, as journalctl prints it in the
 * classic syslog form ("Oct 02 14:01:07 host sshd[812]: ..."), for the
 * source's own fixed arguments. With match, more is asked for and only the
 * lines containing it kept, as tail does with a file. */
func journalLines(ctx context.Context, bin string, src logSource, n int, match string) ([]string, bool, error) {
	if n <= 0 || n > MaxLogLines {
		n = MaxLogLines
	}
	ask := n
	if match != "" {
		ask = 20 * MaxLogLines
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	args := append([]string{"--no-pager", "--quiet", "--output=short", "--lines=" + fmt.Sprint(ask)}, src.Journal...)
	cmd := exec.CommandContext(cctx, bin, args...)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	if err := cmd.Start(); err != nil {
		return nil, false, err
	}
	sc := bufio.NewScanner(io.LimitReader(out, MaxLogBytes))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	ring := make([]string, 0, n)
	truncated := false
	for sc.Scan() {
		line := sc.Text()
		if match != "" && !strings.Contains(line, match) {
			continue
		}
		if len(ring) == n {
			ring = ring[1:]
			truncated = true
		}
		ring = append(ring, line)
	}
	io.Copy(io.Discard, out)
	if err := cmd.Wait(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, false, fmt.Errorf("reading the journal: %s", msg)
	}
	return ring, truncated, nil
}

type logsArgs struct {
	// ID names one of the declared logs. Not a path: see the note above.
	ID string `json:"id"`
	// Lines is how many from the end, capped.
	Lines int `json:"lines,omitempty"`
	// Match, when set, keeps only lines containing it. Done here rather than
	// in the browser so a search covers the whole tail rather than the part
	// that happened to be sent.
	Match string `json:"match,omitempty"`
}

// RegisterLogVerbs installs the listing and reading verbs.
func RegisterLogVerbs(reg *Registry, cfg LogsConfig) {
	pathOf := func(src logSource) string {
		if cfg.Dir == "" {
			return src.Path
		}
		return cfg.Dir + "/" + src.ID
	}

	needs := []UnveilPath{}
	for _, src := range logSources {
		needs = append(needs, UnveilPath{Path: pathOf(src), Perms: "r"})
	}
	// Read from the journal: a source with no file, on a machine with one.
	journal := func(src logSource) bool {
		if cfg.Journalctl == "" || src.Journal == nil {
			return false
		}
		_, err := os.Stat(pathOf(src))
		return err != nil
	}
	/* The journal itself (/var/log/journal, /run/log/journal) is under
	 * /var/log and /run, which the broker reads already (brokerPaths). */

	reg.Add(&Verb{
		Name:    "core.logs.list",
		Module:  "core",
		Summary: "List the logs this panel will show.",
		Needs:   needs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			out := []map[string]any{}
			for _, src := range logSources {
				entry := map[string]any{
					"id": src.ID, "about": src.About, "sensitive": src.Sensitive,
				}
				/* Whether it is there, and how big.
				 *
				 * A machine that serves no mail has no maillog, and saying so
				 * is better than offering a log that answers with nothing --
				 * which reads as "nothing has happened" rather than "this does
				 * not apply here". */
				if fi, err := os.Stat(pathOf(src)); err == nil {
					entry["present"] = true
					entry["bytes"] = fi.Size()
					entry["modified"] = fi.ModTime().UTC().Format("2006-01-02T15:04:05Z")
				} else if journal(src) {
					entry["present"] = true
					entry["from"] = "journal"
				} else {
					entry["present"] = false
				}
				out = append(out, entry)
			}
			return map[string]any{"logs": out}, nil
		},
	})

	reg.Add(&Verb{
		Name:    "core.logs.read",
		Module:  "core",
		Summary: "Read the end of one of the declared logs.",
		// A viewer polls, and a trail recording every poll drowns the entries
		// that matter.
		HighVolume: true,
		Needs:      needs,
		Validate: func(args json.RawMessage) error {
			var a logsArgs
			if err := json.Unmarshal(args, &a); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "args must be an object")
			}
			if a.ID == "" {
				return proto.Errorf(proto.CodeBadArgs, "which log? give an id from core.logs.list")
			}
			if findLog(a.ID) == nil {
				/* The ids are named back, because a caller asking for one that
				 * does not exist has almost always guessed a filename -- and
				 * saying "no such log" without saying which there are leaves
				 * them guessing again. */
				return proto.Errorf(proto.CodeBadArgs,
					"%q is not a log this panel shows; it shows %s",
					a.ID, strings.Join(logIDs(), ", "))
			}
			return nil
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a logsArgs
			if err := json.Unmarshal(req.Args, &a); err != nil {
				return nil, proto.Errorf(proto.CodeBadArgs, "unreadable arguments")
			}
			src := findLog(a.ID)
			if journal(*src) {
				lines, truncated, err := journalLines(ctx, cfg.Journalctl, *src, a.Lines, a.Match)
				if err != nil {
					return nil, proto.Errorf(proto.CodeFailed, "%s", err.Error())
				}
				return map[string]any{"id": src.ID, "present": true, "from": "journal",
					"lines": lines, "truncated": truncated}, nil
			}
			lines, truncated, err := tail(pathOf(*src), a.Lines, a.Match)
			if err != nil {
				if os.IsNotExist(err) {
					return map[string]any{
						"id": src.ID, "present": false, "lines": []string{},
					}, nil
				}
				return nil, proto.Errorf(proto.CodeFailed, "%s", err.Error())
			}
			return map[string]any{
				"id": src.ID, "present": true, "lines": lines,
				"truncated": truncated,
			}, nil
		},
	})
}

func findLog(id string) *logSource {
	for i := range logSources {
		if logSources[i].ID == id {
			return &logSources[i]
		}
	}
	return nil
}

func logIDs() []string {
	out := make([]string, 0, len(logSources))
	for _, s := range logSources {
		out = append(out, s.ID)
	}
	sort.Strings(out)
	return out
}

/* tail returns the last n lines, optionally only those containing match.
 *
 * Read forwards keeping a ring of the last n, rather than seeking backwards.
 * A log is appended to while this runs and the lines are of no fixed length,
 * so seeking would mean handling a file that grew under the read; a bounded
 * scan of a bounded number of bytes is simpler and cannot get that wrong.
 */
func tail(path string, n int, match string) ([]string, bool, error) {
	if n <= 0 || n > MaxLogLines {
		n = MaxLogLines
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	truncated := false
	if fi.Size() > MaxLogBytes {
		// Only the end is read: the beginning of a large log is not what
		// somebody watching one is looking for.
		if _, err := f.Seek(fi.Size()-MaxLogBytes, 0); err != nil {
			return nil, false, err
		}
		truncated = true
	}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	ring := make([]string, 0, n)
	for sc.Scan() {
		line := sc.Text()
		if match != "" && !strings.Contains(line, match) {
			continue
		}
		if len(ring) == n {
			ring = ring[1:]
			truncated = true
		}
		ring = append(ring, line)
	}
	if err := sc.Err(); err != nil {
		return nil, truncated, fmt.Errorf("reading %s: %w", path, err)
	}
	if truncated && fi.Size() > MaxLogBytes {
		// The first line after a mid-file seek is half a line.
		if len(ring) > 0 {
			ring = ring[1:]
		}
	}
	return ring, truncated, nil
}
