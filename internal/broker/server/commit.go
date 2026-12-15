package server

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"panel/internal/secret"
)

// Commit-confirm, for any file whose mistake can take the machine off the
// network. Written for pf and kept when the OpenBSD tree was removed at 0.98.0:
// nothing about it is specific to a firewall or to a platform, and it is what
// the nftables and ifupdown-ng writers are meant to use.
//
// A ruleset that parses can still cut off the person who loaded it, and the
// loader has no opinion about that. So a commit is provisional: the new
// ruleset is loaded, a timer is armed, and unless a confirmation arrives over
// a *fresh connection* within the window, the previous ruleset is restored.
//
// The confirmation has to come over a new connection because that is the whole
// property being tested. If the change locked you out, no confirmation can
// reach the panel, and the machine repairs itself without anyone driving to it.
//
// The timer lives here rather than in the interface tier, because the interface
// crashing or being restarted mid-window must not cancel the rollback. The
// pending state is written to disk for the same reason: if this process dies
// and comes back, it finds the pending commit and either re-arms the timer or,
// if the window has already passed, rolls back at once.

// PendingCommit is the state persisted across a restart of the broker.
type PendingCommit struct {
	Token    string `json:"token"`
	Snapshot string `json:"snapshot"`
	// SnapshotAbsent says there was no file at all when this commit was made,
	// so undoing it means removing the file rather than writing one back.
	//
	// Absence used to be collapsed into content: a missing file was snapshotted
	// as a comment saying no ruleset was installed, and restoring wrote that
	// comment out. For a ruleset the difference hardly shows. For a
	// hostname.if it is the whole thing -- netstart(8) creates an interface
	// for any file that exists, comment or not -- so rolling back the first
	// tunnel somebody added left a hostname.wgN behind that made an empty
	// interface at every boot and that the panel counted as configured.
	SnapshotAbsent bool `json:"snapshot_absent,omitempty"`
	// Removing says this commit's target state is no file, so confirming it
	// leaves nothing and rolling it back puts the file back.
	Removing    bool      `json:"removing,omitempty"`
	Deadline    time.Time `json:"deadline"`
	CommittedAt time.Time `json:"committed_at"`
	Actor       string    `json:"actor"`
	Note        string    `json:"note,omitempty"`
	// Changes are the lines added and taken away (ShowChanges; 1.199.6).
	Changes []string `json:"changes,omitempty"`
	// Model is the structured ruleset this text was rendered from, kept only
	// until the commit is confirmed. It is written out at that point and not
	// before: the file on disk should describe what is actually loaded, and a
	// commit that gets rolled back never was.
	Model json.RawMessage `json:"model,omitempty"`
	// Scope is what the subject needs to know to apply or undo this
	// change, beyond the file: for the interfaces, which one to bounce.
	// Stored with the change (1.92.6) so a rollback after a restart knows
	// it too -- it used to live only in the broker's memory, so a rollback
	// by a restarted broker would have run `ifup ''`.
	Scope string `json:"scope,omitempty"`
	// ModelFile is where Model is kept once confirmed (1.96.0); empty is
	// model.json. See CommitOpts.ModelFile.
	ModelFile string `json:"model_file,omitempty"`
}

// PendingInfo is the shape reported to a caller.
type PendingInfo struct {
	Token     string    `json:"token"`
	Deadline  time.Time `json:"deadline"`
	Remaining int       `json:"remaining_sec"`
	Actor     string    `json:"actor"`
	// Removing says the pending change took the configuration away rather than
	// installing one, so an interface can describe it the right way round.
	//
	// Without it the banner reads from the commit path and tells somebody
	// their interface is configured and running at the exact moment they are
	// deciding whether to keep it removed -- the opposite of what happened,
	// where being wrong costs the most.
	Removing bool `json:"removing,omitempty"`
	// Scope is the change's (1.96.0): "router:off" is switching Router off.
	Scope string `json:"scope,omitempty"`
}

// CommitManager owns a configuration file and the rollback timer for it.
//
// Nothing here is about firewalls. A candidate is validated, installed
// atomically, loaded, and undone unless somebody confirms it over a fresh
// connection -- which is the right discipline for anything whose failure mode
// is "the machine stops answering", and there is more than one of those.
type CommitManager struct {
	name        string
	showChanges bool
	noValidator bool
	checkCmd    []string
	applyCmd    []string
	outside     bool
	verifyCmd   []string
	recoverCmd  []string
	removeCmd   []string
	confPath    string
	maxMode     os.FileMode
	stateDir    string
	logger      *log.Logger
	auditor     *Auditor

	mu sync.Mutex
	/* changing is held for the whole of a commit, a removal or an undo
	 * (1.92.6), so only one of them touches the file at a time. mu alone
	 * is released during the install -- it guards the record, and a
	 * reader of Pending must not wait on a reload -- and two commits
	 * arriving together both passed its "nothing pending" check. Always
	 * taken before mu, never while holding it. */
	changing sync.Mutex
	pending  *PendingCommit
	timer    *time.Timer
	// now and apply are replaced in tests.
	apply func(path string) error
	check func(path string) (string, error)
	// remove makes the machine match a file that is no longer there. Optional:
	// for most subjects taking the file away is the whole of it.
	remove func() error
	// prepare is CommitConfig.Prepare.
	prepare func(scope string) error
	/* settled is told when a change is confirmed or undone (1.96.0), with
	 * its scope: switching Router off is a firewall change, and undoing it
	 * has to switch Router back on. Set with OnSettled, after the
	 * manager is made -- which is also after Recover, so a change undone
	 * while the broker was down is not told here; see settleRouterMode. */
	settledMu sync.Mutex
	settled   func(scope string, confirmed bool)
}

