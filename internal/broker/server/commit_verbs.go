package server

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"
	"unicode"

	"panel/internal/broker/proto"
)

// MaxRulesetBytes caps a candidate body. Real configuration files are
// kilobytes.
const MaxRulesetBytes = 512 << 10

// Window bounds for commit-confirm. Too short and a slow reconnection loses a
// good change; too long and a bad one is live for that whole time.
const (
	MinConfirmWindow     = 15 * time.Second
	MaxConfirmWindow     = 15 * time.Minute
	DefaultConfirmWindow = 60 * time.Second
)

type rulesetArgs struct {
	Body      string          `json:"body"`
	WindowSec int             `json:"window_sec,omitempty"`
	Note      string          `json:"note,omitempty"`
	Model     json.RawMessage `json:"model,omitempty"`
}

type tokenArgs struct {
	Token  string `json:"token"`
	Reason string `json:"reason,omitempty"`
}

// commitVerbs describes one subject managed with commit-confirm.
//
// The firewall got these first and they are not about firewalls: check,
// install provisionally, undo unless somebody confirms. Anything whose failure
// mode is "the machine stops answering" wants the same discipline, and writing
// it twice would be two chances to get the rollback wrong.
//
// Nothing registers these at 0.98.0. The OpenBSD subjects that did -- pf,
// unbound, dhcpd -- were removed with the rest of that platform, and no Linux
// subject exists yet. This and CommitManager are kept deliberately: they are
// the check -> commit -> confirm -> rollback machinery the nftables and
// ifupdown-ng writers are meant to reuse, and they are covered by their own
// tests without any subject attached.
type commitVerbs struct {
	// AlsoFor names modules besides Module permitted to invoke these
	// verbs. See Verb.AlsoFor.
	AlsoFor []string
	Module  string // e.g. "fw"
	Prefix  string // e.g. "fw.ruleset"
	Subject string // for the summaries a person reads
	Needs   []UnveilPath
	Manager *CommitManager

	/* BeforeCommit runs with the commit's own arguments, before the
	 * manager installs anything.
	 *
	 * One subject needs it. Applying an interface change means bouncing
	 * *that* interface -- `ifdown eth1 && ifup eth1` -- rather than
	 * restarting all of networking, which would take the uplink down with
	 * it and drop the panel for everybody rather than the one person
	 * making the change. So the apply command depends on which stanza was
	 * edited, and this is where the subject learns it.
	 *
	 * Returning an error refuses the commit, which is what an interface
	 * name that would not survive a shell should do.
	 *
	 * What it returns is the change's Scope (1.92.6): stored with the
	 * pending change and handed to the manager's Prepare before the apply
	 * and before any undo. It used to set a variable here that the apply
	 * read, on the claim that Commit holds the manager's lock throughout
	 * -- it does not; it releases it after checking nothing is pending --
	 * and a broker that restarted mid-window forgot it entirely.
	 */
	BeforeCommit func(args json.RawMessage) (scope string, err error)

	/* Redact, when set, is applied to both the body sent and the body
	 * rendered before they are compared: the VPN's file goes to a page
	 * with its keys replaced (1.135.2), so what comes back cannot carry
	 * them. Everything else must still match. */
	Redact func(string) string

	/* Hold, when set, refuses a commit with its reason (1.97.0): the
	 * interfaces and DHCP wait while switching Router on is being
	 * settled, whose undoing puts their files back. */
	Hold func() string

	/* Render turns a check's or a commit's arguments into the text that
	 * is checked or installed (1.92.1). REQUIRED.
	 *
	 * Until 1.92.1 these verbs took the caller's `body` and installed it,
	 * checked only by the subject's own tool. The render verbs existed so
	 * that the models' validation would decide what is installable -- and
	 * the commit did not use them. So any account allowed to edit a
	 * subject could install text no model can produce:
	 *
	 *   dns   `dhcp-script=/some/program`, which dnsmasq runs as root
	 *   vpn   `PostUp = <command>`, which wg-quick runs as root
	 *   net   `up <command>` in /etc/network/interfaces, run as root
	 *   fw    `include "/etc/shadow"`, which `nft -c` echoes back line by
	 *         line in the check's output
	 *
	 * Now the caller sends the MODEL and Render produces the text. A body,
	 * if the caller also sends one, must be what the model renders to
	 * (comments aside -- renders carry a timestamp); what is installed is
	 * always Render's, never the caller's.
	 */
	Render func(ctx context.Context, req proto.Request) (rendered, error)
}

