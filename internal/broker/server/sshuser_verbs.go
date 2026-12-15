package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"panel/internal/broker/proto"
)

/* SSH access for panel administrators (1.93.0). The operator's request,
 * and the choices made with them:
 *
 *   - An account with the admin role gets a Linux account of the same name
 *     that can log in over SSH -- with a KEY ONLY. A password over SSH would
 *     skip the panel's two-factor sign-in and could be guessed at by anyone
 *     who reaches port 22.
 *   - sudo asks for the PANEL password: the panel sets the Linux one from it
 *     when it sees it (creation, a change, sign-in). One password for one
 *     person.
 *   - Demoted, disabled or deleted: the Linux account is EXPIRED, which
 *     stops keys as well as passwords, and dropped from sudo. The home
 *     directory is kept.
 *   - An account that already exists (the operator made `robin` by hand)
 *     is TAKEN OVER only when somebody says so on the page -- never
 *     silently.
 *
 * What the panel may touch is written down: managed.json names the Linux
 * accounts it created or was told to take over, and nothing else is ever
 * changed. An account below UID 1000 is a system account and is never
 * created, taken over or changed, whatever its name.
 *
 * KEYS ARE NOT WRITTEN INTO THE HOME DIRECTORY. The home is the user's, and
 * a root process writing into a directory somebody else controls follows
 * whatever symlink they left there -- ~/.ssh pointing at /root/.ssh, say.
 * They live in KeysDir (/etc/ssh/panel_keys/<name>), root's, and an sshd
 * drop-in adds that as a second place to look. The same drop-in makes the
 * panel-ssh group key-only.
 */

// SSHAccountsConfig configures the verbs. Paths default to the system's.
type SSHAccountsConfig struct {
	StateDir string // managed.json: /var/db/panel/ssh
	KeysDir  string // /etc/ssh/panel_keys
	DropIn   string // /etc/ssh/sshd_config.d/10-panel-accounts.conf
	Group    string // panel-ssh: key-only, and how the drop-in finds them
	SudoGrp  string // sudo

	PasswdPath, GroupPath, ShadowPath string

	Useradd, Usermod, Groupadd, Gpasswd, Chpasswd string
	Sshd, SudoBin, Loginctl                       string
	// LoginDefs gives UID_MIN and UID_MAX: which accounts are people's.
	LoginDefs string
	// Reload asks sshd to re-read its configuration; each is tried in turn.
	Reload [][]string

	Logger *log.Logger
	// Now is replaced in tests (account expiry is in days since 1970).
	Now func() time.Time
}

func (c *SSHAccountsConfig) defaults() {
	def := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
	}
	def(&c.StateDir, "/var/db/panel/ssh")
	def(&c.KeysDir, "/etc/ssh/panel_keys")
	def(&c.DropIn, "/etc/ssh/sshd_config.d/10-panel-accounts.conf")
	def(&c.Group, "panel-ssh")
	def(&c.SudoGrp, "sudo")
	def(&c.PasswdPath, "/etc/passwd")
	def(&c.GroupPath, "/etc/group")
	def(&c.ShadowPath, "/etc/shadow")
	def(&c.Useradd, "useradd")
	def(&c.Usermod, "usermod")
	def(&c.Groupadd, "groupadd")
	def(&c.Gpasswd, "gpasswd")
	def(&c.Chpasswd, "chpasswd")
	def(&c.Sshd, "/usr/sbin/sshd")
	def(&c.SudoBin, "/usr/bin/sudo")
	def(&c.Loginctl, "loginctl")
	def(&c.LoginDefs, "/etc/login.defs")
	if c.Reload == nil {
		c.Reload = [][]string{{"systemctl", "reload", "ssh"}, {"systemctl", "reload", "sshd"}}
	}
	if c.Logger == nil {
		c.Logger = log.Default()
	}
	if c.Now == nil {
		c.Now = time.Now
	}
}