// OnSettled installs the function told when a change is confirmed or undone.
func (m *CommitManager) OnSettled(fn func(scope string, confirmed bool)) {
	m.settledMu.Lock()
	m.settled = fn
	m.settledMu.Unlock()
}

func (m *CommitManager) tellSettled(scope string, confirmed bool) {
	m.settledMu.Lock()
	fn := m.settled
	m.settledMu.Unlock()
	if fn != nil {
		fn(scope, confirmed)
	}
}

// CommitConfig configures the manager.
type CommitConfig struct {
	// Name appears in the log and the audit trail: "pf", "unbound".
	Name string
	/* ShowChanges reports the lines a change adds and takes away with
	 * what became of it (1.199.6), for the Activity page. The firewall's
	 * only: a WireGuard or DHCP file can hold keys, which must not end up
	 * in a feed. */
	ShowChanges bool
	ConfPath    string
	StateDir    string
	Logger      *log.Logger
	Auditor     *Auditor

	// CheckCmd validates a candidate. The path to the candidate is appended,
	// so it is the last argument.
	CheckCmd []string
	// ApplyCmd loads what is now installed. Nothing is appended: pfctl wants
	// the path and unbound-control does not, so the caller writes exactly what
	// runs.
	ApplyCmd []string
	// NoValidator says this subject has no way to check a candidate before
	// installing it, and that this is the truth about the system rather than a
	// misconfiguration.
	//
	// pf has pfctl -nf and unbound has unbound-checkconf. An interface
	// configuration has neither: hostname.if(5) is arguments handed to
	// ifconfig(8) one line at a time, and the only way to find out whether it
	// works is to apply it. An empty CheckCmd is therefore refused by default,
	// because for the subjects that do have a validator, losing it silently
	// would remove the gate without anyone noticing. Saying so here is the
	// difference between "there is nothing to run" and "somebody forgot to
	// configure the checker".
	//
	// What stands in its place is everything the caller worked out before
	// reaching the verb, the liveness check after applying, and the rollback
	// timer -- which for this subject is not a second line of defence but the
	// first.
	NoValidator bool

	// VerifyCmd asks whether the thing that was reloaded is still working.
	//
	// A loader that exits 0 has not promised that the daemon survived reading
	// the file. unbound-control(8) returns as soon as the resolver accepts the
	// command; re-reading happens afterwards, and a configuration it cannot
	// init kills it with the reload already reported as a success. Without
	// this step the commit path arms its rollback timer against a daemon that
	// is no longer running, and RecoverCmd -- which exists for exactly that
	// case -- is never reached because nothing failed.
	//
	// Empty means there is nothing to ask. pf loads its own file and has no
	// process to outlive it, so the firewall leaves this unset and behaves as
	// it always has.
	VerifyCmd []string

	/* MaxMode caps the permissions of the installed file.
	 *
	 * Zero means no cap, which is the right default: installing a ruleset
	 * should not change who may read a file somebody else set up. Set it
	 * where the file contains a secret -- a WireGuard configuration holds
	 * a private key, and inheriting a world-readable mode there
	 * perpetuates a mistake rather than respecting a choice. wg-quick
	 * itself warns about that and carries on regardless.
	 */
	MaxMode os.FileMode

	// RecoverCmd runs when ApplyCmd fails, or when VerifyCmd says the daemon
	// did not survive it.
	//
	// Loading a configuration and asking the daemon to re-read it are the same
	// step for pf, and two different things for anything with a running
	// process: a configuration that stops the daemon starting also stops it
	// being told to go back, so the rollback restores the file and leaves
	// nothing running. This is the way out of that.
	RecoverCmd []string

	// RemoveCmd makes the machine match a file that has been taken away.
	//
	// Empty for most subjects, where removing the file is the whole of it.
	// An interface is not one of them: netstart(8) configures and has no way
	// to take one down, and a wg interface the kernel has created stays up
	// with its keys and peers in memory until it is destroyed. Deleting the
	// file alone would leave a tunnel running that nothing on disk describes.
	RemoveCmd []string

	/* Prepare is told the change's Scope before it is applied or undone
	 * (1.92.6). The interfaces use it to choose the interface their apply
	 * command bounces; for the others the file is the whole of it and
	 * this is nil. An error stops the apply or the undo. */
	Prepare func(scope string) error

	/* Outside runs ApplyCmd and RecoverCmd through systemd-run once the
	 * broker is confined (1.104.0, decision 56; see outside.go): for the
	 * subjects whose tools leave something running -- ifup's DHCP client,
	 * wg-quick's hooks and wireguard-go -- which would otherwise stay
	 * confined with the broker for as long as they run. */
	Outside bool

	/* OnSettled is told when a change is confirmed or undone (1.96.0);
	 * see CommitManager.settled. Given here rather than later so that a
	 * change Recover undoes at start -- and a resumed window that runs out
	 * while the subject is still starting (review, 1.96.0) -- is told too. */
	OnSettled func(scope string, confirmed bool)
}

