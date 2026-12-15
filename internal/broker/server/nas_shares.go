package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/installer"
	"panel/internal/nas"
	"panel/internal/nftconf"
)

/* Shares (1.116.0; design/appliances.md, decisions 100-106): what is
 * shared, with whom, and Samba configured from it.
 *
 * The broker keeps the shares (shares.json) and the accounts that may sign
 * in (logins.json: each account's NT hash, which panel-api sends -- it
 * alone has them -- whenever an account changes, and every half minute).
 * From both it writes Samba's configuration, its username map and its
 * password file, makes the Linux account each share user needs and
 * removes those no longer needed, and runs Samba and wsdd while there is a
 * share. A folder is made ready to share by the installer, which reaches
 * /srv and /etc/passwd's tools; that is the one job here. */

func sharesDefaults(cfg *NASConfig) {
	def := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
	}
	def(&cfg.StateDir, "/var/db/panel/nas")
	def(&cfg.SmbConf, "/etc/samba/smb.conf")
	def(&cfg.Passwd, "/etc/passwd")
	def(&cfg.Useradd, "useradd")
	def(&cfg.Userdel, "userdel")
	def(&cfg.Groupadd, "groupadd")
	if len(cfg.Systemctl) == 0 {
		cfg.Systemctl = []string{"systemctl"}
	}
	if cfg.Services == nil {
		cfg.Services = []string{"smbd", nas.WsddUnit}
	}
	/* NetBIOS is off (disable netbios): Debian's nmbd, which the samba
	 * package enables, would only fail at every start. */
	/* And the unit 1.116.0 wrote for wsdd, which Debian 13 does not
	 * have: enabled, it would fail at every start until the installer
	 * takes it away. */
	if cfg.Off == nil {
		cfg.Off = []string{"nmbd", nas.OldWsddUnit}
	}
	if len(cfg.Smbstatus) == 0 {
		cfg.Smbstatus = []string{"smbstatus"}
	}
	if len(cfg.Smbcontrol) == 0 {
		cfg.Smbcontrol = []string{"smbcontrol"}
	}
	/* Before the sandbox: Landlock skips a path that does not exist. Root's
	 * alone: the password file is a key to every share. */
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		cfg.Logger.Printf("WARNING: nas: %v", err)
	}
	// Samba's, before Samba is installed: the package fills it in.
	if err := os.MkdirAll(filepath.Dir(cfg.SmbConf), 0o755); err != nil {
		cfg.Logger.Printf("WARNING: nas: %v", err)
	}
}

type sharesState struct {
	Shares []nas.Share `json:"shares"`
}

type loginsState struct {
	Accounts []string `json:"accounts"`           // every panel account, for the page
	Disabled []string `json:"disabled,omitempty"` // those switched off, for the page to say so
	// ShareOnly are the accounts that open shares and nothing else (1.119.0).
	ShareOnly []string    `json:"share_only,omitempty"`
	Logins    []nas.Login `json:"logins"` // those with a share password, enabled
}

func (m *nasModule) path(name string) string { return filepath.Join(m.cfg.StateDir, name) }

func (m *nasModule) load() sharesState {
	st := sharesState{Shares: []nas.Share{}}
	if b, err := os.ReadFile(m.path("shares.json")); err == nil {
		json.Unmarshal(b, &st)
	}
	return st
}

func (m *nasModule) save(st sharesState) error {
	b, _ := json.MarshalIndent(st, "", "  ")
	return installFile(m.path("shares.json"), append(b, '\n'), 0o600)
}

func (m *nasModule) logins() loginsState {
	var lg loginsState
	if b, err := os.ReadFile(m.path("logins.json")); err == nil {
		json.Unmarshal(b, &lg)
	}
	return lg
}

// mountOf is the panel's disk a path is on, and whether it is mounted.
func (m *nasModule) mountOf(path string) (nas.Mounted, bool, bool) {
	for _, x := range nas.PanelMounts(m.cfg.UnitDir) {
		if nas.Under(path, x.At) {
			return x, true, nas.MountedAt(m.cfg.Roots.Proc, x.At)
		}
	}
	return nas.Mounted{}, false, false
}

/* passwdEntry is one line of /etc/passwd, as far as it matters here. */
type passwdEntry struct {
	uid     int
	comment string
}

func (m *nasModule) passwd() map[string]passwdEntry {
	out := map[string]passwdEntry{}
	b, err := os.ReadFile(m.cfg.Passwd)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(line, ":")
		if len(f) == 7 {
			uid, _ := strconv.Atoi(f[2])
			out[f[0]] = passwdEntry{uid: uid, comment: f[4]}
		}
	}
	return out
}