// The same rule as the panel's own usernames, which Debian's useradd accepts.
var linuxNameRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{1,31}$`)

type managedEntry struct {
	/* UID pins the entry to one account, not a name: an account deleted
	 * outside the panel and made again under the same name -- by a package,
	 * by somebody else -- is a different account, and inherits none of the
	 * panel's keys, sudo or password (review, 1.93.0). */
	UID      int       `json:"uid"`
	Since    time.Time `json:"since"`
	Adopted  bool      `json:"adopted,omitempty"` // existed before; taken over on request
	PWSynced bool      `json:"pw_synced"`
}

type managedFile struct {
	Version  int                     `json:"version"`
	Accounts map[string]managedEntry `json:"accounts"`
}

type sshAccounts struct {
	cfg SSHAccountsConfig
	mu  sync.Mutex
}

// dropInBody is the sshd drop-in, written only when it differs.
func (a *sshAccounts) dropInBody() string {
	return "# Written by the panel. Rewritten when it differs; do not edit.\n" +
		"#\n" +
		"# Panel administrators' public keys are kept in " + a.cfg.KeysDir + ",\n" +
		"# owned by root, so the panel never writes into a home directory. And\n" +
		"# members of " + a.cfg.Group + " log in with a key only: a password over SSH\n" +
		"# would skip the panel's two-factor sign-in.\n" +
		"#\n" +
		"# Everything is inside the Match, so nobody else's login changes: a\n" +
		"# global AuthorizedKeysFile here would replace the machine's own for\n" +
		"# every user (the first value sshd reads wins).\n" +
		"Match Group " + a.cfg.Group + "\n" +
		"\tAuthorizedKeysFile .ssh/authorized_keys .ssh/authorized_keys2 " +
		filepath.Join(a.cfg.KeysDir, "%u") + "\n" +
		"\tPasswordAuthentication no\n" +
		"\tKbdInteractiveAuthentication no\n" +
		"# Back to the global section, whatever is read after this file.\n" +
		"Match all\n"
}

/* --- reading the system ------------------------------------------------ */

type linuxAccount struct {
	Name   string
	UID    int
	Home   string
	Shell  string
	Groups map[string]bool
	// From shadow.
	PasswordSet bool
	Expired     bool
}

func readColonFile(path string) ([][]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out [][]string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, strings.Split(line, ":"))
	}
	return out, sc.Err()
}

func (a *sshAccounts) lookup(name string) (*linuxAccount, error) {
	pw, err := readColonFile(a.cfg.PasswdPath)
	if err != nil {
		return nil, err
	}
	var acct *linuxAccount
	for _, f := range pw {
		if len(f) >= 7 && f[0] == name {
			uid, _ := strconv.Atoi(f[2])
			acct = &linuxAccount{Name: name, UID: uid, Home: f[5], Shell: f[6], Groups: map[string]bool{}}
		}
	}
	if acct == nil {
		return nil, nil
	}
	if grp, err := readColonFile(a.cfg.GroupPath); err == nil {
		for _, f := range grp {
			if len(f) >= 4 {
				for _, m := range strings.Split(f[3], ",") {
					if m == name {
						acct.Groups[f[0]] = true
					}
				}
			}
		}
	}
	if sh, err := readColonFile(a.cfg.ShadowPath); err == nil {
		today := int(a.cfg.Now().Unix() / 86400)
		for _, f := range sh {
			if len(f) >= 8 && f[0] == name {
				h := f[1]
				acct.PasswordSet = h != "" && !strings.HasPrefix(h, "!") && !strings.HasPrefix(h, "*")
				if f[7] != "" {
					if d, err := strconv.Atoi(f[7]); err == nil && d <= today {
						acct.Expired = true
					}
				}
			}
		}
	}
	return acct, nil
}

/* uidRange is UID_MIN..UID_MAX from login.defs: the accounts that are
 * people's. Below is the system; above are nobody (65534) and Debian's
 * reserved ranges, which daemons run as. Only accounts inside it are ever
 * created, taken over or changed (review, 1.93.0: "UID >= 1000" let
 * nobody through). */
func (a *sshAccounts) uidRange() (int, int) {
	lo, hi := 1000, 60000
	b, err := os.ReadFile(a.cfg.LoginDefs)
	if err != nil {
		return lo, hi
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 {
			if v, err := strconv.Atoi(f[1]); err == nil {
				switch f[0] {
				case "UID_MIN":
					lo = v
				case "UID_MAX":
					hi = v
				}
			}
		}
	}
	return lo, hi
}

// regular says whether an account is a person's: inside the UID range, and
// with a shell somebody can log in to.
func (a *sshAccounts) regular(acct *linuxAccount) bool {
	lo, hi := a.uidRange()
	if acct.UID < lo || acct.UID > hi {
		return false
	}
	sh := filepath.Base(acct.Shell)
	return sh != "nologin" && sh != "false" && acct.Shell != ""
}

/* owned is an account the panel manages, still the one it recorded:
 * same UID, still a person's. Anything else is refused, whatever
 * managed.json says. */
func (a *sshAccounts) owned(m managedFile, name string) (*linuxAccount, managedEntry, string) {
	entry, ok := m.Accounts[name]
	if !ok {
		return nil, entry, "the panel does not manage a Linux account named " + name
	}
	acct, err := a.lookup(name)
	if err != nil {
		return nil, entry, err.Error()
	}
	if acct == nil {
		return nil, entry, "there is no Linux account named " + name + " any more"
	}
	if acct.UID != entry.UID || !a.regular(acct) {
		return nil, entry, "the Linux account named " + name + " is not the one the panel made or took over"
	}
	return acct, entry, ""
}

func (a *sshAccounts) groupExists(name string) bool {
	grp, err := readColonFile(a.cfg.GroupPath)
	if err != nil {
		return false
	}
	for _, f := range grp {
		if len(f) > 0 && f[0] == name {
			return true
		}
	}
	return false
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

/* --- the record of what is the panel's -------------------------------- */

func (a *sshAccounts) managedPath() string { return filepath.Join(a.cfg.StateDir, "managed.json") }

func (a *sshAccounts) loadManaged() (managedFile, error) {
	m := managedFile{Version: 1, Accounts: map[string]managedEntry{}}
	b, err := os.ReadFile(a.managedPath())
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("the record of the panel's SSH accounts is unreadable: %w", err)
	}
	if m.Accounts == nil {
		m.Accounts = map[string]managedEntry{}
	}
	return m, nil
}

func (a *sshAccounts) saveManaged(m managedFile) error {
	if err := os.MkdirAll(a.cfg.StateDir, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	return installFile(a.managedPath(), b, 0o600)
}

/* --- acting ------------------------------------------------------------ */

/* outsideFor runs the tools that rewrite the account files through
 * systemd-run once the broker is confined (1.106.0, decision 58). useradd,
 * usermod, gpasswd, groupadd and chpasswd replace /etc/passwd, /etc/shadow
 * and /etc/group by writing beside them and renaming, which takes /etc
 * itself -- the one grant that let a confined broker have root run
 * anything (apt's settings, cron, a unit). useradd -m also writes /home.
 * Run by systemd, they need neither from the broker. */
func (a *sshAccounts) outsideFor(argv []string) []string {
	switch argv[0] {
	case a.cfg.Useradd, a.cfg.Usermod, a.cfg.Gpasswd, a.cfg.Groupadd, a.cfg.Chpasswd:
		return outside(argv)
	}
	return argv
}

func (a *sshAccounts) run(ctx context.Context, argv ...string) error {
	name := argv[0]
	argv = a.outsideFor(argv)
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s: %s", filepath.Base(name), msg)
	}
	return nil
}

// gecos makes a display name safe for the passwd comment field.
func gecos(s string) string {
	var b strings.Builder
	for _, r := range s {
		/* '$' too (review, 1.106.0): through systemd-run, systemd before
		 * 254 expands $VAR in a transient unit's arguments. */
		if r < 0x20 || r == 0x7f || r == ':' || r == ',' || r == '=' || r == '$' {
			continue
		}
		b.WriteRune(r)
	}
	return truncate(strings.TrimSpace(b.String()), 64)
}

// ensureGroup creates the key-only group if it is missing.
func (a *sshAccounts) ensureGroup(ctx context.Context) error {
	if a.groupExists(a.cfg.Group) {
		return nil
	}
	return a.run(ctx, a.cfg.Groupadd, "--system", a.cfg.Group)
}

/* ensureDropIn writes the sshd drop-in when it differs, checks it with
 * sshd -t, and reloads sshd. A drop-in sshd refuses is taken out again: a
 * broken sshd_config means nobody can log in over SSH at all, which is the
 * one outcome worse than the feature not working. */
func (a *sshAccounts) ensureDropIn(ctx context.Context) error {
	dir := filepath.Dir(a.cfg.DropIn)
	if !exists(dir) {
		return fmt.Errorf("%s does not exist; is openssh-server installed?", dir)
	}
	if err := os.MkdirAll(a.cfg.KeysDir, 0o755); err != nil {
		return err
	}
	want := a.dropInBody()
	if cur, err := os.ReadFile(a.cfg.DropIn); err == nil && string(cur) == want {
		return nil
	}
	prev, hadPrev := []byte(nil), false
	if b, err := os.ReadFile(a.cfg.DropIn); err == nil {
		prev, hadPrev = b, true
	}
	if err := installFile(a.cfg.DropIn, []byte(want), 0o644); err != nil {
		return err
	}
	if exists(a.cfg.Sshd) {
		if err := a.run(ctx, a.cfg.Sshd, "-t"); err != nil {
			if hadPrev {
				installFile(a.cfg.DropIn, prev, 0o644)
			} else {
				os.Remove(a.cfg.DropIn)
			}
			return fmt.Errorf("sshd refused the panel's settings, so they were taken out again: %v", err)
		}
	}
	var last error
	for _, argv := range a.cfg.Reload {
		if last = a.run(ctx, argv...); last == nil {
			a.cfg.Logger.Printf("ssh: wrote %s and reloaded sshd", a.cfg.DropIn)
			return nil
		}
	}
	return fmt.Errorf("the SSH settings were written but sshd could not be reloaded: %v", last)
}

// Wanted is one panel account as the web tier describes it.
type Wanted struct {
	Username string `json:"username"`
	Display  string `json:"display"`
	Admin    bool   `json:"admin"`
	Enabled  bool   `json:"enabled"`
}

// Outcome is what reconcile did, or could not do, for one account.
type Outcome struct {
	Username string `json:"username"`
	// "created", "enabled", "unchanged", "locked", "takeover", "system", "error"
	State   string `json:"state"`
	Problem string `json:"problem,omitempty"`
}

/* reconcile makes the managed Linux accounts match the panel's.
 *
 * Idempotent and quiet: it runs at every panel-api start and after every
 * account change, and does nothing when nothing differs. It FAILS CLOSED:
 * when the record of what is the panel's cannot be read, nothing is granted
 * and every member of the key-only group the list does not want is locked
 * (review, 1.93.0 -- it used to give up, and a removal then left the
 * account open). */
func (a *sshAccounts) reconcile(ctx context.Context, want []Wanted) ([]Outcome, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []Outcome
	access := map[string]bool{}
	for _, w := range want {
		if linuxNameRE.MatchString(w.Username) && w.Admin && w.Enabled {
			access[w.Username] = true
		}
	}

	m, err := a.loadManaged()
	if err != nil {
		a.cfg.Logger.Printf("WARNING: ssh: %v; locking every %s member the panel "+
			"does not list as an enabled administrator, and granting nothing", err, a.cfg.Group)
		if grp, gerr := readColonFile(a.cfg.GroupPath); gerr == nil {
			for _, f := range grp {
				if len(f) < 4 || f[0] != a.cfg.Group {
					continue
				}
				for _, n := range strings.Split(f[3], ",") {
					if n == "" || access[n] {
						continue
					}
					if acct, _ := a.lookup(n); acct != nil && a.regular(acct) {
						if _, rerr := a.revoke(ctx, acct, false); rerr == nil {
							out = append(out, Outcome{n, "locked", ""})
						}
					}
				}
			}
		}
		return out, err.Error()
	}

	var machineProblem string
	changed := false
	/* The sshd settings before any account: an account whose keys sshd
	 * would not look for, or which sshd would let in with a password, is
	 * worse than none. Checked again, per account, before a password is
	 * ever set (keyOnly). */
	if len(access) > 0 || len(m.Accounts) > 0 {
		if err := a.ensureDropIn(ctx); err != nil {
			machineProblem = err.Error()
			a.cfg.Logger.Printf("WARNING: ssh: %v", err)
		}
	}
	sudoOK := a.groupExists(a.cfg.SudoGrp)
	listed := map[string]bool{}

	for _, w := range want {
		if !linuxNameRE.MatchString(w.Username) {
			continue
		}
		listed[w.Username] = true
		wanted := access[w.Username]
		acct, err := a.lookup(w.Username)
		if err != nil {
			out = append(out, Outcome{w.Username, "error", err.Error()})
			continue
		}
		entry, managed := m.Accounts[w.Username]
		/* The record names an account that is gone, or a different one
		 * under the same name: forget it. A same-named account made since
		 * is somebody else's until taken over. */
		if managed && (acct == nil || acct.UID != entry.UID) {
			delete(m.Accounts, w.Username)
			managed, changed = false, true
		}
		switch {
		case acct != nil && !a.regular(acct):
			if wanted {
				out = append(out, Outcome{w.Username, "system",
					"a system account of this name exists; the panel does not touch system accounts"})
			}
		case acct == nil && wanted:
			if err := a.ensureGroup(ctx); err != nil {
				out = append(out, Outcome{w.Username, "error", err.Error()})
				continue
			}
			groups := a.cfg.Group
			if sudoOK {
				groups += "," + a.cfg.SudoGrp
			}
			if err := a.run(ctx, a.cfg.Useradd, "-m", "-U", "-s", "/bin/bash",
				"-c", gecos(w.Display), "-G", groups, "--", w.Username); err != nil {
				out = append(out, Outcome{w.Username, "error", err.Error()})
				continue
			}
			made, err := a.lookup(w.Username)
			if err != nil || made == nil {
				out = append(out, Outcome{w.Username, "error", "useradd reported success and made no account"})
				continue
			}
			m.Accounts[w.Username] = managedEntry{UID: made.UID, Since: a.cfg.Now().UTC()}
			changed = true
			a.cfg.Logger.Printf("ssh: created the Linux account %s (uid %d) for a panel administrator",
				w.Username, made.UID)
			out = append(out, Outcome{w.Username, "created", ""})
		case acct != nil && !managed && wanted:
			out = append(out, Outcome{w.Username, "takeover",
				"a Linux account named " + w.Username + " already exists and was not made by the panel"})
		case acct != nil && managed && wanted:
			did, err := a.grant(ctx, acct, sudoOK)
			if err != nil {
				out = append(out, Outcome{w.Username, "error", err.Error()})
				continue
			}
			state := "unchanged"
			if did {
				state = "enabled"
				a.cfg.Logger.Printf("ssh: %s may log in over SSH", w.Username)
			}
			out = append(out, Outcome{w.Username, state, ""})
		case acct != nil && managed && !wanted:
			did, err := a.revoke(ctx, acct, false)
			if err != nil {
				out = append(out, Outcome{w.Username, "error", err.Error()})
				continue
			}
			if entry.PWSynced {
				entry.PWSynced = false
				m.Accounts[w.Username] = entry
				changed = true
			}
			if did {
				a.cfg.Logger.Printf("ssh: %s is no longer an enabled administrator; "+
					"the Linux account is locked", w.Username)
			}
			out = append(out, Outcome{w.Username, "locked", ""})
		}
	}

	// Managed accounts whose panel account is gone.
	names := make([]string, 0, len(m.Accounts))
	for n := range m.Accounts {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if listed[n] {
			continue
		}
		entry := m.Accounts[n]
		acct, err := a.lookup(n)
		if err != nil {
			continue
		}
		if acct == nil || acct.UID != entry.UID || !a.regular(acct) {
			delete(m.Accounts, n)
			changed = true
			continue
		}
		did, err := a.revoke(ctx, acct, true)
		if err != nil {
			out = append(out, Outcome{n, "error", err.Error()})
			continue
		}
		if entry.PWSynced {
			entry.PWSynced = false
			m.Accounts[n] = entry
			changed = true
		}
		if did {
			a.cfg.Logger.Printf("ssh: the panel account %s is gone; the Linux account "+
				"is locked and its keys removed (its home is kept)", n)
			out = append(out, Outcome{n, "locked", ""})
		}
	}

	if changed {
		if err := a.saveManaged(m); err != nil {
			machineProblem = err.Error()
		}
	}
	return out, machineProblem
}

// grant makes a managed account able to log in: unexpired, key-only, sudo.
func (a *sshAccounts) grant(ctx context.Context, acct *linuxAccount, sudoOK bool) (bool, error) {
	did := false
	if acct.Expired {
		if err := a.run(ctx, a.cfg.Usermod, "-e", "", "--", acct.Name); err != nil {
			return did, err
		}
		did = true
	}
	if !acct.Groups[a.cfg.Group] {
		if err := a.ensureGroup(ctx); err != nil {
			return did, err
		}
		if err := a.run(ctx, a.cfg.Usermod, "-a", "-G", a.cfg.Group, "--", acct.Name); err != nil {
			return did, err
		}
		did = true
	}
	if sudoOK && !acct.Groups[a.cfg.SudoGrp] {
		if err := a.run(ctx, a.cfg.Usermod, "-a", "-G", a.cfg.SudoGrp, "--", acct.Name); err != nil {
			return did, err
		}
		did = true
	}
	return did, nil
}

/* revoke takes a managed account's access away, all of it:
 *   - expired, which stops keys as well as passwords, for sshd and sudo;
 *   - out of sudo;
 *   - its password removed, so a later re-promotion does not bring back one
 *     that may be why it was demoted -- it is set again from the panel's;
 *   - what it is running ended: an open shell, a root shell from sudo,
 *     tmux, lingering user services (review, 1.93.0: expiry alone only
 *     stops the NEXT login);
 *   - and, when the panel account is gone, its keys.
 * The home directory is kept. */
func (a *sshAccounts) revoke(ctx context.Context, acct *linuxAccount, gone bool) (bool, error) {
	did := false
	if !acct.Expired {
		// Day 1: 2 January 1970, long past.
		if err := a.run(ctx, a.cfg.Usermod, "-e", "1", "--", acct.Name); err != nil {
			return did, err
		}
		did = true
	}
	if acct.Groups[a.cfg.SudoGrp] {
		if err := a.run(ctx, a.cfg.Gpasswd, "-d", acct.Name, a.cfg.SudoGrp); err != nil {
			return did, err
		}
		did = true
	}
	if acct.PasswordSet {
		if err := a.run(ctx, a.cfg.Usermod, "-p", "!", "--", acct.Name); err != nil {
			return did, err
		}
		did = true
	}
	if gone {
		if err := os.Remove(filepath.Join(a.cfg.KeysDir, acct.Name)); err == nil {
			did = true
		}
	}
	if did {
		// Best effort: a machine without logind has no sessions to end.
		a.run(ctx, a.cfg.Loginctl, "terminate-user", acct.Name)
		a.run(ctx, a.cfg.Loginctl, "disable-linger", acct.Name)
	}
	return did, nil
}

/* keyOnly asks sshd what it would do for this account, rather than
 * trusting the drop-in (review, 1.93.0). A machine whose sshd_config has no
 * Include line ignores it, and an earlier drop-in can turn passwords back
 * on; either way sshd -t passes. Before the panel gives an account a
 * password -- which is what makes password SSH possible at all -- sshd must
 * say it would refuse one. No sshd, nothing to ask: nobody logs in over SSH. */
func (a *sshAccounts) keyOnly(ctx context.Context, name string) string {
	if !exists(a.cfg.Sshd) {
		return ""
	}
	out, err := exec.CommandContext(ctx, a.cfg.Sshd, "-T", "-C",
		"user="+name+",host=localhost,addr=127.0.0.1").Output()
	if err != nil {
		return "sshd could not say how it would treat " + name + ", so no password was set"
	}
	settings := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
			settings[strings.ToLower(k)] = strings.TrimSpace(v)
		}
	}
	if settings["passwordauthentication"] != "no" {
		return "sshd would accept a password for " + name + " -- the panel's settings are not " +
			"in effect (is there an Include line for sshd_config.d in /etc/ssh/sshd_config?) -- " +
			"so no password was set, and sudo cannot be used until that is fixed"
	}
	if v, ok := settings["kbdinteractiveauthentication"]; ok && v != "no" {
		return "sshd would accept keyboard-interactive logins for " + name + ", so no password was set"
	}
	if !strings.Contains(settings["authorizedkeysfile"], a.cfg.KeysDir) {
		return "sshd does not read " + a.cfg.KeysDir + " for " + name + ", so keys set here will not work"
	}
	return ""
}

/* --- the verbs --------------------------------------------------------- */

func RegisterSSHAccountVerbs(reg *Registry, cfg SSHAccountsConfig) {
	cfg.defaults()
	a := &sshAccounts{cfg: cfg}
	needs := []UnveilPath{
		{Path: cfg.StateDir, Perms: "rwc"}, {Path: cfg.KeysDir, Perms: "rwc"},
		{Path: filepath.Dir(cfg.DropIn), Perms: "rwc"},
		{Path: "/etc/passwd", Perms: "r"}, {Path: "/etc/group", Perms: "r"},
		{Path: "/etc/shadow", Perms: "r"},
	}

	/* State, for the Accounts page: per account, and for the machine. */
	reg.Add(&Verb{
		Name: "core.ssh.state", Module: "core", CoreOnly: true,
		Summary: "Whether panel administrators can log in over SSH, per account.",
		Needs:   needs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var args struct {
				Usernames []string `json:"usernames"`
			}
			json.Unmarshal(req.Args, &args)
			a.mu.Lock()
			defer a.mu.Unlock()
			m, err := a.loadManaged()
			if err != nil {
				return map[string]any{"unavailable": err.Error()}, nil
			}
			accounts := map[string]any{}
			for _, n := range args.Usernames {
				if !linuxNameRE.MatchString(n) {
					continue
				}
				acct, err := a.lookup(n)
				if err != nil {
					return map[string]any{"unavailable": err.Error()}, nil
				}
				entry, managed := m.Accounts[n]
				st := map[string]any{"linux": acct != nil, "managed": managed}
				if acct != nil {
					st["system"] = !a.regular(acct)
					/* Keys of its own in its home keep working alongside the
					 * panel's, which the page says rather than hides. Lstat:
					 * only whether they are there, nothing read. */
					for _, f := range []string{"authorized_keys", "authorized_keys2"} {
						if _, err := os.Lstat(filepath.Join(acct.Home, ".ssh", f)); err == nil && acct.Home != "" {
							st["own_keys"] = true
						}
					}
					if managed && entry.UID != acct.UID {
						managed = false
						st["managed"] = false
					}
					st["expired"] = acct.Expired
					st["sudo"] = acct.Groups[a.cfg.SudoGrp]
					st["key_only"] = acct.Groups[a.cfg.Group]
					st["password_set"] = acct.PasswordSet
				}
				if managed {
					st["adopted"] = entry.Adopted
					st["password_synced"] = entry.PWSynced
					keys, _ := a.readKeys(n)
					st["keys"] = keys
				}
				accounts[n] = st
			}
			return map[string]any{
				"accounts": accounts,
				"machine": map[string]any{
					"sshd":   exists(a.cfg.Sshd),
					"sudo":   exists(a.cfg.SudoBin) && a.groupExists(a.cfg.SudoGrp),
					"dropin": exists(a.cfg.DropIn),
				},
			}, nil
		},
	})

	reg.Add(&Verb{
		Name: "core.ssh.reconcile", Module: "core", CoreOnly: true, Mutates: true,
		Summary: "Make the Linux accounts of panel administrators match the panel.",
		Needs:   needs,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var args struct {
				Accounts []Wanted `json:"accounts"`
			}
			if err := json.Unmarshal(req.Args, &args); err != nil {
				return nil, proto.Errorf(proto.CodeBadArgs, "args must list the panel's accounts")
			}
			outcomes, problem := a.reconcile(ctx, args.Accounts)
			res := map[string]any{"ok": problem == "", "accounts": outcomes}
			if problem != "" {
				res["problem"] = problem
			}
			return res, nil
		},
	})

	reg.Add(&Verb{
		Name: "core.ssh.adopt", Module: "core", CoreOnly: true, Mutates: true,
		Summary: "Take over an existing Linux account for a panel administrator of the same name.",
		Needs:   needs,
		Detail: func(args json.RawMessage) string {
			var a struct{ Username string }
			json.Unmarshal(args, &a)
			return "took over the Linux account " + a.Username
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var args struct {
				Username string `json:"username"`
			}
			json.Unmarshal(req.Args, &args)
			if !linuxNameRE.MatchString(args.Username) {
				return nil, proto.Errorf(proto.CodeBadArgs, "not a username")
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			acct, err := a.lookup(args.Username)
			if err != nil {
				return nil, err
			}
			if acct == nil {
				return map[string]any{"ok": false, "problem": "there is no Linux account named " + args.Username}, nil
			}
			if !a.regular(acct) {
				return map[string]any{"ok": false, "problem": args.Username +
					" is a system or service account; the panel does not take those over"}, nil
			}
			/* An account somebody expired did it on purpose -- a person who
			 * has left, say. Taking it over would unexpire it and bring back
			 * whatever keys are in its own home (review, 1.93.0). */
			if acct.Expired {
				return map[string]any{"ok": false, "problem": args.Username +
					" is expired, which somebody did on purpose; the panel will not " +
					"reopen it. Unexpire it yourself first if it should be used"}, nil
			}
			m, err := a.loadManaged()
			if err != nil {
				return nil, err
			}
			if e, ok := m.Accounts[args.Username]; ok && e.UID == acct.UID {
				return map[string]any{"ok": true, "changed": false}, nil
			}
			m.Accounts[args.Username] = managedEntry{UID: acct.UID, Since: a.cfg.Now().UTC(), Adopted: true}
			if err := a.saveManaged(m); err != nil {
				return nil, err
			}
			a.cfg.Logger.Printf("ssh: the existing Linux account %s was taken over by %s",
				args.Username, req.Actor.User)
			return map[string]any{"ok": true, "changed": true}, nil
		},
	})

	/* The Linux password, from the panel's, for sudo. Sensitive: its
	 * arguments are never hashed into the audit trail. */
	reg.Add(&Verb{
		Name: "core.ssh.password", Module: "core", CoreOnly: true, Mutates: true,
		Sensitive: true,
		Summary:   "Set a panel administrator's Linux password (what sudo asks for) from the panel's.",
		Needs:     needs,
		Detail:    func(json.RawMessage) string { return "set the Linux password from the panel's" },
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var args struct {
				Username       string `json:"username"`
				Password       string `json:"password"`
				OnlyIfUnsynced bool   `json:"only_if_unsynced"`
			}
			json.Unmarshal(req.Args, &args)
			if !linuxNameRE.MatchString(args.Username) {
				return nil, proto.Errorf(proto.CodeBadArgs, "not a username")
			}
			if args.Password == "" || strings.ContainsAny(args.Password, "\r\n\x00") {
				return map[string]any{"ok": false, "problem": "that password cannot be used for a Linux account"}, nil
			}
			/* The live image's published password is never copied into a
			 * Linux account: it is printed on a console and in a README. */
			if args.Password == "panel" {
				return map[string]any{"ok": false, "problem": "the published password is not copied"}, nil
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			m, err := a.loadManaged()
			if err != nil {
				return nil, err
			}
			if _, managed := m.Accounts[args.Username]; !managed {
				return map[string]any{"ok": true, "changed": false}, nil
			}
			acct, entry, problem := a.owned(m, args.Username)
			if problem != "" {
				return map[string]any{"ok": false, "problem": problem}, nil
			}
			if args.OnlyIfUnsynced && entry.PWSynced && acct.PasswordSet {
				return map[string]any{"ok": true, "changed": false}, nil
			}
			if acct.Expired {
				return map[string]any{"ok": false, "problem": "the account is locked"}, nil
			}
			if problem := a.keyOnly(ctx, args.Username); problem != "" {
				a.cfg.Logger.Printf("WARNING: ssh: %s", problem)
				return map[string]any{"ok": false, "problem": problem}, nil
			}
			/* Through systemd-run once confined (outsideFor): the password
			 * goes on standard input, which --pipe passes through -- never
			 * on a command line. */
			argv := a.outsideFor([]string{a.cfg.Chpasswd})
			cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
			cmd.Stdin = strings.NewReader(args.Username + ":" + args.Password + "\n")
			if out, err := cmd.CombinedOutput(); err != nil {
				return map[string]any{"ok": false, "problem": "chpasswd: " + strings.TrimSpace(string(out))}, nil
			}
			entry.PWSynced = true
			m.Accounts[args.Username] = entry
			if err := a.saveManaged(m); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "changed": true}, nil
		},
	})

	reg.Add(&Verb{
		Name: "core.ssh.keys", Module: "core", CoreOnly: true, Mutates: true,
		Summary: "Set the public keys a panel administrator logs in over SSH with.",
		Needs:   needs,
		Detail: func(args json.RawMessage) string {
			var a struct {
				Username string
				Keys     []string
			}
			json.Unmarshal(args, &a)
			return fmt.Sprintf("set %d SSH key(s) for %s", len(a.Keys), a.Username)
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var args struct {
				Username string   `json:"username"`
				Keys     []string `json:"keys"`
			}
			if err := json.Unmarshal(req.Args, &args); err != nil || !linuxNameRE.MatchString(args.Username) {
				return nil, proto.Errorf(proto.CodeBadArgs, "args must name an account and its keys")
			}
			var parsed []PublicKey
			var problems []string
			seen := map[string]bool{}
			for i, line := range args.Keys {
				if strings.TrimSpace(line) == "" {
					continue
				}
				k, err := parsePublicKey(line)
				if err != nil {
					problems = append(problems, fmt.Sprintf("key %d: %v", i+1, err))
					continue
				}
				if seen[k.Fingerprint] {
					continue
				}
				seen[k.Fingerprint] = true
				parsed = append(parsed, k)
			}
			if len(problems) > 0 {
				return map[string]any{"ok": false, "problems": problems}, nil
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			m, err := a.loadManaged()
			if err != nil {
				return nil, err
			}
			if _, _, problem := a.owned(m, args.Username); problem != "" {
				return map[string]any{"ok": false, "problems": []string{problem}}, nil
			}
			path := filepath.Join(a.cfg.KeysDir, args.Username)
			if len(parsed) == 0 {
				os.Remove(path)
				return map[string]any{"ok": true, "keys": []PublicKey{}}, nil
			}
			if err := os.MkdirAll(a.cfg.KeysDir, 0o755); err != nil {
				return nil, err
			}
			var b strings.Builder
			b.WriteString("# Written by the panel for " + args.Username + ". Edit on its Accounts page.\n")
			for _, k := range parsed {
				b.WriteString(k.Line + "\n")
			}
			// Root's, 0644: sshd's StrictModes wants it unwritable by others.
			if err := installFile(path, []byte(b.String()), 0o644); err != nil {
				return nil, err
			}
			a.cfg.Logger.Printf("ssh: %d key(s) set for %s by %s", len(parsed), args.Username, req.Actor.User)
			return map[string]any{"ok": true, "keys": parsed}, nil
		},
	})
}

// readKeys lists the keys in an account's key file, as the page shows them.
func (a *sshAccounts) readKeys(name string) ([]PublicKey, error) {
	b, err := os.ReadFile(filepath.Join(a.cfg.KeysDir, name))
	if err != nil {
		return []PublicKey{}, nil
	}
	out := []PublicKey{}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if k, err := parsePublicKey(line); err == nil {
			out = append(out, k)
		}
	}
	return out, nil
}