// MaxRollbacks is how many previous rulesets are kept.
const MaxRollbacks = 20

func NewCommitManager(cfg CommitConfig) (*CommitManager, error) {
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return nil, err
	}
	if cfg.Name == "" {
		cfg.Name = "commit"
	}

	m := &CommitManager{
		name:        cfg.Name,
		showChanges: cfg.ShowChanges,
		noValidator: cfg.NoValidator,
		checkCmd:    cfg.CheckCmd,
		applyCmd:    cfg.ApplyCmd,
		outside:     cfg.Outside,
		verifyCmd:   cfg.VerifyCmd,
		recoverCmd:  cfg.RecoverCmd,
		removeCmd:   cfg.RemoveCmd,
		confPath:    cfg.ConfPath,
		maxMode:     cfg.MaxMode,
		stateDir:    cfg.StateDir,
		logger:      cfg.Logger,
		auditor:     cfg.Auditor,
		prepare:     cfg.Prepare,
	}
	m.check = m.runCheck
	m.apply = m.runApply
	m.settled = cfg.OnSettled
	m.sweep()
	/* Settle whatever a previous broker left awaiting confirmation
	 * (1.92.6). Recover existed from the start and nothing called it, so
	 * a change made just before a restart or a reboot -- the case
	 * commit-confirm is for, since a change that cuts a machine off is
	 * often followed by somebody power-cycling it -- stayed installed for
	 * good, unconfirmed, and its pending.json with it.
	 *
	 * Here rather than in each subject, so no subject can be built
	 * without it, and so it runs before the subject's own start-up
	 * reconcile renders anything from a model: every Register* builds its
	 * manager first. */
	m.Recover()
	if onNewManager != nil {
		onNewManager(m)
	}
	return m, nil
}

// sweep removes candidate rulesets left beside the live one.
//
// A candidate exists for the few milliseconds between being written and being
// renamed into place, and is removed on every path through this file. But a
// process that dies at a syscall -- which is what a pledge violation does --
// runs no deferred cleanup, so one can survive. Nothing is in flight at
// startup, so anything found here is debris.
func (m *CommitManager) sweep() {
	found, err := filepath.Glob(filepath.Join(filepath.Dir(m.confPath), ".panel-candidate-*.conf"))
	if err != nil || len(found) == 0 {
		return
	}
	for _, f := range found {
		if err := os.Remove(f); err != nil {
			m.logger.Printf("%s: could not remove the stale candidate %s: %v", m.name, f, err)
		}
	}
	m.logger.Printf("%s: removed %d candidate file(s) left by an earlier crash", m.name, len(found))
}

func (m *CommitManager) pendingPath() string { return filepath.Join(m.stateDir, "pending.json") }

// ModelPath is where the structured ruleset lives once a commit rendered from
// it has been confirmed.
func (m *CommitManager) ModelPath() string { return filepath.Join(m.stateDir, "model.json") }

// ModelPathFor is the path of a named model file; see CommitOpts.ModelFile.
func (m *CommitManager) ModelPathFor(file string) string {
	if file == "" || file != filepath.Base(file) || strings.HasPrefix(file, ".") {
		return m.ModelPath()
	}
	return filepath.Join(m.stateDir, file)
}

// Model returns the ruleset the installed file was rendered from, or nil if
// the panel did not write it.
func (m *CommitManager) Model() json.RawMessage {
	body, err := os.ReadFile(m.ModelPath())
	if err != nil || !json.Valid(body) {
		return nil
	}
	return json.RawMessage(body)
}

// Check validates a candidate ruleset without loading it.
func (m *CommitManager) Check(body string) (string, error) {
	tmp, err := m.writeTemp(body)
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	return m.check(tmp)
}