func (m *nasModule) groupExists(name string) bool {
	b, err := os.ReadFile(filepath.Join(filepath.Dir(m.cfg.Passwd), "group"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, name+":") {
			return true
		}
	}
	return false
}

// run runs a tool that rewrites the account files, or asks systemd: outside the sandbox.
func (m *nasModule) run(ctx context.Context, argv ...string) error {
	name := filepath.Base(argv[0])
	argv = outside(argv)
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(cctx, argv[0], argv[1:]...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %s", name, firstLine(string(out), err.Error()))
	}
	return nil
}

func (m *nasModule) systemctl(ctx context.Context, args ...string) error {
	if err := m.run(ctx, append(append([]string{}, m.cfg.Systemctl...), args...)...); err != nil {
		return fmt.Errorf("systemctl %s: %v", strings.Join(args, " "), err)
	}
	return nil
}

func (m *nasModule) enabled(ctx context.Context, unit string) bool {
	argv := outside(append(append([]string{}, m.cfg.Systemctl...), "is-enabled", "--quiet", unit))
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return exec.CommandContext(cctx, argv[0], argv[1:]...).Run() == nil
}

func (m *nasModule) active(ctx context.Context, unit string) bool {
	argv := outside(append(append([]string{}, m.cfg.Systemctl...), "is-active", "--quiet", unit))
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return exec.CommandContext(cctx, argv[0], argv[1:]...).Run() == nil
}

/* apply brings Samba in step with the shares and the logins: the
 * accounts, the files, the services. Called with m.mu held. notes are
 * what it could not do for one account -- the rest is done -- and err
 * what it could not do at all. */
func (m *nasModule) apply(ctx context.Context) (notes string, err error) {
	st, lg := m.load(), m.logins()
	byName := map[string]nas.Login{}
	for _, l := range lg.Logins {
		if nas.ValidLogin(l) {
			byName[l.Username] = l
		}
	}
	// The accounts a share names that can sign in: each needs a Linux account.
	need := map[string]bool{}
	for _, s := range st.Shares {
		for u := range s.Access {
			if _, ok := byName[u]; ok {
				need[u] = true
			}
		}
	}
	var problems, fatal []string
	retry := false // a tool failed: worth trying again, as a foreign account is not
	if len(need) > 0 && !m.groupExists(nas.ShareGroup) {
		if err := m.run(ctx, m.cfg.Groupadd, "--system", nas.ShareGroup); err != nil {
			return "", fmt.Errorf("making the group %s: %v", nas.ShareGroup, err)
		}
	}
	pw := m.passwd()
	names := make([]string, 0, len(need))
	for u := range need {
		names = append(names, u)
	}
	sort.Strings(names)
	for _, u := range names {
		if _, ok := pw[nas.UnixName(u)]; ok {
			continue
		}
		if err := m.run(ctx, m.cfg.Useradd, "--system", "--gid", nas.ShareGroup, "--home-dir", "/nonexistent",
			"--no-create-home", "--shell", "/usr/sbin/nologin", "--comment", nas.AccountComment(u), "--",
			nas.UnixName(u)); err != nil {
			problems = append(problems, "making "+nas.UnixName(u)+": "+err.Error())
			retry = true
		}
	}
	pw = m.passwd()
	uids := map[string]int{}
	for _, u := range names {
		e, ok := pw[nas.UnixName(u)]
		switch {
		case !ok:
		case e.comment != nas.AccountComment(u) || e.uid == 0:
			// Somebody else's account of that name: not used, not changed.
			problems = append(problems, nas.UnixName(u)+" is there and the panel did not make it, so "+u+
				" cannot use shares")
		default:
			uids[u] = e.uid
		}
	}
	// Those no longer needed: the panel's own only.
	for name, e := range pw {
		u, ok := strings.CutPrefix(name, "nas-")
		if !ok || need[u] || e.comment != nas.AccountComment(u) {
			continue
		}
		if err := m.run(ctx, m.cfg.Userdel, "--", name); err != nil {
			problems = append(problems, "removing "+name+": "+err.Error())
			retry = true
		}
	}

	writable, snaps := map[string]bool{}, map[string]string{}
	for _, s := range st.Shares {
		if x, ok, _ := m.mountOf(s.Path); ok {
			writable[s.Name] = nas.Writable(x.FSType)
			// Its earlier versions, for Windows (1.191.0, decision 380).
			if x.FSType == "btrfs" {
				snaps[s.Name] = x.At
			}
		}
	}
	logins := make([]nas.Login, 0, len(byName))
	for _, l := range byName {
		logins = append(logins, l)
	}
	f := nas.Render(st.Shares, logins, uids, writable, snaps, m.path("usermap"), m.path("smbpasswd"))
	changed := false
	for _, w := range []struct {
		path, body string
		mode       os.FileMode
	}{{m.path("usermap"), f.UserMap, 0o600}, {m.path("smbpasswd"), f.Passwd, 0o600}, {m.cfg.SmbConf, f.Conf, 0o644}} {
		if cur, err := os.ReadFile(w.path); err == nil && string(cur) == w.body {
			continue
		}
		if err := installFile(w.path, []byte(w.body), w.mode); err != nil {
			return "", err
		}
		changed = true
	}

	for _, svc := range m.cfg.Off {
		if m.enabled(ctx, svc) || m.active(ctx, svc) {
			if err := m.systemctl(ctx, "disable", "--now", svc); err != nil {
				problems = append(problems, err.Error())
			}
		}
	}
	// Samba runs while there is something to share, and only then.
	if len(st.Shares) > 0 {
		for _, svc := range m.cfg.Services {
			if !m.active(ctx, svc) {
				if err := m.systemctl(ctx, "enable", "--now", svc); err != nil {
					fatal = append(fatal, err.Error())
				}
			} else if changed && svc == "smbd" {
				if err := m.systemctl(ctx, "reload", svc); err != nil {
					fatal = append(fatal, err.Error())
				}
			}
		}
	} else if err := m.stop(ctx); err != nil {
		fatal = append(fatal, err.Error())
	}
	// Something left undone is tried again at the next push (review, 1.116.0).
	m.dirty = len(fatal) > 0 || retry
	if len(fatal) > 0 {
		return strings.Join(problems, "; "), fmt.Errorf("%s", strings.Join(fatal, "; "))
	}
	return strings.Join(problems, "; "), nil
}