/* rendered is what a subject's Render produced. Problems are reasons the
 * model will not render -- an ordinary answer, reported as ok:false --
 * where an error is a fault. */
type rendered struct {
	Body     string
	Model    json.RawMessage
	Problems []string
	// ModelFile is where the model is kept once installed; see
	// CommitOpts.ModelFile. Empty is model.json.
	ModelFile string
}

func registerCommitVerbs(reg *Registry, c commitVerbs) {
	/* Other modules permitted to use this subject's commit path.
	 *
	 * The firewall's is shared with net, because the Interfaces page owns
	 * the connection-sharing toggle and has to be able to check and
	 * commit the ruleset it asked for. Named here rather than loosened in
	 * the broker's ownership check -- see Verb.AlsoFor. */
	also := c.AlsoFor
	if c.Render == nil {
		// At start, before the socket listens: a subject that would
		// install its caller's text must not be registrable at all.
		panic("broker: commit subject " + c.Prefix + " has no Render")
	}
	validBody := func(args json.RawMessage) error {
		if len(args) > 2*MaxRulesetBytes {
			return proto.Errorf(proto.CodeBadArgs, "larger than %d bytes", 2*MaxRulesetBytes)
		}
		var a rulesetArgs
		if err := json.Unmarshal(args, &a); err != nil {
			return proto.Errorf(proto.CodeBadArgs, "args must be an object carrying the model")
		}
		if len(a.Body) > MaxRulesetBytes {
			return proto.Errorf(proto.CodeBadArgs, "larger than %d bytes", MaxRulesetBytes)
		}
		return nil
	}

	/* candidate is the text to check or install: Render's, from the
	 * caller's model. A problem is returned as the reason, for the page. */
	/* candidate's answer. A struct, not four return values (1.96.0): with
	 * two strings side by side a refusal was once returned as the model's
	 * file name and the check passed -- caught by render_only_test. */
	type cand struct {
		body, modelFile, problem string
		model                    json.RawMessage
	}
	candidate := func(ctx context.Context, req proto.Request) (cand, error) {
		var a rulesetArgs
		json.Unmarshal(req.Args, &a)
		r, err := c.Render(ctx, req)
		if err != nil {
			return cand{}, err
		}
		if len(r.Problems) > 0 {
			return cand{problem: strings.Join(r.Problems, "; ")}, nil
		}
		if r.Body == "" {
			return cand{problem: c.Subject + " rendered to nothing"}, nil
		}
		sent, made := a.Body, r.Body
		if c.Redact != nil {
			sent, made = c.Redact(sent), c.Redact(made)
		}
		if a.Body != "" && stripComments(sent) != stripComments(made) {
			return cand{problem: "the configuration sent is not what its model renders to, " +
				"so nothing was installed; the panel installs only what it renders itself"}, nil
		}
		return cand{body: r.Body, model: r.Model, modelFile: r.ModelFile}, nil
	}

	reg.Add(&Verb{
		Name:     c.Prefix + ".check",
		Module:   c.Module,
		AlsoFor:  also,
		Summary:  "Validate a candidate for " + c.Subject + " without loading it.",
		Mutates:  false,
		Needs:    c.Needs,
		Validate: validBody,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			cd, err := candidate(ctx, req)
			if err != nil {
				return nil, err
			}
			body, problem := cd.body, cd.problem
			if problem != "" {
				return map[string]any{"ok": false, "output": problem}, nil
			}
			out, err := c.Manager.Check(body)
			if err != nil {
				detail := out
				if detail == "" {
					detail = err.Error()
				}
				return map[string]any{"ok": false, "output": detail}, nil
			}
			return map[string]any{"ok": true, "output": out}, nil
		},
	})

	reg.Add(&Verb{
		Name:    c.Prefix + ".commit",
		Module:  c.Module,
		AlsoFor: also,
		Summary: "Install " + c.Subject + " provisionally, to be confirmed or undone.",
		Mutates: true,
		Needs:   c.Needs,
		Validate: func(args json.RawMessage) error {
			if err := validBody(args); err != nil {
				return err
			}
			var a rulesetArgs
			json.Unmarshal(args, &a)
			if a.WindowSec != 0 {
				w := time.Duration(a.WindowSec) * time.Second
				if w < MinConfirmWindow || w > MaxConfirmWindow {
					return proto.Errorf(proto.CodeBadArgs,
						"the confirmation window must be between %s and %s",
						MinConfirmWindow, MaxConfirmWindow)
				}
			}
			/* The note, which is written to the audit trail as of
			 * 1.56.0 and was unvalidated while it was merely held in
			 * memory for the duration of a countdown.
			 *
			 * Persisting caller-supplied text changes what it can do.
			 * A control character is the part that matters: the audit
			 * log is one JSON object per line, and although the
			 * encoder escapes what it writes, a reader that splits on
			 * newlines and a value that contains one are a bad pair to
			 * rely on an encoder to keep apart. The length bound stops
			 * the trail being used as storage. */
			if err := validNote(a.Note); err != nil {
				return err
			}
			return nil
		},
		/* What this commit was, for the audit trail.
		 *
		 * The note and nothing else -- never a.Body, which is the
		 * rendered ruleset and exactly the content the trail records the
		 * existence of rather than the substance of.
		 */
		Detail: func(args json.RawMessage) string {
			var a rulesetArgs
			json.Unmarshal(args, &a)
			return a.Note
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			/* The subject's own preparation, before anything is
			 * installed. Only the interfaces use it -- see BeforeCommit.
			 * An error here refuses the commit, which is what an
			 * interface name that would not survive a shell should do. */
			scope := ""
			if c.BeforeCommit != nil {
				var err error
				if scope, err = c.BeforeCommit(req.Args); err != nil {
					return nil, err
				}
			}
			if c.Hold != nil {
				if why := c.Hold(); why != "" {
					return nil, proto.Errorf(proto.CodeFailed, "%s", why)
				}
			}
			var a rulesetArgs
			json.Unmarshal(req.Args, &a)
			/* The caller's body is never installed; see commitVerbs.Render.
			 * From here on a.Body and a.Model are Render's. */
			cd, err := candidate(ctx, req)
			if err != nil {
				return nil, err
			}
			body, model, modelFile, problem := cd.body, cd.model, cd.modelFile, cd.problem
			if problem != "" {
				return map[string]any{"ok": false, "problem": problem}, nil
			}
			a.Body, a.Model = body, model
			window := DefaultConfirmWindow
			if a.WindowSec > 0 {
				window = time.Duration(a.WindowSec) * time.Second
			}
			/* A change that only alters comments does not need a
			 * confirm window.
			 *
			 * The window exists because installing a configuration can
			 * take away the connection you are installing it over -- a
			 * firewall rule that drops your port, an interface address
			 * you cannot reach. Rolling back is how you get in again.
			 *
			 * Renaming a VPN peer cannot do that. WireGuard has no name
			 * field, so the panel keeps it in its own model and writes it
			 * into the rendered file as a COMMENT. The user renamed a
			 * device and was handed a countdown and a "roll back now"
			 * button for a label.
			 *
			 * VERIFIED, not claimed. The caller does not get to say "this
			 * one is harmless" -- that is exactly the assertion an
			 * attacker or a bug would make. The bodies are compared with
			 * comments and blank lines removed, and only if what remains
			 * is identical does the window get skipped.
			 */
			if onlyCommentsChanged(c.Manager, a.Body) {
				info, err := c.Manager.CommitWith(a.Body, CommitOpts{
					/* NoConfirm, not Window: 0.
					 *
					 * Zero already means "use the default" inside
					 * CommitWith, so the first version of this produced a
					 * full sixty-second window and looked like it had done
					 * nothing -- the user renamed a peer and was asked to
					 * confirm it anyway. An intent has to be said, not
					 * implied through a value that already means something
					 * else. */
					NoConfirm: true, Scope: scope,
					Actor: req.Actor.User, Note: a.Note, Model: a.Model, ModelFile: modelFile,
				})
				if err != nil {
					return nil, proto.Errorf(proto.CodeFailed, "%s", err.Error())
				}
				return info, nil
			}

			info, err := c.Manager.CommitWith(a.Body, CommitOpts{
				Window: window, Actor: req.Actor.User, Note: a.Note, Model: a.Model,
				Scope: scope, ModelFile: modelFile,
			})
			if err != nil {
				return nil, proto.Errorf(proto.CodeFailed, "%s", err.Error())
			}
			return info, nil
		},
	})

	reg.Add(&Verb{
		Name:    c.Prefix + ".confirm",
		Module:  c.Module,
		AlsoFor: also,
		Summary: "Keep " + c.Subject + " installed by the last commit.",
		Mutates: true,
		Needs:   c.Needs,
		Validate: func(args json.RawMessage) error {
			var a tokenArgs
			if err := json.Unmarshal(args, &a); err != nil || a.Token == "" {
				return proto.Errorf(proto.CodeBadArgs, "a token is required")
			}
			return nil
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a tokenArgs
			json.Unmarshal(req.Args, &a)
			if err := c.Manager.Confirm(a.Token); err != nil {
				return nil, proto.Errorf(proto.CodeFailed, "%s", err.Error())
			}
			return map[string]any{"ok": true}, nil
		},
	})

	reg.Add(&Verb{
		Name:    c.Prefix + ".extend",
		Module:  c.Module,
		AlsoFor: also,
		Summary: "Hold " + c.Subject + " unconfirmed for longer.",
		Mutates: true,
		Needs:   c.Needs,
		Validate: func(args json.RawMessage) error {
			var a tokenArgs
			if err := json.Unmarshal(args, &a); err != nil || a.Token == "" {
				return proto.Errorf(proto.CodeBadArgs, "a token is required")
			}
			return nil
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a tokenArgs
			json.Unmarshal(req.Args, &a)
			info, err := c.Manager.Extend(a.Token, DefaultConfirmWindow)
			if err != nil {
				/* Reported as a refusal with the current state rather than
				 * as a failed call: "already at the ceiling" is a true
				 * answer to a reasonable question, and the page needs the
				 * deadline back either way so its countdown stays right. */
				return map[string]any{"ok": false, "problem": err.Error(),
					"pending": info}, nil
			}
			return map[string]any{"ok": true, "pending": info}, nil
		},
	})

	reg.Add(&Verb{
		Name:    c.Prefix + ".rollback",
		Module:  c.Module,
		AlsoFor: also,
		Summary: "Restore the previous " + c.Subject + " now, without waiting.",
		Mutates: true,
		Needs:   c.Needs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a tokenArgs
			json.Unmarshal(req.Args, &a)
			reason := a.Reason
			if reason == "" {
				reason = "asked for by " + req.Actor.User
			}
			if err := c.Manager.Rollback(reason); err != nil {
				return nil, proto.Errorf(proto.CodeFailed, "%s", err.Error())
			}
			return map[string]any{"ok": true}, nil
		},
	})

	reg.Add(&Verb{
		Name:    c.Prefix + ".pending",
		Module:  c.Module,
		AlsoFor: also,
		Summary: "Report a commit awaiting confirmation, if there is one.",
		Mutates: false,
		/* The shell's confirm/rollback band polls this every five seconds,
		 * on every page, for every subject in PENDING_SUBJECTS -- so a
		 * trail recording each call is ~17,000 entries a day saying
		 * "nothing is pending", which buries the commits and rollbacks
		 * that are the reason this trail exists. Counted and summarised
		 * instead, the same as core.logs.read and for the same reason. */
		HighVolume: true,
		Needs:      c.Needs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return map[string]any{"pending": c.Manager.Pending()}, nil
		},
	})
}