// CommitOpts describes a commit.
type CommitOpts struct {
	Window time.Duration
	Actor  string
	Note   string
	// Model, when given, is written out if and only if the commit is
	// confirmed -- or immediately, when NoConfirm is set.
	Model json.RawMessage

	/* NoConfirm installs without arming a rollback.
	 *
	 * The confirm window exists because installing a configuration can
	 * take away the connection you are installing it over. Some changes
	 * cannot do that -- a VPN peer rename writes a COMMENT, since
	 * WireGuard has no name field -- and handing somebody a countdown and
	 * a "roll back now" button for a label is the panel crying wolf.
	 *
	 * An explicit flag, not `Window: 0`. Zero already means "use the
	 * default" three lines into CommitWith, so smuggling the intent
	 * through it silently produced a full sixty-second window -- which is
	 * exactly what shipped at 1.44.2 and what the user saw.
	 *
	 * The CALLER does not decide this on its own say-so: the only path
	 * that sets it compares the installed and proposed bodies with
	 * comments stripped and refuses unless what remains is identical.
	 */
	NoConfirm bool

	// Scope is stored with the change and handed to CommitConfig.Prepare
	// before it is applied and before it is undone. See PendingCommit.Scope.
	Scope string

	/* Precondition is asked once nothing else can change the file -- the
	 * manager's own lock is held -- and an error stops the commit before
	 * anything is touched (review, 1.96.0). The base firewall's reconcile
	 * decides what to install from Router's state; decided before a
	 * Router switch was undone and installed after, it put the base
	 * firewall back over the router's restored one. */
	Precondition func() error

	/* ModelFile names the file in the state directory the model is kept
	 * in (1.96.0); empty is model.json. The firewall of a device that is
	 * not a router keeps the person's own rules in host.json, so the
	 * router's rules in model.json are there as they were when Router is
	 * switched on again. A plain name, never a path. */
	ModelFile string
}

// Commit loads a ruleset and arms the rollback timer.
func (m *CommitManager) Commit(body string, window time.Duration, actor, note string) (*PendingInfo, error) {
	return m.CommitWith(body, CommitOpts{Window: window, Actor: actor, Note: note})
}

// CommitWith is Commit with everything it can be told.
func (m *CommitManager) CommitWith(body string, o CommitOpts) (*PendingInfo, error) {
	m.changing.Lock()
	defer m.changing.Unlock()
	if o.Precondition != nil {
		if err := o.Precondition(); err != nil {
			return nil, err
		}
	}
	window, actor, note := o.Window, o.Actor, o.Note
	m.mu.Lock()
	if m.pending != nil {
		p := m.pending
		m.mu.Unlock()
		return nil, fmt.Errorf("a commit from %s is still awaiting confirmation until %s",
			p.Actor, p.Deadline.Format(time.RFC3339))
	}
	m.mu.Unlock()

	if window <= 0 {
		window = 60 * time.Second
	}

	// Validate before touching anything.
	tmp, err := m.writeTemp(body)
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp)
	if out, err := m.check(tmp); err != nil {
		return nil, fmt.Errorf("the ruleset was refused: %s", out)
	}

	// Keep what is loaded now, so there is something to go back to.
	snapshot, absent, err := m.snapshot()
	if err != nil {
		return nil, err
	}
	var changes []string
	if m.showChanges {
		old, _ := os.ReadFile(snapshot)
		changes = lineChanges(string(old), body)
	}

	if err := os.Rename(tmp, m.confPath); err != nil {
		return nil, fmt.Errorf("installing the ruleset: %w", err)
	}
	// rename(2) is atomic but not durable: without this the file's contents can
	// be on disk and the name still point at the old one after a power cut.
	if err := syncDir(filepath.Dir(m.confPath)); err != nil {
		m.logger.Printf("%s: the new file is installed but the directory was not synced: %v",
			m.name, err)
	}
	if err := m.prepareFor(o.Scope); err != nil {
		m.restore(snapshot, absent)
		return nil, fmt.Errorf("the change could not be prepared and the previous file was restored: %w", err)
	}
	if err := m.apply(m.confPath); err != nil {
		// Loading failed even though the check passed. Put back what was
		// there rather than leaving the machine on a ruleset nobody chose.
		m.restore(snapshot, absent)
		return nil, fmt.Errorf("loading the ruleset failed and the previous one was restored: %w", err)
	}

	token, err := secret.Token(16)
	if err != nil {
		return nil, err
	}
	/* Installed and done: no pending entry, no timer, no token.
	 *
	 * The model is written now rather than on confirmation, because
	 * nothing is going to confirm. Written AFTER the file loaded
	 * successfully, so a model that disagrees with the running
	 * configuration cannot be left behind by a failed load.
	 */
	if o.NoConfirm {
		if len(o.Model) > 0 {
			if err := m.writeModel(o.ModelFile, o.Model); err != nil {
				return nil, fmt.Errorf("the change is live but the model was not saved: %w", err)
			}
		}
		m.logger.Printf("%s: loaded for %s; no confirmation needed (%s)", m.name, actor, note)
		settled.add(Settlement{Subject: m.name, Scope: o.Scope, Outcome: "applied", Actor: actor, Note: note, Changes: changes})
		return &PendingInfo{}, nil
	}

	p := &PendingCommit{
		Token:          token,
		Snapshot:       snapshot,
		SnapshotAbsent: absent,
		Deadline:       time.Now().Add(window),
		CommittedAt:    time.Now(),
		Actor:          actor,
		Note:           note,
		Changes:        changes,
		Model:          o.Model,
		Scope:          o.Scope,
		ModelFile:      o.ModelFile,
	}

	m.mu.Lock()
	m.pending = p
	m.persist()
	m.timer = time.AfterFunc(window, func() { m.expire(token) })
	m.mu.Unlock()

	m.logger.Printf("%s: loaded for %s, awaiting confirmation until %s",
		m.name, actor, p.Deadline.Format(time.RFC3339))
	return m.info(p), nil
}