/* endSessions ends what these accounts have open over a share: Samba
 * reads its password file at each sign-in, and a connection already made
 * -- Windows keeps one for hours -- would otherwise outlive a disabled
 * account, a deleted one or an old password (review, 1.116.0). */
func (m *nasModule) endSessions(ctx context.Context, users []string) {
	if len(users) == 0 {
		return
	}
	gone := map[string]bool{}
	for _, u := range users {
		gone[nas.UnixName(u)] = true
	}
	argv := outside(append(append([]string{}, m.cfg.Smbstatus...), "-b"))
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, argv[0], argv[1:]...).Output()
	if err != nil {
		return // Samba not running: nothing open
	}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 || !gone[f[1]] {
			continue
		}
		if _, err := strconv.Atoi(f[0]); err != nil {
			continue
		}
		if err := m.run(ctx, append(append([]string{}, m.cfg.Smbcontrol...), f[0], "shutdown")...); err != nil {
			m.cfg.Logger.Printf("nas: ending %s's connection to the shares: %v", f[1], err)
		}
	}
}

/* sessions is smbstatus --json, read: nobody when Samba has nothing to
 * say (not running, or too old for --json). */
func (m *nasModule) sessions(ctx context.Context) []nas.Session {
	argv := outside(append(append([]string{}, m.cfg.Smbstatus...), "--json"))
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, argv[0], argv[1:]...).Output()
	if err != nil {
		return []nas.Session{}
	}
	got, err := nas.ParseSessions(out)
	if err != nil {
		m.cfg.Logger.Printf("nas: %v", err)
		return []nas.Session{}
	}
	return got
}

/* prune takes out of every share the accounts that are no longer there:
 * an account of the same name made later is somebody else (review). */
func prune(st *sharesState, accounts []string) bool {
	if len(accounts) == 0 {
		return false // not told yet: nothing is known to be gone
	}
	have := map[string]bool{}
	for _, a := range accounts {
		have[a] = true
	}
	changed := false
	for i := range st.Shares {
		for u := range st.Shares[i].Access {
			if !have[u] {
				delete(st.Shares[i].Access, u)
				changed = true
			}
		}
	}
	return changed
}