/* onlyCommentsChanged reports whether a new body differs from the
 * installed one in comments and whitespace alone.
 *
 * The comparison strips `#` comments and blank lines from both sides. A
 * line whose only change is its trailing comment is normalised to the
 * same text, so a peer rename -- which writes the name into a comment --
 * compares equal while any real edit does not.
 *
 * Conservative in the direction that matters: anything it cannot read
 * confidently returns false, which means the confirm window stays. A
 * false negative costs somebody a countdown they did not need; a false
 * positive installs a locking change with no way back.
 */
func onlyCommentsChanged(m *CommitManager, next string) bool {
	if m == nil {
		return false
	}
	cur, err := os.ReadFile(m.confPath)
	if err != nil {
		// Nothing installed yet, or unreadable. Not a comment-only change.
		return false
	}
	a := stripComments(string(cur))
	b := stripComments(next)
	return a != "" && a == b
}

func stripComments(body string) string {
	var out []string
	for _, line := range strings.Split(body, "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

/* validNote bounds the free text a caller may attach to a commit.
 *
 * MaxNoteLen is generous enough for the sentence a reorder writes ("moved
 * \u201cblock the lab\u201d above \u201cestablished\u201d in the input chain") and far
 * short of anything worth storing. Control characters are refused outright
 * rather than stripped: a caller sending one has not made a typo, and
 * silently rewriting input is how a value ends up different from what the
 * sender believes it sent.
 */
const MaxNoteLen = 200

func validNote(note string) error {
	if len(note) > MaxNoteLen {
		return proto.Errorf(proto.CodeBadArgs,
			"the note must be %d characters or fewer", MaxNoteLen)
	}
	for _, r := range note {
		if r == '\n' || r == '\r' || r == '\t' || unicode.IsControl(r) {
			return proto.Errorf(proto.CodeBadArgs,
				"the note may not contain control characters")
		}
	}
	return nil
}