// Confirm cancels the rollback.
func (m *CommitManager) Confirm(token string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.pending == nil {
		return fmt.Errorf("no commit is awaiting confirmation")
	}
	if !secret.EqualConst(m.pending.Token, token) {
		return fmt.Errorf("that is not the token for the commit awaiting confirmation")
	}
	// Written now rather than at commit: until this point the ruleset was
	// provisional, and a model describing something that got rolled back
	// would be a lie on disk.
	if len(m.pending.Model) > 0 {
		if err := m.writeModel(m.pending.ModelFile, m.pending.Model); err != nil {
			m.logger.Printf("%s: confirmed, but the model could not be stored: %v", m.name, err)
		}
	}
	scope := m.pending.Scope
	kept := Settlement{Subject: m.name, Scope: scope, Outcome: "kept", Actor: m.pending.Actor, Note: m.pending.Note, Changes: m.pending.Changes}
	m.clearLocked()
	m.logger.Printf("%s: confirmed; the rollback timer is cancelled", m.name)
	settled.add(kept)
	// Told outside the lock: what it does may read this manager.
	m.mu.Unlock()
	m.tellSettled(scope, true)
	m.mu.Lock()
	return nil
}

// Rollback restores the previous ruleset immediately.
func (m *CommitManager) Rollback(reason string) error {
	m.mu.Lock()
	p := m.pending
	if p == nil {
		m.mu.Unlock()
		return fmt.Errorf("no commit is awaiting confirmation")
	}
	m.clearLocked()
	m.mu.Unlock()

	return m.restoreAndAudit(p, reason)
}

// pendingModel is the model of the change awaiting confirmation, if there is
// one and it carried a model. What the machine is running during the window.
func (m *CommitManager) pendingModel() json.RawMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil {
		return nil
	}
	return m.pending.Model
}

// Pending reports the commit awaiting confirmation, if any.
func (m *CommitManager) Pending() *PendingInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil {
		return nil
	}
	return m.info(m.pending)
}

// Recover is called at startup. A pending commit whose window has already
// passed is rolled back at once: the broker was not running to do it at the
// time, which is exactly the situation the timer exists for.
func (m *CommitManager) Recover() {
	body, err := os.ReadFile(m.pendingPath())
	if err != nil {
		return
	}
	var p PendingCommit
	if err := json.Unmarshal(body, &p); err != nil {
		m.logger.Printf("%s: unreadable pending commit, removing it: %v", m.name, err)
		os.Remove(m.pendingPath())
		return
	}

	remaining := time.Until(p.Deadline)
	if remaining <= 0 {
		m.logger.Printf("%s: a commit from %s was never confirmed; rolling back", m.name, p.Actor)
		m.mu.Lock()
		m.pending = &p
		m.clearLocked()
		m.mu.Unlock()
		m.restoreAndAudit(&p, "not confirmed before the broker restarted")
		return
	}

	m.mu.Lock()
	m.pending = &p
	m.timer = time.AfterFunc(remaining, func() { m.expire(p.Token) })
	m.mu.Unlock()
	m.logger.Printf("%s: resumed waiting on a commit from %s, %s remaining",
		m.name, p.Actor, remaining.Round(time.Second))
}

func (m *CommitManager) expire(token string) {
	m.mu.Lock()
	p := m.pending
	if p == nil || p.Token != token {
		m.mu.Unlock()
		return
	}
	m.clearLocked()
	m.mu.Unlock()

	m.logger.Printf("%s: no confirmation arrived; restoring the previous file", m.name)
	m.restoreAndAudit(p, "not confirmed within the window")
}

// tool is a command as it is run: through systemd-run if Outside says so.
func (m *CommitManager) tool(argv []string) []string {
	if m.outside {
		return outside(argv)
	}
	return argv
}

// prepareFor tells the subject which change is about to be applied or undone.
func (m *CommitManager) prepareFor(scope string) error {
	if m.prepare == nil {
		return nil
	}
	return m.prepare(scope)
}

func (m *CommitManager) restoreAndAudit(p *PendingCommit, reason string) error {
	m.changing.Lock()
	defer m.changing.Unlock()
	var err error
	if perr := m.prepareFor(p.Scope); perr != nil {
		err = fmt.Errorf("could not prepare the undo: %w", perr)
	} else {
		err = m.restore(p.Snapshot, p.SnapshotAbsent)
	}
	rec := AuditRecord{
		Module: m.name, Verb: m.name + ".rollback", Actor: p.Actor,
		Result: "ok", Detail: reason,
	}
	if err != nil {
		rec.Result, rec.Detail = "error", reason+": "+err.Error()
	}
	if m.auditor != nil {
		m.auditor.Write(rec)
	}
	settled.add(Settlement{Subject: m.name, Scope: p.Scope, Outcome: "undone", Reason: reason,
		Actor: p.Actor, Note: p.Note, Changes: p.Changes, Failed: err != nil})
	m.tellSettled(p.Scope, false)
	return err
}