// stop takes Samba down: no share, or the module switched off.
func (m *nasModule) stop(ctx context.Context) error {
	var problems []string
	for _, svc := range m.cfg.Services {
		// Enabled too: installing samba enables smbd for the next boot (review).
		if m.active(ctx, svc) || m.enabled(ctx, svc) {
			if err := m.systemctl(ctx, "disable", "--now", svc); err != nil {
				problems = append(problems, err.Error())
			}
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}

func (m *nasModule) changed(ctx context.Context, what, by string) {
	if m.cfg.Gate != nil {
		m.cfg.Gate.Changed(ctx, what, by)
	}
}

// ports are Samba's and wsdd's, to the local networks, while there is a share.
func (m *nasModule) ports() []nftconf.HostService {
	if len(m.load().Shares) == 0 {
		return nil
	}
	return []nftconf.HostService{
		{Module: NASModule, Name: "Shares (SMB)", Proto: "tcp", Port: "445", Scope: "local"},
		// wsdd2: its multicast, and the HTTP query on the same port (not wsdd's 5357).
		{Module: NASModule, Name: "Shares, found by Windows", Proto: "udp", Port: "3702", Scope: "local"},
		{Module: NASModule, Name: "Shares, found by Windows", Proto: "tcp", Port: "3702", Scope: "local"},
	}
}

// shareState is the shares' part of nas.state.
func (m *nasModule) shareState(out map[string]any) {
	st, lg := m.load(), m.logins()
	can := map[string]bool{}
	for _, l := range lg.Logins {
		can[l.Username] = nas.ValidLogin(l)
	}
	shares := []any{}
	for _, s := range st.Shares {
		x, _, mounted := m.mountOf(s.Path)
		shares = append(shares, map[string]any{"name": s.Name, "path": s.Path, "comment": s.Comment,
			"access": s.Access, "owner": s.Owner, "disk": x.Name, "mounted": mounted,
			"writable": nas.Writable(x.FSType)})
	}
	off := map[string]bool{}
	for _, a := range lg.Disabled {
		off[a] = true
	}
	only := map[string]bool{}
	for _, a := range lg.ShareOnly {
		only[a] = true
	}
	accounts := []any{}
	for _, a := range lg.Accounts {
		accounts = append(accounts, map[string]any{"name": a, "share_password": can[a],
			"too_long": len(a) > nas.MaxShareUser, "disabled": off[a], "share_only": only[a]})
	}
	out["shares"], out["accounts"] = shares, accounts
	out["missing"] = m.sambaMissing()
}

/* sambaMissing are the packages shares need that are not installed: on a
 * panel upgraded with NAS on, nothing installed them (1.116.1, the
 * operator's "Unit smbd.service does not exist"). */
func (m *nasModule) sambaMissing() []string {
	out := []string{}
	need := map[string]bool{"samba": true, "samba-vfs-modules": true, "wsdd2": true}
	for _, p := range m.cfg.Gate.Missing(NASModule) {
		if need[p] {
			out = append(out, p)
		}
	}
	return out
}

type shareArgs struct {
	Name    string            `json:"name"`
	Was     string            `json:"was"` // the share edited, by its name; "" for a new one
	Path    string            `json:"path"`
	Comment string            `json:"comment"`
	Access  map[string]string `json:"access"`
}

func (m *nasModule) registerShares(reg *Registry) {
	needs := []UnveilPath{{Path: m.cfg.StateDir, Perms: "rwc"}, {Path: filepath.Dir(m.cfg.SmbConf), Perms: "rwc"}}
	if m.cfg.Gate != nil {
		m.cfg.Gate.SetHooks(NASModule, ModuleHooks{
			Enable: func(ctx context.Context) string {
				m.mu.Lock()
				defer m.mu.Unlock()
				notes, err := m.apply(ctx)
				if err != nil {
					return err.Error()
				}
				return notes
			},
			Disable: func(ctx context.Context) error { return m.stop(ctx) },
			Ports:   m.ports,
		})
	}

	type loginArgs struct {
		// Every account; nt_hash "" for one without a share password.
		Accounts []struct {
			Username  string `json:"username"`
			NTHash    string `json:"nt_hash"`
			Disabled  bool   `json:"disabled"`
			ShareOnly bool   `json:"share_only"`
		} `json:"accounts"`
	}
	/* Who is using the shares now (1.167.0, decision 288), for Home's
	 * Shares tile and card: Samba's sessions, by panel account. No Samba
	 * running -- no share yet -- is nobody, not a problem. */
	reg.Add(&Verb{
		Name: "nas.sessions", Module: NASModule, HighVolume: true,
		Summary: "Who is using the shares now: each account, the machine it is on and the shares it has open.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return map[string]any{"sessions": m.sessions(ctx)}, nil
		},
	})

	reg.Add(&Verb{
		Name: "nas.logins", Module: NASModule, AlsoFor: []string{"core"}, CoreOnly: true, Mutates: true,
		Sensitive: true, HighVolume: true, Needs: needs,
		Summary: "The accounts that may sign in to shares, with their share passwords: from the web tier, which keeps them.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a loginArgs
			if err := json.Unmarshal(req.Args, &a); err != nil {
				return nil, proto.Errorf(proto.CodeBadArgs, "args must list accounts")
			}
			lg := loginsState{Accounts: []string{}, Logins: []nas.Login{}}
			for _, l := range a.Accounts {
				lg.Accounts = append(lg.Accounts, l.Username)
				if l.Disabled {
					lg.Disabled = append(lg.Disabled, l.Username)
				}
				if l.ShareOnly {
					lg.ShareOnly = append(lg.ShareOnly, l.Username)
				}
				if l.NTHash != "" {
					lg.Logins = append(lg.Logins, nas.Login{Username: l.Username, NTHash: l.NTHash})
				}
			}
			sort.Strings(lg.Accounts)
			sort.Strings(lg.Disabled)
			sort.Strings(lg.ShareOnly)
			sort.Slice(lg.Logins, func(i, j int) bool { return lg.Logins[i].Username < lg.Logins[j].Username })
			m.mu.Lock()
			defer m.mu.Unlock()
			// Who could sign in before and cannot now, or only with another password.
			now := map[string]string{}
			for _, l := range lg.Logins {
				now[l.Username] = l.NTHash
			}
			var ended []string
			for _, l := range m.logins().Logins {
				if now[l.Username] != l.NTHash {
					ended = append(ended, l.Username)
				}
			}
			st := m.load()
			pruned := prune(&st, lg.Accounts)
			if pruned {
				if err := m.save(st); err != nil {
					return nil, err
				}
			}
			b, _ := json.MarshalIndent(lg, "", "  ")
			b = append(b, '\n')
			cur, err := os.ReadFile(m.path("logins.json"))
			changed := err != nil || string(cur) != string(b)
			if changed {
				if err := installFile(m.path("logins.json"), b, 0o600); err != nil {
					return nil, err
				}
			}
			if changed || pruned || m.dirty {
				if notes, err := m.apply(ctx); err != nil || notes != "" {
					m.cfg.Logger.Printf("nas: shares: %s %v", notes, err)
				}
				m.endSessions(ctx, ended)
			}
			return map[string]any{"shares": len(m.load().Shares)}, nil
		},
	})

	parse := func(raw json.RawMessage) (shareArgs, error) {
		var a shareArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return a, proto.Errorf(proto.CodeBadArgs, "args must describe a share")
		}
		a.Name, a.Comment = strings.TrimSpace(a.Name), strings.TrimSpace(a.Comment)
		return a, nil
	}
	reg.Add(&Verb{
		/* The core gives another panel's account a share it asked for, once
		 * approved (1.182.0). */
		Name: "nas.share.set", Module: NASModule, AlsoFor: []string{"core"}, Mutates: true, Needs: needs,
		Summary: "Share a folder on a disk the panel mounts, or change a share: its name, folder and who may read and write.",
		Validate: func(raw json.RawMessage) error {
			a, err := parse(raw)
			if err != nil {
				return err
			}
			if err := nas.CheckShare(nas.Share{Name: a.Name, Path: a.Path, Comment: a.Comment, Access: a.Access}); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "%s", err.Error())
			}
			return nil
		},
		Detail: func(raw json.RawMessage) string {
			a, _ := parse(raw)
			return "sharing " + a.Path + " as " + a.Name
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := parse(req.Args)
			if err != nil {
				return nil, err
			}
			return jobResult(m.setShare(a, req.Actor))
		},
	})
	reg.Add(&Verb{
		Name: "nas.share.remove", Module: NASModule, Mutates: true, Needs: needs,
		Summary: "Stop sharing a folder. The folder and what is in it are left as they are.",
		Detail: func(raw json.RawMessage) string {
			a, _ := parse(raw)
			return "no longer sharing " + a.Name
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := parse(req.Args)
			if err != nil {
				return nil, err
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			st := m.load()
			n := len(st.Shares)
			st.Shares = deleteShare(st.Shares, a.Name)
			if len(st.Shares) == n {
				return map[string]any{"ok": false, "problem": "there is no share called " + a.Name}, nil
			}
			if err := m.save(st); err != nil {
				return nil, err
			}
			problem, err := m.apply(ctx)
			if err != nil {
				problem = err.Error()
			}
			m.changed(ctx, "the share "+a.Name+" removed", req.Actor.User)
			return map[string]any{"ok": true, "problem": problem}, nil
		},
	})
}

