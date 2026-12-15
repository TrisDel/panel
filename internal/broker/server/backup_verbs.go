package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log"
	"net"
	"os"
	"time"

	"panel/internal/backup"
	"panel/internal/broker/proto"
)

/* BackupConfig tells the verb where the privileged parts of a backup live.
 *
 * Every path comes from panel.conf through the broker's own reading of it,
 * not from the caller. A verb that took paths as arguments would be a verb
 * that reads any file on the appliance and returns it encrypted to whoever
 * asked -- which is an exfiltration primitive with a passphrase field.
 */
type BackupConfig struct {
	Version  string
	LanIface string
	// Roles, when set, is LanIface as it is now (1.97.0).
	Roles        *NetRoles
	Host         string
	PanelConf    string
	FirewallConf string
	FirewallDir  string
	DHCPDir      string
	WireGuardDir string
	WGIface      string
	// WGStateDir and SplitDir: the VPN's model and the split tunnel's list, carried since 1.203.0.
	WGStateDir   string
	SplitDir     string
	TLSCert      string
	TLSKey       string
	BlocklistDir string
	// RestoreDir holds the snapshot and marker for a pending restore.
	RestoreDir string
	/* Gate is which modules are on, for a backup to carry and a restore
	 * to compare (1.146.0, decision 225); Modules switches them after the
	 * restart, and back on an undo. */
	Gate    *ModuleGate
	Modules *RestoreModules
	Logger  *log.Logger
}

/* MinPassphrase is the shortest passphrase a backup may be sealed with.
 *
 * FOUR, lowered from twelve at 1.64.1 at the operator's request, and the
 * reasoning is recorded here rather than the number being quietly changed.
 *
 * What twelve was for: the archive holds the TOTP seeds and the WireGuard
 * private key, and this is the only thing in front of them. 600,000 PBKDF2
 * rounds makes each guess expensive, not impossible -- four characters is
 * at most a few million combinations, so a file in somebody else's hands
 * falls in hours to days rather than never.
 *
 * Why four is nevertheless a reasonable thing to allow: that arithmetic
 * only matters if the file leaves a trusted place. An archive that goes
 * from this appliance to a laptop and stays there is protected by the
 * laptop. The panel does not know which of those is happening and should
 * not pretend to -- the person downloading it does.
 *
 * So the bar is low enough to be usable and the WEAKNESS IS SHOWN rather
 * than the choice being taken away: the page warns on anything short, at
 * the moment of typing, saying what is in the file. A refusal teaches
 * people to pick the shortest thing that passes; a warning they can act on
 * is worth more than a rule they resent.
 *
 * Not zero, because an empty or one-character passphrase is indisting-
 * uishable from no encryption, and Seal already refuses the empty case.
 */
const MinPassphrase = 4

type backupArgs struct {
	/* IfChanged (1.183.0): the digest of the last backup sent to the NAS.
	 * The same contents now -- the time taken left out -- and nothing is
	 * sealed: {ok, same, digest}. */
	IfChanged string `json:"if_changed,omitempty"`
	/* Passphrase never appears in the audit trail. The verb's Detail
	 * returns a fixed sentence and ArgsHash is a hash, so the trail
	 * records that a backup was made and by whom, which is what it is
	 * for. */
	Passphrase string `json:"passphrase"`
	/* Accounts arrive from panel-api, which owns the database; the broker
	 * has no store. They travel DOWN into the root tier rather than the
	 * secrets travelling up, so that only ciphertext crosses back. */
	Accounts json.RawMessage `json:"accounts,omitempty"`
}