func (m *CommitManager) restore(snapshot string, absent bool) error {
	if absent {
		return m.removeFile()
	}
	body, err := os.ReadFile(snapshot)
	if err != nil {
		return fmt.Errorf("reading the snapshot: %w", err)
	}
	tmp, err := m.writeTemp(string(body))
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, m.confPath); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := syncDir(filepath.Dir(m.confPath)); err != nil {
		m.logger.Printf("%s: restored, but the directory was not synced: %v", m.name, err)
	}
	return m.apply(m.confPath)
}

// removeFile takes the file away and makes the machine match.
//
// Removing is not applying: there is no file to hand to netstart(8), and
// netstart has no way to take an interface down anyway. What has to happen
// afterwards is subject-specific, so it is a hook -- for a tunnel it is
// "ifconfig wgN destroy", and for a manager that sets none, taking the file
// away is the whole of it.
func (m *CommitManager) removeFile() error {
	if err := os.Remove(m.confPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("removing %s: %w", m.confPath, err)
	}
	if err := syncDir(filepath.Dir(m.confPath)); err != nil {
		m.logger.Printf("%s: removed, but the directory was not synced: %v", m.name, err)
	}
	if m.remove != nil {
		return m.remove()
	}
	if len(m.removeCmd) == 0 {
		return nil
	}
	if out, err := runTool(ctxBackground(), m.removeCmd[0], m.removeCmd[1:]...); err != nil {
		return fmt.Errorf("%s: %s", strings.Join(m.removeCmd, " "), strings.TrimSpace(out))
	}
	return nil
}

// Remove installs "no file" as provisionally as any other change: the file
// goes, the subject-specific teardown runs, and unless somebody confirms over
// a fresh connection the file comes back.
//
// The snapshot is what makes it undoable, and for a tunnel that snapshot holds
// the private key. It is in the state directory at 0600 for the length of the
// window and is pruned with the rest; after a confirmation nothing anywhere
// has a copy, which is the one deletion here that cannot be undone by typing
// something in again.
func (m *CommitManager) Remove(o CommitOpts) (*PendingInfo, error) {
	m.changing.Lock()
	defer m.changing.Unlock()
	m.mu.Lock()
	if m.pending != nil {
		p := m.pending
		m.mu.Unlock()
		return nil, fmt.Errorf("a commit from %s is still awaiting confirmation until %s",
			p.Actor, p.Deadline.Format(time.RFC3339))
	}
	m.mu.Unlock()

	if _, err := os.Stat(m.confPath); err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("there is no %s to remove", filepath.Base(m.confPath))
		}
		return nil, err
	}

	window := o.Window
	if window <= 0 {
		window = 60 * time.Second
	}

	snapshot, absent, err := m.snapshot()
	if err != nil {
		return nil, err
	}
	if absent {
		// Stat said it was there and the read said it was not.
		return nil, fmt.Errorf("%s went away while it was being removed", filepath.Base(m.confPath))
	}

	if err := m.removeFile(); err != nil {
		// Put it back rather than leave the machine half-way.
		if rerr := m.restore(snapshot, false); rerr != nil {
			return nil, fmt.Errorf("removing failed (%v) and restoring failed too: %w", err, rerr)
		}
		return nil, fmt.Errorf("removing failed and the previous configuration was restored: %w", err)
	}

	token, err := secret.Token(16)
	if err != nil {
		return nil, err
	}
	p := &PendingCommit{
		Token:       token,
		Snapshot:    snapshot,
		Removing:    true,
		Deadline:    time.Now().Add(window),
		CommittedAt: time.Now(),
		Actor:       o.Actor,
		Note:        o.Note,
	}
	m.mu.Lock()
	m.pending = p
	m.persist()
	m.timer = time.AfterFunc(window, func() { m.expire(token) })
	m.mu.Unlock()

	m.logger.Printf("%s: removed for %s, awaiting confirmation until %s",
		m.name, o.Actor, p.Deadline.Format(time.RFC3339))
	return m.info(p), nil
}

/* Extend pushes the deadline out, for somebody who needs longer to check.
 *
 * The window is a guess at how long verifying takes, and the honest answer
 * is that it depends what is being verified. Sixty seconds is right for
 * "did the panel come back" and nowhere near enough for "are leases still
 * going out and did the VPN peers reconnect" -- so rather than pick a
 * larger number for everybody and leave a bad change live longer by
 * default, the person doing the checking can ask for more.
 *
 * THE CEILING IS ANCHORED TO THE COMMIT, not to now. A change that cannot
 * be confirmed is live for the whole window, and repeated extension would
 * make that unbounded -- which is the safety property this whole mechanism
 * exists for, given away by a convenience button. So the deadline can
 * never pass CommittedAt + MaxConfirmWindow, however many times it is
 * asked.
 *
 * Extending an expired commit is not possible: by then the rollback has
 * already happened and there is nothing pending. The caller is told that
 * rather than being given a new deadline for something that is gone.
 */