func deleteShare(ss []nas.Share, name string) []nas.Share {
	out := []nas.Share{}
	for _, s := range ss {
		if !strings.EqualFold(s.Name, name) {
			out = append(out, s)
		}
	}
	return out
}

/* setShare checks a share and starts its job: the installer makes the
 * folder ready, then it is saved and Samba told. */
func (m *nasModule) setShare(a shareArgs, actor proto.Actor) (*Job, string) {
	in := m.cfg.Installer
	if in == nil {
		return nil, "the installer is not available"
	}
	sh := nas.Share{Name: a.Name, Path: a.Path, Comment: a.Comment, Access: a.Access}
	if err := nas.CheckShare(sh); err != nil {
		return nil, err.Error()
	}
	if miss := m.sambaMissing(); len(miss) > 0 {
		return nil, "shares need " + strings.Join(miss, ", ") + ", which " + map[bool]string{true: "is", false: "are"}[len(miss) == 1] +
			" not installed: install " + map[bool]string{true: "it", false: "them"}[len(miss) == 1] +
			" on the Modules page, on NAS's row, first"
	}
	if problem := m.clash(a); problem != "" {
		return nil, problem
	}
	x, ok, mounted := m.mountOf(a.Path)
	switch {
	case !ok:
		return nil, a.Path + " is not on a disk the panel mounts"
	case !mounted:
		return nil, "the disk " + x.Name + " is not mounted"
	}
	write := false
	for _, v := range a.Access {
		write = write || v == nas.Write
	}
	steps := []string{"Making " + a.Path + " ready to share", "Sharing it as " + a.Name}
	return in.startJobOf(Job{Module: NASModule, Disk: x.Name, Name: "the share " + a.Name, Action: "share",
		By: actor.User}, steps, func(run runner) string {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
		defer cancel()
		run.step(0, "running", "")
		owner, err := in.ops.Disk(ctx, installer.DiskRequest{Op: "folder", Path: a.Path, Write: write},
			func(line string) { run.detail(0, line) })
		if err != nil {
			run.step(0, "failed", err.Error())
			return err.Error()
		}
		run.step(0, "done", "")
		run.step(1, "running", "")
		sh.Owner = owner
		m.mu.Lock()
		// Asked again under the lock: another change may have come between.
		if problem := m.clashLocked(a); problem != "" {
			m.mu.Unlock()
			run.step(1, "failed", problem)
			return problem
		}
		st := m.load()
		if a.Was != "" {
			st.Shares = deleteShare(st.Shares, a.Was)
		}
		st.Shares = append(deleteShare(st.Shares, a.Name), sh)
		notes := ""
		err = m.save(st)
		/* Not Samba started for a module switched off meanwhile (review):
		 * saved, and applied when NAS is switched on. */
		if err == nil && (m.cfg.Gate == nil || m.cfg.Gate.Enabled(NASModule)) {
			notes, err = m.apply(ctx)
		}
		m.mu.Unlock()
		m.changed(ctx, "the share "+sh.Name+" saved", actor.User)
		if err != nil {
			run.step(1, "failed", err.Error())
			return err.Error()
		}
		// What could not be done for one account is said, and is not a failure.
		run.step(1, "done", notes)
		return ""
	})
}

// clash says why a share cannot be saved as asked, or "".
func (m *nasModule) clash(a shareArgs) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.clashLocked(a)
}

func (m *nasModule) clashLocked(a shareArgs) string {
	st := m.load()
	if a.Was != "" && len(deleteShare(st.Shares, a.Was)) == len(st.Shares) {
		return "there is no share called " + a.Was
	}
	for _, s := range st.Shares {
		if strings.EqualFold(s.Name, a.Name) && !strings.EqualFold(s.Name, a.Was) {
			return "a share is already called " + s.Name
		}
		if s.Path == a.Path && !strings.EqualFold(s.Name, a.Was) {
			return a.Path + " is already shared, as " + s.Name
		}
	}
	// Only accounts there are (review): a name given to nobody yet is somebody later.
	if known := m.logins().Accounts; len(known) > 0 {
		have := map[string]bool{}
		for _, k := range known {
			have[k] = true
		}
		for u := range a.Access {
			if !have[u] {
				return "there is no account called " + u
			}
		}
	}
	return ""
}