// RegisterBackupVerbs adds the backup verbs to the registry.
func RegisterBackupVerbs(reg *Registry, cfg BackupConfig) error {
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	/* Read-only, and only the places a backup comes from.
	 *
	 * The verb takes no paths from its caller precisely so this list can
	 * be exhaustive: what it may read is decided here, from panel.conf,
	 * rather than by whoever sends the request. */
	/* Restoring writes, so it needs its own list -- and the list mirrors
	 * exactly what ApplyRestore writes, not everything a backup reads.
	 *
	 * Narrower on purpose: a restore does not write the TLS key or the
	 * blocklist directory, so it must not be able to. The first version of
	 * this copied the read list and added write permission to all of it,
	 * which was both too wide and WRONG -- `c` means create, which
	 * Landlock accepts only on a directory, so `rwc` on panel.conf
	 * returned EINVAL and the broker refused to start at all. It failed
	 * closed, which is the right way round, and the smoke test caught it
	 * on the first run.
	 *
	 * Files get `rw`; directories get `rwc` because a restore may create a
	 * model file that was not there.
	 */
	writeNeeds := []UnveilPath{}
	if cfg.RestoreDir != "" {
		writeNeeds = append(writeNeeds, UnveilPath{Path: cfg.RestoreDir, Perms: "rwc"})
	}
	if cfg.PanelConf != "" {
		writeNeeds = append(writeNeeds, UnveilPath{Path: cfg.PanelConf, Perms: "rw"})
	}
	for _, d := range []string{cfg.FirewallDir, cfg.DHCPDir, cfg.WireGuardDir} {
		if d != "" {
			writeNeeds = append(writeNeeds, UnveilPath{Path: d, Perms: "rwc"})
		}
	}

	needs := []UnveilPath{}
	for _, p := range []string{
		cfg.PanelConf, cfg.FirewallDir, cfg.DHCPDir, cfg.WireGuardDir,
		cfg.TLSCert, cfg.TLSKey, cfg.BlocklistDir,
	} {
		if p != "" {
			needs = append(needs, UnveilPath{Path: p, Perms: "r"})
		}
	}

	/* Previewing a restore. READ-ONLY: it decrypts, compares and reports,
	 * and changes nothing on the machine.
	 *
	 * The archive and the passphrase are sent again for the apply rather
	 * than the broker holding the decrypted contents between the two
	 * calls. Caching plaintext of every secret on the appliance, in the
	 * root process, for however long somebody spends reading a preview, to
	 * save four tenths of a second of key derivation, is not a trade worth
	 * making.
	 */
	reg.Add(&Verb{
		Name:      "core.backup.preview",
		Sensitive: true, // carries the passphrase
		Needs:     needs,
		Module:    "core",
		Summary:   "Say what restoring a backup would change, without changing it.",
		Mutates:   false,
		Validate: func(args json.RawMessage) error {
			var a restoreArgs
			if err := json.Unmarshal(args, &a); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "the request could not be read")
			}
			if a.Archive == "" {
				return proto.Errorf(proto.CodeBadArgs, "no backup file was sent")
			}
			return nil
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a restoreArgs
			json.Unmarshal(req.Args, &a)

			sealed, err := base64.StdEncoding.DecodeString(a.Archive)
			if err != nil {
				return map[string]any{"ok": false,
					"problem": "the file did not arrive intact"}, nil
			}
			/* The header first, and reported even when the passphrase is
			 * wrong or absent: it says where the file came from and when,
			 * which is what somebody needs to know they have the right
			 * file before they go and find the passphrase for it. */
			h, err := backup.ReadHeader(sealed)
			if err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			out := map[string]any{
				"from": h.Host, "panel": h.Panel, "taken_at": h.CreatedAt,
			}
			if a.Passphrase == "" {
				/* Not an error. The page asks for the header first so it
				 * can show what the file is before demanding anything. */
				out["ok"] = false
				out["need_passphrase"] = true
				return out, nil
			}

			_, payload, err := backup.Open(sealed, a.Passphrase)
			if err != nil {
				out["ok"] = false
				out["problem"] = err.Error()
				return out, nil
			}
			contents, err := backup.Parse(payload)
			if err != nil {
				out["ok"] = false
				out["problem"] = err.Error()
				return out, nil
			}

			out["ok"] = true
			out["differences"] = backup.Compare(contents, backup.Machine{
				Panel:      cfg.Version,
				Host:       hostOf(cfg),
				Interfaces: interfaceNames(),
				LanIface:   backupLan(cfg),
				Accounts:   a.Accounts,
				Modules:    cfg.Gate.RestoreView(),
				LanChoice:  a.LanIface,
			})
			return out, nil
		},
	})

	rc := backup.RestoreConfig{WorkDir: cfg.RestoreDir}

	/* Applying a restore.
	 *
	 * The broker writes the FILES and hands the archive's accounts back up
	 * for panel-api to write, because that tier owns the database. The
	 * split is unavoidable; the SNAPSHOT is not split with it -- panel-api
	 * sends the accounts it is about to replace down, they are kept beside
	 * the file snapshot, and an undo hands them back. One directory, one
	 * marker, one description of what "before" was.
	 */
	reg.Add(&Verb{
		Name:      "core.backup.restore",
		Sensitive: true, // carries the passphrase
		Needs:     writeNeeds,
		Module:    "core",
		Summary:   "Restore this appliance's configuration from a backup.",
		Mutates:   true,
		Detail: func(args json.RawMessage) string {
			return "restored the configuration from a backup"
		},
		Validate: func(args json.RawMessage) error {
			var a restoreArgs
			if err := json.Unmarshal(args, &a); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "the request could not be read")
			}
			if a.Archive == "" || a.Passphrase == "" {
				return proto.Errorf(proto.CodeBadArgs,
					"a backup file and its passphrase are required")
			}
			if len(a.CurrentAccounts) == 0 {
				/* Without them an undo cannot put the accounts back, and a
				 * restore whose undo is incomplete is not one this should
				 * start. */
				return proto.Errorf(proto.CodeBadArgs,
					"the accounts to keep a copy of were not sent")
			}
			return nil
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a restoreArgs
			json.Unmarshal(req.Args, &a)

			sealed, err := base64.StdEncoding.DecodeString(a.Archive)
			if err != nil {
				return map[string]any{"ok": false,
					"problem": "the file did not arrive intact"}, nil
			}
			_, payload, err := backup.Open(sealed, a.Passphrase)
			if err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			contents, err := backup.Parse(payload)
			if err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}

			window := time.Duration(a.WindowSec) * time.Second
			if window <= 0 {
				window = 10 * time.Minute
			}
			st, err := backup.ApplyRestorePorts(contents, sourcesOf(cfg), rc,
				backup.Ports{Lan: a.LanIface, Wan: a.WanIface}, req.Actor.User, window,
				backup.NewModulePlan(contents, cfg.Gate.Choices(), a.LanIface))
			if err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			if err := backup.SaveAccountsSnapshot(rc, a.CurrentAccounts); err != nil {
				/* The files are already written and the accounts copy
				 * failed, so an undo would be incomplete. Undone here
				 * rather than left: a half-safe restore is the one state
				 * nobody can reason about later. */
				backup.UndoRestore(sourcesOf(cfg), rc)
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}

			cfg.Logger.Printf("restored configuration from a backup of %s "+
				"taken %s, by %s; wrote %v; awaiting confirmation until %s",
				contents.Host, contents.TakenAt.Format(time.RFC3339),
				req.Actor.User, st.Wrote, st.Deadline.Format(time.RFC3339))

			return map[string]any{
				"ok": true, "wrote": st.Wrote, "deadline": st.Deadline,
				/* Handed up for panel-api to write. It already holds
				 * account secrets -- it reads them to make a backup -- so
				 * this crosses to a tier that has them rather than one
				 * that does not. */
				"accounts": contents.Accounts,
			}, nil
		},
	})

	reg.Add(&Verb{
		Name:    "core.backup.restore.undo",
		Needs:   writeNeeds,
		Module:  "core",
		Summary: "Put back what was there before the restore.",
		Mutates: true,
		Detail:  func(args json.RawMessage) string { return "undid a restore" },
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			accounts, err := backup.LoadAccountsSnapshot(rc)
			if err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			/* Read BEFORE undoing the files: if the accounts cannot be
			 * recovered there is no point putting the files back, and
			 * stopping here leaves the machine in the one state that is
			 * at least consistent -- fully restored. */
			if err := backup.UndoRestore(sourcesOf(cfg), rc); err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			cfg.Logger.Printf("undid a restore, by %s", req.Actor.User)
			// The modules it switched go back now, not at the next start.
			cfg.Modules.Kick()
			return map[string]any{"ok": true, "accounts": json.RawMessage(accounts)}, nil
		},
	})

	reg.Add(&Verb{
		Name:    "core.backup.restore.confirm",
		Needs:   writeNeeds,
		Module:  "core",
		Summary: "Keep a restore, so nothing will undo it.",
		Mutates: true,
		Detail:  func(args json.RawMessage) string { return "kept a restore" },
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			if err := backup.ConfirmRestore(rc); err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			cfg.Logger.Printf("restore confirmed by %s", req.Actor.User)
			return map[string]any{"ok": true}, nil
		},
	})

	reg.Add(&Verb{
		Name:    "core.backup.restore.state",
		Needs:   needs,
		Module:  "core",
		Summary: "Whether a restore is waiting to be confirmed.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			st, err := backup.ReadRestoreState(rc)
			if err != nil {
				return map[string]any{"unavailable": err.Error()}, nil
			}
			/* The modules as the restore is switching them (1.146.0), also
			 * once it is kept or undone: switching takes a while. */
			out := map[string]any{"pending": nil}
			if mods := cfg.Modules.State(); mods != nil {
				out["modules"] = mods
			}
			if st != nil {
				out["pending"] = st
			}
			return out, nil
		},
	})

	reg.Add(&Verb{
		Name:      "core.backup.create",
		Sensitive: true, // carries the passphrase
		Needs:     needs,
		Module:    "core",
		Summary:   "Make an encrypted backup of this appliance's configuration.",
		Mutates:   false,
		Validate: func(args json.RawMessage) error {
			var a backupArgs
			if err := json.Unmarshal(args, &a); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "the request could not be read")
			}
			if len([]rune(a.Passphrase)) < MinPassphrase {
				return proto.Errorf(proto.CodeBadArgs,
					"the passphrase must be at least %d characters. The backup "+
						"contains this appliance's VPN key and the second-factor "+
						"seeds of every account, and there is no way to open it "+
						"without this passphrase", MinPassphrase)
			}
			/* Short but allowed. Logged, not refused -- so a backup sealed
			 * with something guessable leaves a trace on the machine it
			 * came from, which is the only record anybody will have if the
			 * file turns up somewhere it should not. */
			if len([]rune(a.Passphrase)) < 12 {
				cfg.Logger.Printf("WARNING: a backup is being sealed with a " +
					"short passphrase; it holds the VPN key and every " +
					"account's second-factor seed")
			}
			return nil
		},
		/* A fixed sentence, not the arguments. The audit trail records
		 * that somebody made a backup -- which is worth knowing, since a
		 * backup is a copy of every secret here -- and never what they
		 * sealed it with. */
		Detail: func(args json.RawMessage) string {
			return "made an encrypted backup of the configuration"
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a backupArgs
			json.Unmarshal(req.Args, &a)

			host := cfg.Host
			if host == "" {
				host, _ = os.Hostname()
			}

			// The same paths a restore writes (sourcesOf), and the household's files with them (1.203.0).
			contents, err := backup.Collect(sourcesOf(cfg), cfg.Version, host, a.Accounts)
			if err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			if cfg.Gate != nil {
				contents.Modules = cfg.Gate.Choices()
			} else {
				if contents.Missing == nil {
					contents.Missing = map[string]string{}
				}
				contents.Missing["which modules are on"] = "this panel has no module gate"
			}

			payload, err := contents.Payload()
			if err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			digest := contents.Digest()
			if a.IfChanged == digest { // a digest is never empty
				return map[string]any{"ok": true, "same": true, "digest": digest}, nil
			}
			sealed, err := backup.Seal(backup.Header{
				Panel: cfg.Version, Host: host, CreatedAt: contents.TakenAt,
			}, payload, a.Passphrase)
			if err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}

			/* Logged with what was NOT in it, because that is the half
			 * somebody needs to know and the half an archive cannot tell
			 * them later. A backup missing the VPN configuration looks
			 * exactly like a backup of a machine with no VPN. */
			if len(contents.Missing) > 0 {
				cfg.Logger.Printf("backup made by %s; could not read: %v",
					req.Actor.User, contents.Missing)
			} else {
				cfg.Logger.Printf("backup made by %s", req.Actor.User)
			}

			return map[string]any{
				"ok":       true,
				"filename": backup.Filename(host, contents.TakenAt),
				"size":     len(sealed),
				"missing":  contents.Missing,
				"digest":   digest,
				/* Base64 because this crosses a JSON protocol. The archive
				 * is already compressed and encrypted, so this is the only
				 * place its size grows -- by a third, on a file measured in
				 * tens of kilobytes. */
				"archive": base64.StdEncoding.EncodeToString(sealed),
			}, nil
		},
	})

	return nil
}