func (m *CommitManager) Extend(token string, by time.Duration) (*PendingInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.pending == nil {
		return nil, fmt.Errorf("no change is awaiting confirmation")
	}
	if !secret.EqualConst(m.pending.Token, token) {
		return nil, fmt.Errorf("that is not the token for the change awaiting confirmation")
	}
	if by <= 0 {
		by = DefaultConfirmWindow
	}

	ceiling := m.pending.CommittedAt.Add(MaxConfirmWindow)
	want := time.Now().Add(by)
	if want.After(ceiling) {
		want = ceiling
	}
	if !want.After(m.pending.Deadline) {
		/* Already at the ceiling. Reported rather than silently doing
		 * nothing and returning a deadline that did not move -- a button
		 * that appears to work and does not is worse than one that says
		 * why it cannot. */
		return m.info(m.pending), fmt.Errorf(
			"this change cannot be held longer than %s in total, and already is",
			MaxConfirmWindow)
	}

	m.pending.Deadline = want
	m.persist()
	if m.timer != nil {
		m.timer.Stop()
	}
	tok := m.pending.Token
	m.timer = time.AfterFunc(time.Until(want), func() { m.expire(tok) })

	m.logger.Printf("%s: confirmation extended to %s",
		m.name, want.Format(time.RFC3339))
	return m.info(m.pending), nil
}

// clearLocked drops the pending state. The caller holds the lock.
func (m *CommitManager) clearLocked() {
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	m.pending = nil
	os.Remove(m.pendingPath())
}

// writeModel replaces the stored ruleset atomically and durably.
//
// The model is what an editor loads to show somebody their current rules, so
// one left truncated by a power cut is a panel that cannot show what it is
// enforcing. (An earlier comment here said this was "what managed is decided
// by" -- there is no unmanaged state on an appliance; see the note in
// internal/broker/server/firewall_verbs.go.)
func (m *CommitManager) writeModel(file string, body json.RawMessage) error {
	return installFile(m.ModelPathFor(file), body, 0o600)
}

func (m *CommitManager) persist() {
	body, err := json.Marshal(m.pending)
	if err != nil {
		return
	}
	// The record a restart reads to find a commit still awaiting confirmation.
	// Lost to a power cut, the rollback timer is gone and the change stands
	// without anybody having confirmed it.
	if err := installFile(m.pendingPath(), body, 0o600); err != nil {
		m.logger.Printf("%s: could not record the pending commit: %v", m.name, err)
	}
}

func (m *CommitManager) info(p *PendingCommit) *PendingInfo {
	return &PendingInfo{
		Token:     p.Token,
		Deadline:  p.Deadline,
		Remaining: int(time.Until(p.Deadline).Seconds()),
		Actor:     p.Actor,
		Removing:  p.Removing,
		Scope:     p.Scope,
	}
}

// snapshot copies what is currently installed and prunes old copies.
//
// It reports whether there was anything to copy. A file that does not exist is
// a state like any other and has to be restorable as itself; standing in a
// comment for it means the undo leaves a file behind that nobody asked for.
func (m *CommitManager) snapshot() (string, bool, error) {
	absent := false
	body, err := os.ReadFile(m.confPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return "", false, err
		}
		absent, body = true, nil
	}
	name := filepath.Join(m.stateDir,
		fmt.Sprintf("rollback-%s.conf", time.Now().UTC().Format("20060102T150405Z")))
	// Synced before the caller is told it exists: this is what a rollback
	// restores from, so an empty one means a change that cannot be undone.
	if err := writeFileSync(name, body, 0o600); err != nil {
		return "", false, err
	}
	if err := syncDir(m.stateDir); err != nil {
		return "", false, err
	}
	m.prune()
	return name, absent, nil
}

func (m *CommitManager) prune() {
	entries, err := filepath.Glob(filepath.Join(m.stateDir, "rollback-*.conf"))
	if err != nil || len(entries) <= MaxRollbacks {
		return
	}
	sort.Strings(entries)
	for _, old := range entries[:len(entries)-MaxRollbacks] {
		os.Remove(old)
	}
}