type restoreArgs struct {
	// Archive is the uploaded file, base64 over the JSON protocol.
	Archive    string `json:"archive"`
	Passphrase string `json:"passphrase,omitempty"`
	/* Accounts this machine has NOW, by username only.
	 *
	 * From panel-api, which owns the database. Usernames alone, because
	 * the preview only needs to say which accounts would be replaced and
	 * which removed -- sending hashes and seats of second factors up and
	 * down to answer that would be moving secrets for no reason.
	 */
	Accounts []string `json:"accounts,omitempty"`
	// LanIface answers the preview's question when the backup names an
	// interface this machine does not have.
	LanIface string `json:"lan_iface,omitempty"`
	// WanIface answers the same for the internet's port (1.203.0); backup.WanAuto leaves it to the route.
	WanIface string `json:"wan_iface,omitempty"`
	// CurrentAccounts are this machine's accounts in full, to keep a copy
	// of so an undo can put them back.
	CurrentAccounts json.RawMessage `json:"current_accounts,omitempty"`
	WindowSec       int             `json:"window_sec,omitempty"`
}

// sourcesOf is the one place the configured paths become a Sources, so the
// backup and the restore cannot disagree about what a backup contains.
func sourcesOf(cfg BackupConfig) backup.Sources {
	wg := ""
	if cfg.WireGuardDir != "" && cfg.WGIface != "" {
		wg = cfg.WireGuardDir + "/" + cfg.WGIface + ".conf"
	}
	fw := ""
	if cfg.FirewallDir != "" {
		fw = cfg.FirewallDir + "/model.json"
	}
	dhcp := ""
	if cfg.DHCPDir != "" {
		dhcp = cfg.DHCPDir + "/model.json"
	}
	// The household's and the devices' files (1.203.0).
	state := backup.StatePaths(backup.StateDirs{Firewall: cfg.FirewallDir, DHCP: cfg.DHCPDir, WG: cfg.WGStateDir, Split: cfg.SplitDir})
	return backup.Sources{
		PanelConf:     cfg.PanelConf,
		FirewallModel: fw,
		DHCPModel:     dhcp,
		WireGuardConf: wg,
		TLSCert:       cfg.TLSCert,
		TLSKey:        cfg.TLSKey,
		BlocklistDir:  cfg.BlocklistDir,
		State:         state,
	}
}

func hostOf(cfg BackupConfig) string {
	if cfg.Host != "" {
		return cfg.Host
	}
	h, _ := os.Hostname()
	return h
}

/* interfaceNames lists what this machine has, for the preview to offer as
 * answers when the backup names an interface that is not here.
 *
 * Loopback is left out: nobody serves a LAN on it, and offering it as a
 * choice is offering a wrong answer. Interfaces that are DOWN are kept --
 * a machine being restored may well have its LAN unplugged, and hiding the
 * right answer because a cable is out would be its own small cruelty.
 */
func interfaceNames() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []string
	for _, i := range ifaces {
		if i.Flags&net.FlagLoopback != 0 {
			continue
		}
		out = append(out, i.Name)
	}
	return out
}

// backupLan is the LAN port as it is now; see NetRoles.
func backupLan(cfg BackupConfig) string {
	if cfg.Roles != nil {
		return cfg.Roles.Lan()
	}
	return cfg.LanIface
}