// writeTemp puts the candidate beside the file it will replace.
//
// Not in the state directory: rename(2) cannot cross a filesystem, and /var is
// commonly a separate one from /etc. An atomic install has to start on the
// same filesystem it finishes on.
func (m *CommitManager) writeTemp(body string) (string, error) {
	// Match the mode of the file being replaced, so installing a ruleset does
	// not quietly change who can read it.
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(m.confPath); err == nil {
		mode = fi.Mode().Perm()
	}

	/* Unless the manager caps it.
	 *
	 * Inheriting the existing mode is right for a ruleset: the panel
	 * should not decide who may read a file somebody else set up. It is
	 * wrong for a file containing a private key, where inheriting 0644
	 * perpetuates a mistake rather than respecting a choice -- and a
	 * WireGuard configuration is exactly that. wg-quick itself warns about
	 * a world-readable config and carries on regardless.
	 *
	 * So the cap is per-manager and opt-in, rather than tightening the
	 * default for everything: the firewall and dnsmasq cases were
	 * considered and are correct as they are.
	 */
	if m.maxMode != 0 {
		mode &= m.maxMode
	}

	suffix, err := secret.Token(8)
	if err != nil {
		return "", err
	}
	name := filepath.Join(filepath.Dir(m.confPath), ".panel-candidate-"+suffix+".conf")

	// The mode is set as the file is created, never afterwards. fchmod(2)
	// needs the "fattr" promise, which the broker does not have and should not
	// gain for this: a process that can change file modes anywhere is a
	// broader thing than one that cannot.
	old := syscallUmask(0)
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	syscallUmask(old)
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(body); err != nil {
		f.Close()
		os.Remove(name)
		return "", err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(name)
		return "", err
	}
	return name, f.Close()
}

func (m *CommitManager) runCheck(path string) (string, error) {
	if len(m.checkCmd) == 0 {
		if m.noValidator {
			// Nothing to run, and that is the truth about this subject rather
			// than a mistake. See CommitConfig.NoValidator.
			return "", nil
		}
		return "", fmt.Errorf("%s: nothing configured to validate a candidate", m.name)
	}
	args := append(append([]string{}, m.checkCmd[1:]...), path)
	return runTool(ctxBackground(), m.checkCmd[0], args...)
}

func (m *CommitManager) runApply(path string) error {
	if len(m.applyCmd) == 0 {
		return fmt.Errorf("%s: nothing configured to load the new file", m.name)
	}
	argv := m.tool(m.applyCmd)
	_, err := runTool(ctxBackground(), argv[0], argv[1:]...)
	if err == nil {
		// Accepting the command is not the same as surviving it.
		err = m.verify()
	}
	if err == nil || len(m.recoverCmd) == 0 {
		return err
	}
	// The daemon could not be told to re-read the file, or read it and died.
	// Either way nothing is running now, which is also the state a rollback
	// would be left trying to reload.
	m.logger.Printf("%s: reload failed (%v); trying %s", m.name, err, strings.Join(m.recoverCmd, " "))
	rec := m.tool(m.recoverCmd)
	if _, second := runTool(ctxBackground(), rec[0], rec[1:]...); second != nil {
		return fmt.Errorf("%v, and recovery failed too: %v", err, second)
	}
	// A recovery command that exits 0 having started nothing is the same trap
	// as a reload that exits 0 having killed something. Ask again.
	if again := m.verify(); again != nil {
		return fmt.Errorf("%v, and it was still not answering after %s: %v",
			err, strings.Join(m.recoverCmd, " "), again)
	}
	m.logger.Printf("%s: recovered by %s", m.name, strings.Join(m.recoverCmd, " "))
	return nil
}

// verifyAttempts and verifyPause bound how long a daemon is given to start
// answering. A restart is not instant, and asking once immediately after one is
// a race that would report a healthy resolver as dead.
//
// verifySettle is how long it then has to keep answering. Asking once is not
// enough: unbound takes the reload, answers perfectly well, and dies a second
// or two later while re-initialising. On 31 July it accepted a reload at
// 11:15:22 and did not fail until 11:15:24, so a single check taken at 11:15:22
// saw a healthy resolver and the commit was recorded against a daemon that was
// already doomed. Liveness is a state that has to hold, not an instant.
const (
	verifyAttempts = 8
	verifyPause    = 250 * time.Millisecond
	verifySettle   = 3 * time.Second
)

// verify asks whether the daemon is answering, and then whether it still is.
// No command configured means there is nothing to ask, which is not the same as
// a failure.
func (m *CommitManager) verify() error {
	if len(m.verifyCmd) == 0 {
		return nil
	}
	ask := func() error {
		_, err := runTool(ctxBackground(), m.verifyCmd[0], m.verifyCmd[1:]...)
		return err
	}

	// Up first. A daemon that has just been restarted may not be listening yet.
	var err error
	for i := 0; i < verifyAttempts; i++ {
		if i > 0 {
			time.Sleep(verifyPause)
		}
		if err = ask(); err == nil {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("%s did not answer after the reload: %w", m.name, err)
	}

	// And still up. Anything that fails inside the settling window is a daemon
	// that took the file and then could not live with it.
	deadline := time.Now().Add(verifySettle)
	for time.Now().Before(deadline) {
		time.Sleep(verifyPause)
		if err = ask(); err != nil {
			return fmt.Errorf("%s answered and then stopped: %w", m.name, err)
		}
	}
	return nil
}
