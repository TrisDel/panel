package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/devid"
	"panel/internal/dnsmasqconf"
	"panel/internal/unboundconf"
)

// DHCPConfig configures the dnsmasq verbs.
type DHCPConfig struct {
	// Gate says whether Router (and so DHCP) is on (1.96.0).
	Gate *ModuleGate
	// Roles, when set, is LanIface and LanAddr as they are now (1.97.0).
	Roles *NetRoles
	// Control, when given, is filled in so switching Router on can point
	// dnsmasq at a new LAN (1.97.0).
	Control *DHCPControl
	// ConfPath is the file dnsmasq reads. The panel owns it.
	ConfPath string
	/* BlocklistDir and LogFacility are facts about this machine, not
	 * settings (1.92.1): where the blocklist files are written (panel.conf
	 * `blocklist_dir`, the key the blocklist verbs use) and which log the
	 * panel reads statistics from. Put into every model over the
	 * caller's, like DeviceScript -- a model was a way to name any
	 * directory as conf-dir, or any file as dnsmasq's log. Empty means
	 * the dnsmasqconf defaults. */
	BlocklistDir string
	LogFacility  string
	// BlocklistFile is the servers-file dnsmasq reads the blocked names
	// from (1.126.0), the blocklist verbs' File. Empty means the default.
	BlocklistFile string
	// StateDir holds the previous configuration while a commit is
	// unconfirmed.
	StateDir string
	// ServiceCmd is how the daemon is restarted. A slice so a test can
	// point it somewhere harmless, and so a machine that does not use
	// systemd can be told what it does use.
	ServiceCmd []string
	// DnsmasqPath is the binary, used for --test.
	DnsmasqPath string

	/* CacheRR: this dnsmasq caches HTTPS and SVCB lookups (cache-rr,
	 * 2.90 and newer). RegisterDHCPVerbs asks the binary when the caller
	 * has not said (CacheRRKnown); tests say. */
	CacheRR      bool
	CacheRRKnown bool
	// EncryptedReady says whether encrypted DNS is installed (1.127.0); nil, no check.
	EncryptedReady func() bool
	// FastRetry: this dnsmasq takes fast-dns-retry (1.126.0); asked of
	// the binary unless FastRetryKnown.
	FastRetry      bool
	FastRetryKnown bool
	// LanIface and LanAddr seed the default configuration.
	LanIface string
	LanAddr  string
	// DeviceScript and DeviceScriptUser are what dnsmasq runs on each
	// lease so the panel can say what a device is (1.91.8). From
	// FindDeviceScript; empty when the script is not installed.
	DeviceScript     string
	DeviceScriptUser string
	// SelfNames are answered with the LAN interface's address: "panel"
	// and the hostname (1.91.15). From MachineNames.
	SelfNames []string
	// SeenDir is where that script writes; devid.DefaultSeenDir unless a
	// test says otherwise.
	SeenDir string
	Logger  *log.Logger
	Auditor *Auditor
}

/* RegisterDHCPVerbs adds the dnsmasq configuration verbs.
 *
 * # WHY A RESTART AND NOT A RELOAD
 *
 * dnsmasq takes SIGHUP, and it is tempting to use it: a reload keeps the
 * DNS cache and does not interrupt anything. But SIGHUP re-reads
 * /etc/hosts and the lease file and **not the configuration file** --
 * measured, not assumed: changing `server=` and sending SIGHUP left
 * dnsmasq still using the old upstream, and its own log went on reporting
 * the old one.
 *
 * So a configuration change means a restart. That drops the DNS cache and
 * briefly stops answering DHCP, which is a real cost and the reason this
 * goes through commit-confirm rather than being applied directly: a
 * configuration that stops dnsmasq starting takes the network's DHCP with
 * it, and the machine has to put the old one back by itself.
 *
 * # WHY VerifyCmd MATTERS HERE MORE THAN FOR THE FIREWALL
 *
 * `nft -f` either loads a ruleset or does not. A service restart returns
 * success as soon as the supervisor has been told, and the daemon can
 * exit a moment later -- which is exactly what dnsmasq does with a
 * configuration that passes `--test` and is still impossible to run
 * (bind-interfaces with bind-dynamic, a port already taken, an interface
 * that does not exist). VerifyCmd is what notices.
 */
func RegisterDHCPVerbs(reg *Registry, cfg DHCPConfig) error {
	bin := cfg.DnsmasqPath
	if bin == "" {
		bin = "dnsmasq"
	}
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	if !cfg.CacheRRKnown {
		cfg.CacheRR = dnsmasqCachesRR(bin)
		if !cfg.CacheRR {
			cfg.Logger.Printf("dnsmasq here is older than 2.90 (or did not say its version): " +
				"HTTPS and SVCB lookups are not cached")
		}
	}
	if !cfg.FastRetryKnown {
		cfg.FastRetry = dnsmasqTakes(bin, "--fast-dns-retry=500")
		if !cfg.FastRetry {
			cfg.Logger.Printf("dnsmasq here does not take fast-dns-retry: an upstream answer " +
				"that is lost waits for the device to ask again")
		}
	}
	/* No fallback here.
	 *
	 * This used to default to Alpine's `rc-service dnsmasq restart` when
	 * the caller passed nothing. That is a guess about the machine, and on a systemd
	 * box it is a guess that fails only when somebody changes a DHCP or DNS
	 * setting -- the change is written, the reload fails, and the running
	 * resolver keeps serving the old configuration while the page says the
	 * change was applied.
	 *
	 * panel-brokerd now detects the init and passes the right command; if
	 * it could not work one out it passes nothing, and nothing is what
	 * arrives here. The verbs below report that rather than substituting a
	 * command from another operating system.
	 */
	service := cfg.ServiceCmd

	mgr, err := NewCommitManager(CommitConfig{
		Name:     "dhcp",
		ConfPath: cfg.ConfPath,
		StateDir: cfg.StateDir,
		Logger:   cfg.Logger,
		Auditor:  cfg.Auditor,

		// --test takes the path being checked, appended by the manager.
		CheckCmd: []string{bin, "--test", "-C"},
		ApplyCmd: service,

		/* The daemon has to still be alive a moment later.
		 *
		 * A service restart succeeds when it has told the init,
		 * not when dnsmasq is serving. A config that passes --test and
		 * cannot actually run -- and there are several ways to write one
		 * -- exits after the restart reports success, leaving a LAN with
		 * no DHCP and a commit that looked fine.
		 */
		VerifyCmd: serviceTestCmd(bin, cfg.ConfPath),

		// Restoring the file is not enough; the daemon is running the bad
		// configuration until it is restarted again.
		RecoverCmd: service,
	})
	if err != nil {
		return err
	}

	/* Start dnsmasq, from the page that says it is not running.
	 *
	 * The DNS page reported "dnsmasq is not running" and offered nothing
	 * to do about it. The panel writes the whole configuration and could
	 * not turn the daemon on -- so a resolver stopped for any reason
	 * other than a failed commit could only be started over ssh, which on
	 * an appliance means not at all.
	 *
	 * Restart rather than start: starting something already
	 * running is a no-op that reports success, and somebody pressing this
	 * because a page says the service is down wants it running, not a
	 * report that nothing was done.
	 */
	reg.Add(&Verb{
		Name:    "dns.service.restart",
		Module:  "dns",
		AlsoFor: []string{"dhcp"},
		Summary: "Start or restart the resolver.",
		Mutates: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			/* Checked first, because a configuration that will not load is
			 * the usual reason it is not running -- and the init would
			 * report failure without saying which line is wrong, where
			 * --test names it. */
			if out, err := exec.CommandContext(ctx, bin, "--test", "-C", cfg.ConfPath).
				CombinedOutput(); err != nil {
				return map[string]any{"ok": false,
					"problem": "the configuration will not load: " +
						strings.TrimSpace(string(out))}, nil
			}

			/* Declined, not assumed. With no command this would have
			 * indexed an empty slice and taken the broker down; before
			 * that it substituted Alpine's rc-service, which on systemd fails
			 * silently in the worst place. Saying so is the only honest
			 * option left. */
			if len(service) == 0 {
				return map[string]any{"ok": false,
					"problem": "this panel was not told how to restart the " +
						"resolver, and could not work it out from the system; " +
						"set dnsmasq_restart in panel.conf"}, nil
			}
			c := exec.CommandContext(ctx, service[0], service[1:]...)
			if out, err := c.CombinedOutput(); err != nil {
				msg := strings.TrimSpace(string(out))
				if msg == "" {
					msg = err.Error()
				}
				return map[string]any{"ok": false, "problem": msg}, nil
			}
			cfg.Logger.Printf("resolver restarted by %s", req.Actor.User)
			return map[string]any{"ok": true}, nil
		},
	})

	registerCommitVerbs(reg, commitVerbs{
		Hold: func() string {
			if cfg.Control != nil && cfg.Control.Hold != nil {
				return cfg.Control.Hold()
			}
			return ""
		},
		/* From the model, never the caller's text (1.92.1): see
		 * commitVerbs.Render for the dhcp-script= that this closes. */
		Render: func(ctx context.Context, req proto.Request) (rendered, error) {
			var a struct {
				Model json.RawMessage `json:"model"`
			}
			json.Unmarshal(req.Args, &a)
			r, _, err := renderDNSModel(a.Model, cfg)
			return r, err
		},
		Module:  "dns",
		Prefix:  "dns.conf",
		Subject: "the DHCP and DNS configuration",
		Manager: mgr,
		/* The DHCP module edits this subject too.
		 *
		 * One dnsmasq configuration holds both the resolver's settings
		 * and the address pool, so the DHCP page commits `dns.conf.*`
		 * -- which it had been doing through the uid hole rather than by
		 * declaration. Narrowing callers to one module each exposed it
		 * immediately: three smoke assertions failed the moment the
		 * boundary became real.
		 *
		 * Declared here, which is what AlsoFor is for: the one legitimate
		 * cross-module grant, written down rather than resting on all six
		 * modules sharing a uid.
		 *
		 * And the core (1.180.0): approving another panel's request for a
		 * fixed address makes the reservation, as the DHCP page would --
		 * and the band asks to keep it as for any other.
		 */
		AlsoFor: []string{"dhcp", "core"},
	})

	/* Render, on this side, for the same reason the firewall does it:
	 * dnsmasqconf's validation is what decides whether a configuration is
	 * installable, and a browser sending text would make that advisory. */
	reg.Add(&Verb{
		Name:    "dns.conf.render",
		Module:  "dns",
		AlsoFor: []string{"dhcp", "core"},
		Summary: "Turn a DHCP model into a dnsmasq configuration, without installing it.",
		Mutates: false,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			r, c, err := renderDNSModel(req.Args, cfg)
			if err != nil {
				return nil, err
			}
			if len(r.Problems) > 0 {
				// Not an error: a half-filled form is an ordinary state and
				// the caller wants the reasons.
				return map[string]any{"ok": false, "problems": r.Problems}, nil
			}
			return map[string]any{"ok": true, "body": r.Body, "model": c}, nil
		},
	})

	// The stored model, which is what a page edits.
	reg.Add(&Verb{
		Name:       "dns.conf.model",
		Module:     "dns",
		AlsoFor:    []string{"dhcp", "core"},
		Summary:    "The DHCP and DNS settings as the panel stores them.",
		Mutates:    false,
		HighVolume: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			body, err := os.ReadFile(mgr.ModelPath())
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					return map[string]any{"model": nil}, nil
				}
				return nil, err
			}
			var c dnsmasqconf.Config
			if err := json.Unmarshal(body, &c); err != nil {
				return map[string]any{
					"unavailable": "the stored configuration could not be read: " + err.Error(),
				}, nil
			}
			/* no_lan travels with the model because the page cannot work
			 * it out for itself. An upgrade from before 0.1.29 leaves
			 * `lan_iface` absent from panel.conf, and the whole fault is
			 * that nothing anywhere says so: DHCP stops, the firewall
			 * silently omits five rules, and the page goes on showing a
			 * stored model that looks entirely normal. Only the broker
			 * reads panel.conf, so only the broker can report it. */
			return map[string]any{"model": c, "no_lan": cfg.lan() == ""}, nil
		},
	})

	// What a fresh appliance should run, for a machine with no stored
	// model yet.
	reg.Add(&Verb{
		Name:   "dns.conf.default",
		Module: "dns",
		// The DHCP page opens its editor on these when nothing is stored
		// yet -- see the note on AlsoFor above.
		AlsoFor: []string{"dhcp", "core"},
		Summary: "The DHCP and DNS settings a fresh appliance starts from.",
		Mutates: false,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return map[string]any{
				"model": dnsmasqconf.Default(cfg.lan(), cfg.lanAddr()),
			}, nil
		},
	})

	if cfg.Control == nil {
		cfg.Control = &DHCPControl{}
	}
	cfg.Control.mgr, cfg.Control.bin, cfg.Control.cfg = mgr, bin, cfg
	ctl := cfg.Control
	/* Lookups logged for today, from now on, or not (1.158.0, decision
	 * 255): the DNS page's "Log for today only", "Log from now on", "Stop
	 * logging". For whoever may change the DNS settings. */
	reg.Add(&Verb{
		Name: "dns.querylog.set", Module: "dns", Mutates: true,
		Summary: "Log every lookup for today only, from now on, or not.",
		Validate: func(args json.RawMessage) error {
			_, err := queryLogMode(args)
			return err
		},
		Detail: func(args json.RawMessage) string {
			m, _ := queryLogMode(args)
			return map[string]string{"today": "lookups logged for today only", "on": "lookups logged from now on", "off": "lookups no longer logged"}[m]
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			mode, err := queryLogMode(req.Args)
			if err != nil {
				return nil, err
			}
			if err := ctl.SetQueryLog(mode); err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	})
	/* Router off (1.96.0): dnsmasq is stopped and kept from starting,
	 * and nothing here writes or starts it. */
	if cfg.Gate != nil && !cfg.Gate.Enabled("dhcp") {
		cfg.Logger.Printf("Router is off; dnsmasq is left stopped")
		return nil
	}
	if err := ensureDnsmasqConf(mgr, bin, cfg); err != nil {
		// Logged, not fatal, for the same reason as the firewall's: a
		// broker that refuses to start because it could not write a
		// default config leaves a machine with no panel at all.
		cfg.Logger.Printf("WARNING: could not establish the dnsmasq configuration: %v", err)
	}
	ensureDnsmasqRunning(cfg)

	return nil
}

/* ensureDnsmasqConf makes the panel's dnsmasq settings file (since 1.106.0
 * /etc/dnsmasq.d/panel.conf; /etc/dnsmasq.conf before) what the stored model says, at
 * every start, and restarts dnsmasq when it had to change it.
 *
 * # REVERSED AT 1.91.3
 *
 * This used to be deliberately cautious. It wrote a configuration only when
 * there was no file at all, and otherwise left the file alone and logged a
 * NOTE, on the reasoning that dnsmasq "may be serving a hand-written
 * configuration that works" and restarting it at startup to install
 * something the panel guessed at was not the panel's call.
 *
 * On Debian that reasoning produced a machine that did not work. The dnsmasq
 * package ships its own /etc/dnsmasq.conf -- every line a comment -- so the
 * file always existed, the panel never wrote its own, and a freshly
 * installed appliance ran dnsmasq with NO configuration: no DHCP on the LAN,
 * no upstream servers (so, with resolv.conf pointing at 127.0.0.1, it asked
 * itself), and no log-facility, so the DNS page could not read its figures.
 * Meanwhile the DHCP page showed the pool the panel had recorded as a
 * "stand-in", so everything looked configured. Seen on the operator's
 * installed VM at 1.91.2; both hand-steps of the earlier Debian install
 * (create /var/log/dnsmasq.log, set forwarders) were this one fault.
 *
 * The decision that stands is the older one: the panel's word is final. It
 * does not adopt a configuration written by hand. So now:
 *
 *   - a file the panel did not write is copied aside ONCE, to
 *     <conf>.before-panel, and replaced;
 *   - a file an older panel wrote that no longer matches the model is
 *     re-rendered -- the firewall has done the same since it learnt that a
 *     rendered file is derived and goes stale;
 *   - the candidate is checked with `dnsmasq --test` BEFORE it is installed,
 *     and if the restart then fails the previous file is put back and
 *     dnsmasq restarted on it, so a bad render cannot take DHCP down;
 *   - nothing is restarted when the file already matches, which after the
 *     first start is every start.
 *
 * The one case left alone: a change awaiting confirmation. The model is only
 * written on confirm, so during the window the FILE is newer than the model,
 * and re-rendering from the model would quietly undo the change being
 * tried.
 */
func ensureDnsmasqConf(mgr *CommitManager, bin string, cfg DHCPConfig) error {
	if _, err := os.Stat(mgr.pendingPath()); err == nil {
		cfg.Logger.Printf("a DHCP/DNS change is awaiting confirmation; %s is "+
			"left as it is until that is settled", cfg.ConfPath)
		return nil
	}

	model, save, err := dnsmasqModel(mgr, cfg)
	if err != nil {
		return err
	}
	if model == nil {
		// A stored model that could not be parsed. dns.conf.model reports
		// it; overwriting somebody's settings because they could not be
		// read is worse than saying so.
		return nil
	}
	if ownBrokerFields(model, cfg) {
		save = true
	}
	if model.DeviceScript != "" {
		ensureSeenDir(cfg)
	}

	/* The blocklist directory has to exist before the config names it:
	 * dnsmasq refuses to start when conf-dir points at a missing
	 * directory, and `--test` below would refuse the candidate for it. */
	if model.BlocklistDir != "" {
		if err := os.MkdirAll(model.BlocklistDir, 0o755); err != nil {
			cfg.Logger.Printf("WARNING: could not create %s: %v", model.BlocklistDir, err)
		}
	}

	if save {
		b, err := json.Marshal(model)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(mgr.ModelPath()), 0o700); err != nil {
			return err
		}
		if err := installFile(mgr.ModelPath(), b, 0o600); err != nil {
			return err
		}
	}

	return reconcileDnsmasqConf(model, bin, cfg)
}

/* dnsmasqModel is the model the file should be rendered from: the stored
 * one, completed if it is missing a field the panel always sets, or the
 * defaults when nothing is stored. `save` says whether it differs from what
 * is on disk.
 *
 * nil, false, nil means a stored model exists and could not be parsed.
 */
func dnsmasqModel(mgr *CommitManager, cfg DHCPConfig) (*dnsmasqconf.Config, bool, error) {
	stored, err := os.ReadFile(mgr.ModelPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}

	if err == nil {
		var c dnsmasqconf.Config
		if err := json.Unmarshal(stored, &c); err != nil {
			cfg.Logger.Printf("WARNING: the stored DHCP/DNS settings could not be "+
				"read (%v); %s is left as it is", err, cfg.ConfPath)
			return nil, false, nil
		}
		/* Fields the panel always sets, checked one at a time.
		 *
		 * The pool (1.13.1), the blocklist directory (1.20.0) and the log
		 * file (1.56.5) were each forgotten by a list that named only the
		 * field in front of it. TestEveryDefaultedFieldIsClassified forces
		 * the decision for any new field. Only fields the panel ALWAYS sets
		 * belong here: an empty upstream list or no static leases are
		 * choices, and "repairing" them would overrule somebody on every
		 * start.
		 */
		var missing []string
		if c.DHCPFrom == "" || c.DHCPTo == "" {
			missing = append(missing, "an address pool")
		}
		if c.BlocklistDir == "" {
			missing = append(missing, "a blocklist directory")
		}
		if c.BlocklistFile == "" {
			missing = append(missing, "a file for the blocked names")
		}
		if c.Interface == "" {
			missing = append(missing, "an interface to serve")
		}
		if c.LogFacility == "" {
			missing = append(missing, "a log file to read statistics from")
		}
		if len(missing) == 0 {
			return &c, false, nil
		}
		def, err := defaultDnsmasqModel(cfg)
		if err != nil {
			return nil, false, fmt.Errorf("the stored DHCP settings are missing %s, "+
				"and %w", strings.Join(missing, " and "), err)
		}
		cfg.Logger.Printf("the stored DHCP settings are missing %s; "+
			"completing them from the defaults", strings.Join(missing, " and "))
		/* Gaps only: every field somebody may have set is kept, which is
		 * what makes this a repair rather than a reset. */
		if c.DHCPFrom == "" || c.DHCPTo == "" {
			c.DHCPFrom, c.DHCPTo = def.DHCPFrom, def.DHCPTo
		}
		if c.BlocklistDir == "" {
			c.BlocklistDir = def.BlocklistDir
		}
		if c.BlocklistFile == "" {
			c.BlocklistFile = def.BlocklistFile
		}
		if c.Interface == "" {
			c.Interface = def.Interface
		}
		if c.LogFacility == "" {
			c.LogFacility = def.LogFacility
		}
		if c.LeaseHours == 0 {
			c.LeaseHours = def.LeaseHours
		}
		if c.Version == 0 {
			c.Version = dnsmasqconf.Version
		}
		return &c, true, nil
	}

	def, err := defaultDnsmasqModel(cfg)
	if err != nil {
		return nil, false, err
	}
	cfg.Logger.Printf("no DHCP/DNS settings were stored; starting from the defaults "+
		"(serving %s, pool %s-%s)", def.Interface, def.DHCPFrom, def.DHCPTo)
	return def, true, nil
}

/* ownBrokerFields puts the broker's own answer in the two fields that name
 * the lease script, whatever the model said, and reports a change.
 *
 * They are not settings. dnsmasq EXECUTES dhcp-script, as root unless
 * dhcp-scriptuser says otherwise, so a model that could choose the path
 * would let anybody allowed to edit DHCP run a program of their choice as
 * root. The broker knows where it installed the script and which account
 * exists; nobody else gets a say, and this runs on every render and every
 * start so a model carrying other values -- from a page, from an older
 * release, from a file somebody edited -- is corrected rather than obeyed.
 */
func ownBrokerFields(c *dnsmasqconf.Config, cfg DHCPConfig) bool {
	// A fact about the binary, never stored, so not a change to save.
	c.CacheRR = cfg.CacheRR
	c.FastRetry = cfg.FastRetry
	// Behind Unbound, on its own port (1.201.0): the resolver's to say, never stored.
	c.BackPort = 0
	if BehindUnbound() {
		c.BackPort = unboundconf.BackPort
	}
	changed := false
	blocklists, logFile, blockFile := brokerPaths(cfg)
	if c.BlocklistDir != blocklists || c.LogFacility != logFile || c.BlocklistFile != blockFile {
		c.BlocklistDir, c.LogFacility, c.BlocklistFile = blocklists, logFile, blockFile
		changed = true
	}
	return ownIdentityFields(c, cfg) || changed
}

/* dnsmasqCachesRR asks the binary its version: cache-rr is 2.90's. An
 * answer that cannot be read is "no" -- an unknown directive would make
 * dnsmasq refuse the whole configuration. */
func dnsmasqCachesRR(bin string) bool {
	out, err := exec.Command(bin, "--version").Output()
	if err != nil {
		return false
	}
	return dnsmasqAtLeast(string(out), 2, 90)
}

/* dnsmasqTakes asks the binary whether it accepts an option, by its own
 * syntax check -- surer than a version number for when it arrived. */
func dnsmasqTakes(bin, option string) bool {
	return exec.Command(bin, "--test", "--conf-file=/dev/null", option).Run() == nil
}

var dnsmasqVersionRE = regexp.MustCompile(`(?i)dnsmasq version (\d+)\.(\d+)`)

func dnsmasqAtLeast(versionOut string, major, minor int) bool {
	m := dnsmasqVersionRE.FindStringSubmatch(versionOut)
	if m == nil {
		return false
	}
	maj, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	return maj > major || (maj == major && mi >= minor)
}

// brokerPaths are the paths the broker puts into every model.
func brokerPaths(cfg DHCPConfig) (blocklists, logFile, blockFile string) {
	def := dnsmasqconf.Default("", "")
	blocklists, logFile, blockFile = cfg.BlocklistDir, cfg.LogFacility, cfg.BlocklistFile
	if blocklists == "" {
		blocklists = def.BlocklistDir
	}
	if logFile == "" {
		logFile = def.LogFacility
	}
	if blockFile == "" {
		blockFile = def.BlocklistFile
	}
	return blocklists, logFile, blockFile
}

// ownIdentityFields is ownBrokerFields' older half: the lease script and
// the machine's own names.
func ownIdentityFields(c *dnsmasqconf.Config, cfg DHCPConfig) bool {
	/* And the machine's own names (1.91.15), for the same reason in a
	 * milder form: they are facts about this machine the broker knows,
	 * not settings, and a model carrying a stale hostname should be
	 * corrected rather than obeyed. */
	if c.DeviceScript == cfg.DeviceScript && c.DeviceScriptUser == cfg.DeviceScriptUser &&
		strings.Join(c.SelfNames, ",") == strings.Join(cfg.SelfNames, ",") {
		return false
	}
	c.DeviceScript, c.DeviceScriptUser = cfg.DeviceScript, cfg.DeviceScriptUser
	c.SelfNames = append([]string(nil), cfg.SelfNames...)
	return true
}

/* MachineNames are the names this machine answers to on the LAN: "panel",
 * so a browser can be pointed at https://panel whatever the subnet, and the
 * machine's own hostname (its first label, lower-cased), which stock Debian
 * would otherwise serve as 127.0.1.1 out of /etc/hosts. Invalid or duplicate
 * names are dropped rather than rendered. */
func MachineNames(hostname string) []string {
	names := []string{"panel"}
	h := strings.ToLower(strings.SplitN(strings.TrimSpace(hostname), ".", 2)[0])
	if h != "" && h != "panel" && h != "localhost" && dnsmasqconf.ValidName(h) {
		names = append(names, h)
	}
	return names
}

/* FindDeviceScript says whether panel-dhcp-device is installed in sbinDir,
 * and which account it should run as.
 *
 * Installed means a regular, executable file: the release ships it beside
 * the binaries. A development build has no such file, and then nothing is
 * rendered -- dnsmasq runs exactly as it did before 1.91.8.
 *
 * The account is dnsmasq's own, only if it exists. dnsmasq refuses to
 * START when dhcp-scriptuser names an unknown account ("unknown user or
 * group", measured against 2.91), and --test does not catch it, so naming
 * one that is not there would take the LAN's DHCP down to label devices.
 */
func FindDeviceScript(sbinDir string) (script, account string) {
	p := filepath.Join(sbinDir, "panel-dhcp-device")
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
		return "", ""
	}
	if _, err := user.Lookup("dnsmasq"); err == nil {
		account = "dnsmasq"
	}
	return p, account
}

/* ensureSeenDir makes the directory the script writes to, owned by the
 * account it runs as. /var/lib/misc is root's; the script cannot make it
 * for itself, and without it the script records nothing (and says
 * nothing -- a lease script has nobody to say it to). */
func ensureSeenDir(cfg DHCPConfig) {
	dir := cfg.SeenDir
	if dir == "" {
		dir = devid.DefaultSeenDir
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		cfg.Logger.Printf("WARNING: could not create %s, so devices will not "+
			"be recognised: %v", dir, err)
		return
	}
	if cfg.DeviceScriptUser == "" {
		return
	}
	u, err := user.Lookup(cfg.DeviceScriptUser)
	if err != nil {
		return
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	if err := os.Chown(dir, uid, gid); err != nil { // pledge-ok: at registration, before the sandbox
		cfg.Logger.Printf("WARNING: could not give %s to %s, so devices will "+
			"not be recognised: %v", dir, cfg.DeviceScriptUser, err)
	}
}

// defaultDnsmasqModel is what a fresh appliance serves, or why there is no
// safe answer.
func defaultDnsmasqModel(cfg DHCPConfig) (*dnsmasqconf.Config, error) {
	if cfg.lan() == "" {
		/* Without a LAN interface the default would serve DHCP on whichever
		 * interface dnsmasq picks, which on an appliance means the uplink.
		 * When the machine does not know which side is which, doing nothing
		 * is the only safe answer -- the same as the firewall's (1.2.2). */
		return nil, errors.New("lan_iface is not set, so there is no safe default to write")
	}
	/* The LAN address, from the interface if configuration did not say:
	 * the appliance knows what it holds, and a file repeating it is a fact
	 * that can disagree with the machine (1.12.0). */
	lanAddr := cfg.lanAddr()
	if lanAddr == "" {
		lanAddr = addrOfInterface(cfg.lan())
		if lanAddr != "" {
			cfg.Logger.Printf("lan_addr is not set; using %s from %s", lanAddr, cfg.lan())
		}
	}
	if lanAddr == "" {
		return nil, fmt.Errorf("no address on %s, so there is no pool to derive", cfg.lan())
	}
	return dnsmasqconf.Default(cfg.lan(), lanAddr), nil
}

// panelRenderMark is the first line of every configuration the panel
// renders (dnsmasqconf.Config.Render). A file without it was written by
// somebody else -- on Debian, by the dnsmasq package.
const panelRenderMark = "# generated by the panel"

/* reconcileDnsmasqConf installs the model's rendering if the file on disk
 * says something different, and restarts dnsmasq so it is in effect.
 */
func reconcileDnsmasqConf(model *dnsmasqconf.Config, bin string, cfg DHCPConfig) error {
	want, err := model.Render(time.Now())
	if err != nil {
		return fmt.Errorf("rendering the DHCP/DNS configuration: %w", err)
	}

	onDisk, err := os.ReadFile(cfg.ConfPath)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	/* Compared on directives: the header carries a timestamp, and a
	 * difference in comments is not one dnsmasq can see. */
	if exists && sameIgnoringComments(string(onDisk), want) {
		return nil
	}

	var why string
	foreign := exists && !strings.Contains(string(onDisk), panelRenderMark)
	switch {
	case !exists:
		why = "there was none"
	case foreign:
		why = "the one there was not written by the panel"
	default:
		why = "it no longer matched the stored settings"
	}

	/* Checked BEFORE it replaces anything. A candidate dnsmasq refuses is
	 * reported and not installed: the file there, whatever it is, is at
	 * least one dnsmasq was already running. */
	if err := os.MkdirAll(filepath.Dir(cfg.ConfPath), 0o755); err != nil {
		return err
	}
	/* Not beside the live file (1.106.0): in /etc/dnsmasq.d every file is
	 * dnsmasq's configuration, and the restart below would read this one
	 * too, twice over. */
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return err
	}
	candidate := filepath.Join(cfg.StateDir, "candidate.conf")
	if err := os.WriteFile(candidate, []byte(want), 0o644); err != nil {
		return err
	}
	defer os.Remove(candidate)
	if out, err := runStartupCmd([]string{bin, "--test", "-C", candidate}); err != nil {
		cfg.Logger.Printf("WARNING: %s was not replaced (%s): dnsmasq refuses the "+
			"configuration the stored settings produce: %s", cfg.ConfPath, why, out)
		return nil
	}

	/* The distribution's file is kept, once. Not overwritten by a later
	 * start, so it is always the ORIGINAL somebody may want back -- not
	 * whatever the panel wrote last. */
	if foreign {
		/* Beside dnsmasq's own file, where somebody looks for it; in the
		 * state directory for a file in /etc/dnsmasq.d (1.106.0), where
		 * dnsmasq would read it as configuration. */
		backup := cfg.ConfPath + ".before-panel"
		if filepath.Base(cfg.ConfPath) != "dnsmasq.conf" {
			backup = filepath.Join(cfg.StateDir, filepath.Base(cfg.ConfPath)+".before-panel")
		}
		if _, err := os.Stat(backup); errors.Is(err, os.ErrNotExist) {
			if err := installFile(backup, onDisk, 0o644); err != nil {
				return fmt.Errorf("keeping a copy of %s: %w", cfg.ConfPath, err)
			}
			cfg.Logger.Printf("kept the previous %s as %s", cfg.ConfPath, backup)
		}
	}

	if err := installFile(cfg.ConfPath, []byte(want), 0o644); err != nil {
		return err
	}

	if len(cfg.ServiceCmd) == 0 {
		cfg.Logger.Printf("wrote %s because %s; dnsmasq was NOT restarted -- this "+
			"panel was not told how, so set dnsmasq_restart in panel.conf", cfg.ConfPath, why)
		return nil
	}
	out, err := runStartupCmd(cfg.ServiceCmd)
	if err == nil {
		cfg.Logger.Printf("wrote %s because %s, and restarted dnsmasq", cfg.ConfPath, why)
		return nil
	}

	/* It passed --test and still would not run: a port already taken, an
	 * interface that is not there. Put back what was running before, so the
	 * network keeps whatever DHCP it had. */
	if exists {
		if perr := installFile(cfg.ConfPath, onDisk, 0o644); perr != nil {
			cfg.Logger.Printf("WARNING: could not put back the previous %s: %v", cfg.ConfPath, perr)
		}
	} else {
		os.Remove(cfg.ConfPath)
	}
	_, _ = runStartupCmd(cfg.ServiceCmd)
	return fmt.Errorf("dnsmasq would not restart on the configuration the stored "+
		"settings produce, so the previous %s was put back: %s", cfg.ConfPath, out)
}

/* ensureDnsmasqRunning starts dnsmasq if it is not running when the broker
 * starts.
 *
 * The DNS page has offered "start it" for a stopped resolver since 1.31.2,
 * and on the first installed appliance somebody had to press it: dnsmasq
 * failed at boot (the LAN interface did not exist yet -- fixed in the
 * renderer at 1.91.4) and nothing else was going to try again. The page
 * held every fact needed and handed the reader a task. The broker starts
 * after dnsmasq's own unit has had its turn, so this is the second attempt
 * the boot never made.
 *
 * It starts a daemon that is DOWN; it never restarts one that is up. A
 * running dnsmasq is left exactly as it is.
 */
func ensureDnsmasqRunning(cfg DHCPConfig) {
	if dnsmasqRunning() {
		return
	}
	if len(cfg.ServiceCmd) == 0 {
		cfg.Logger.Printf("WARNING: dnsmasq is not running, and this panel was not told " +
			"how to start it (dnsmasq_restart in panel.conf)")
		return
	}
	if out, err := runStartupCmd(cfg.ServiceCmd); err != nil {
		cfg.Logger.Printf("WARNING: dnsmasq was not running and would not start: %s", out)
		return
	}
	if dnsmasqRunning() {
		cfg.Logger.Printf("dnsmasq was not running; started it")
	} else {
		cfg.Logger.Printf("WARNING: dnsmasq was not running; the start command " +
			"succeeded and it is still not running")
	}
}

/* dnsmasqRunning says whether a dnsmasq process exists, read from /proc the
 * way the DNS module finds it -- no pid file, because not every init leaves
 * one where a third party can read it. A variable so a test does not depend
 * on the dnsmasq of the machine running it. */
var dnsmasqRunning = func() bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.Name()[0] < '0' || e.Name()[0] > '9' {
			continue
		}
		comm, err := os.ReadFile("/proc/" + e.Name() + "/comm")
		if err == nil && strings.TrimSpace(string(comm)) == "dnsmasq" {
			return true
		}
	}
	return false
}

/* runStartupCmd runs one command with a time limit and returns its output
 * on one line. A variable so a test can see the commands without running
 * them; nothing else replaces it. */
var runStartupCmd = func(argv []string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
	msg := strings.Join(strings.Fields(string(out)), " ")
	if err != nil && msg == "" {
		msg = err.Error()
	}
	return msg, err
}

/* addrOfInterface returns the first IPv4 address on an interface, or "".
 *
 * Read from the kernel rather than from configuration: the appliance holds
 * this address, so asking it cannot disagree with reality the way a
 * configuration file can. Used only to seed the default DHCP pool, so an
 * interface with several addresses can reasonably take the first -- the
 * pool is a starting point somebody edits, not a decision.
 */
func addrOfInterface(name string) string {
	if name == "" {
		return ""
	}
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return ""
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		if v4 := ipnet.IP.To4(); v4 != nil {
			return v4.String()
		}
	}
	return ""
}

// sameIgnoringComments compares two rendered configurations by their
// directives alone. The renderer writes a generated-at header and explanatory
// comments, and a difference in those is not a difference dnsmasq can see.
func sameIgnoringComments(a, b string) bool {
	return strings.Join(directivesOf(a), "\n") == strings.Join(directivesOf(b), "\n")
}

func directivesOf(body string) []string {
	var out []string
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	return out
}

/* renderDNSModel is dns.conf.render's work, and what dns.conf.check and
 * dns.conf.commit install (1.92.1): the model validated, the broker's own
 * fields put in over the caller's, rendered here. */
func renderDNSModel(raw json.RawMessage, cfg DHCPConfig) (rendered, dnsmasqconf.Config, error) {
	var c dnsmasqconf.Config
	if len(raw) == 0 || string(raw) == "null" {
		return rendered{Problems: []string{"no model was sent; the panel renders the configuration from it"}}, c, nil
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return rendered{}, c, proto.Errorf(proto.CodeBadArgs, "args must be a DHCP model")
	}
	// Never the caller's: a path dnsmasq executes is not a setting.
	ownBrokerFields(&c, cfg)
	/* Encrypted only once it is installed (1.127.0): switched on before,
	 * every lookup would wait for the fallback to be put in. */
	if c.Encrypted && cfg.EncryptedReady != nil && !cfg.EncryptedReady() {
		return rendered{Problems: []string{"encrypted DNS is not installed yet: install it first, from the settings"}}, c, nil
	}
	if problems := c.Validate(); len(problems) > 0 {
		msgs := make([]string, 0, len(problems))
		for _, p := range problems {
			msgs = append(msgs, p.Error())
		}
		return rendered{Problems: msgs}, c, nil
	}
	/* The blocklist directory has to exist before the config
	 * naming it is installed.
	 *
	 * `conf-dir` pointing at a missing directory makes dnsmasq
	 * refuse to start outright -- not ignore it, refuse -- so a
	 * commit would take DHCP and DNS down together. Found because
	 * a test rendered a default config in an environment without
	 * the directory and dnsmasq said so.
	 *
	 * Created here rather than validated, because the answer to
	 * "it is missing" is always to make it: it holds generated
	 * files and an empty one is a machine with no blocklists,
	 * which is a fine state.
	 */
	if c.BlocklistDir != "" {
		if err := os.MkdirAll(c.BlocklistDir, 0o755); err != nil {
			return rendered{Problems: []string{
				"the blocklist directory could not be created: " + err.Error()}}, c, nil
		}
	}
	body, err := c.Render(time.Now())
	if err != nil {
		return rendered{Problems: []string{err.Error()}}, c, nil
	}
	model, _ := json.Marshal(c)
	return rendered{Body: body, Model: model}, c, nil
}

// lan and lanAddr are the roles as they are now; see NetRoles.
func (cfg DHCPConfig) lan() string {
	if cfg.Roles != nil {
		return cfg.Roles.Lan()
	}
	return cfg.LanIface
}

func (cfg DHCPConfig) lanAddr() string {
	if cfg.Roles != nil {
		return cfg.Roles.LanAddr()
	}
	return cfg.LanAddr
}

/* DHCPControl lets switching Router on point dnsmasq at the LAN it chose
 * (1.97.0): the stored settings name the interface and the addresses of
 * the LAN they were made for, and nothing else rewrites them. */
type DHCPControl struct {
	/* Hold, when set, refuses a DHCP or DNS change from its page with its
	 * reason (1.97.0), as InterfacesControl.Hold. */
	Hold func() string
	mgr  *CommitManager
	bin  string
	cfg  DHCPConfig
}

/* FollowLAN rewrites the stored settings' interface, router, DNS server
 * and pool for the LAN as it is now, when they were made for another;
 * everything else in them -- upstreams, blocklists, static leases -- is
 * kept. No stored settings: the defaults are made for the LAN anyway. */
func (c *DHCPControl) FollowLAN() error {
	if c == nil || c.mgr == nil {
		return fmt.Errorf("DHCP cannot be set up from here")
	}
	b, err := os.ReadFile(c.mgr.ModelPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var m dnsmasqconf.Config
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	d := dnsmasqconf.Default(c.cfg.lan(), c.cfg.lanAddr())
	if m.Interface == d.Interface && m.Router == d.Router {
		return nil
	}
	if m.Router == d.Router && m.DHCPFrom != "" && m.DHCPTo != "" {
		/* The same address on another port (1.213.0: the home network made
		 * a bridge of several ports, or one again): the pool chosen on the
		 * DHCP page stays. */
		m.Interface = d.Interface
	} else {
		m.Interface, m.Router, m.DNSServer, m.DHCPFrom, m.DHCPTo = d.Interface, d.Router, d.DNSServer, d.DHCPFrom, d.DHCPTo
	}
	out, err := json.Marshal(&m)
	if err != nil {
		return err
	}
	return installFile(c.mgr.ModelPath(), out, 0o600)
}

/* Upstream is what encrypted DNS needs of the stored settings (1.127.0):
 * whether it is on, and the plain servers to fall back on. */
func (c *DHCPControl) Upstream() (encrypted bool, fallback []string) {
	if c == nil || c.mgr == nil {
		return false, nil
	}
	b, err := os.ReadFile(c.mgr.ModelPath())
	if err != nil {
		return false, nil
	}
	var m dnsmasqconf.Config
	if json.Unmarshal(b, &m) != nil {
		return false, nil
	}
	return m.Encrypted, m.Fallback()
}

/* Settings is dnsmasq's stored settings as they are now, to put back with
 * PutSettings if switching Router on is undone (1.97.0). */
func (c *DHCPControl) Settings() (string, bool) {
	if c == nil || c.mgr == nil {
		return "", false
	}
	b, err := os.ReadFile(c.mgr.ModelPath())
	if err != nil {
		return "", false
	}
	return string(b), true
}

// PutSettings puts back what Settings returned; not had removes them.
func (c *DHCPControl) PutSettings(body string, had bool) error {
	if c == nil || c.mgr == nil {
		return fmt.Errorf("DHCP cannot be set up from here")
	}
	if c.mgr.Pending() != nil {
		/* Written under it, confirming it would put its own settings over
		 * these (review, 1.97.0). Refused; the record is kept. */
		return fmt.Errorf("a DHCP or DNS change is waiting to be confirmed")
	}
	if !had {
		if err := os.Remove(c.mgr.ModelPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return installFile(c.mgr.ModelPath(), []byte(body), 0o600)
}

/* SetLocalName has the router's DNS answer name with addr (1.150.0,
 * decision 232): the panel's own name, so the browsers at home reach it by
 * name. One of the Local names on the DNS page, where it can be seen and
 * changed; replaced if the name is there with another address. Not while a
 * DHCP or DNS change waits to be confirmed. */
func (c *DHCPControl) SetLocalName(name, addr string) error {
	if c == nil || c.mgr == nil {
		return fmt.Errorf("DNS cannot be set up from here")
	}
	if c.mgr.Pending() != nil {
		return fmt.Errorf("a DHCP or DNS change is waiting to be confirmed")
	}
	m, err := c.model()
	if err != nil {
		return err
	}
	for i, n := range m.LocalNames {
		if strings.EqualFold(n.Name, name) {
			if n.Address == addr {
				return nil
			}
			m.LocalNames[i].Address = addr
			return c.putModel(m)
		}
	}
	m.LocalNames = append(m.LocalNames, dnsmasqconf.LocalName{Name: name, Address: addr})
	return c.putModel(m)
}

/* Reserve keeps addr for the hardware address mac (1.218.0): a new access
 * point keeps the address it was given, so the panel finds it there. A
 * reservation on the DHCP page, where it can be seen and removed. Not
 * while a DHCP or DNS change waits to be confirmed, nor while Router is
 * off. */
func (c *DHCPControl) Reserve(mac, addr string) error {
	if c == nil || c.mgr == nil {
		return fmt.Errorf("the panel doesn't hand out addresses here")
	}
	if c.cfg.Gate != nil && !c.cfg.Gate.Enabled("dhcp") {
		return fmt.Errorf("the panel doesn't hand out addresses here (Router is off)")
	}
	if c.mgr.Pending() != nil {
		return fmt.Errorf("a DHCP or DNS change is waiting to be confirmed")
	}
	mac = strings.ToLower(mac)
	m, err := c.model()
	if err != nil {
		return err
	}
	for i, l := range m.StaticLeases {
		if strings.EqualFold(l.MAC, mac) {
			if l.Address == addr {
				return nil
			}
			m.StaticLeases[i].Address = addr
			return c.putModel(m)
		}
		if l.Address == addr {
			return fmt.Errorf("%s is kept for another device (%s) on the DHCP page", addr, l.MAC)
		}
	}
	m.StaticLeases = append(m.StaticLeases, dnsmasqconf.StaticLease{MAC: mac, Address: addr})
	return c.putModel(m)
}

/* Unreserve frees the address kept for mac, if one is (1.224.0): a
 * device forgotten gives its address back. Says whether one was. */
func (c *DHCPControl) Unreserve(mac string) (bool, error) {
	if c == nil || c.mgr == nil || (c.cfg.Gate != nil && !c.cfg.Gate.Enabled("dhcp")) {
		return false, nil // the panel hands out no addresses here: nothing kept
	}
	if c.mgr.Pending() != nil {
		return false, fmt.Errorf("a DHCP or DNS change is waiting to be confirmed")
	}
	m, err := c.model()
	if err != nil {
		return false, err
	}
	kept := m.StaticLeases[:0:0]
	for _, l := range m.StaticLeases {
		if !strings.EqualFold(l.MAC, mac) {
			kept = append(kept, l)
		}
	}
	if len(kept) == len(m.StaticLeases) {
		return false, nil
	}
	m.StaticLeases = kept
	return true, c.putModel(m)
}

// RegisterUnreserve adds core.dhcp.unreserve: panel-api's, for a device forgotten (1.224.0).
func RegisterUnreserve(reg *Registry, c *DHCPControl) {
	reg.Add(&Verb{
		Name: "core.dhcp.unreserve", Module: "core", CoreOnly: true, Mutates: true,
		Summary: "Free the address kept for a device on the panel's DHCP, if one is.",
		Validate: func(args json.RawMessage) error {
			var a struct {
				MAC string `json:"mac"`
			}
			if json.Unmarshal(args, &a) != nil || !pauseMACRE.MatchString(strings.ToLower(a.MAC)) {
				return proto.Errorf(proto.CodeBadArgs, "args are a device's mac")
			}
			return nil
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a struct {
				MAC string `json:"mac"`
			}
			json.Unmarshal(req.Args, &a)
			freed, err := c.Unreserve(strings.ToLower(a.MAC))
			if err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			return map[string]any{"ok": true, "freed": freed}, nil
		},
	})
}

// Model is the stored settings, as model.
func (c *DHCPControl) Model() (dnsmasqconf.Config, error) {
	if c == nil || c.mgr == nil {
		return dnsmasqconf.Config{}, fmt.Errorf("DNS cannot be set up from here")
	}
	return c.model()
}

/* model is the stored settings; nothing stored yet -- a router whose DNS
 * was never saved -- starts from what its page would open on. */
func (c *DHCPControl) model() (dnsmasqconf.Config, error) {
	m := *dnsmasqconf.Default(c.cfg.lan(), c.cfg.lanAddr())
	b, err := os.ReadFile(c.mgr.ModelPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return m, err
	}
	if err == nil {
		m = dnsmasqconf.Config{}
		if err := json.Unmarshal(b, &m); err != nil {
			return m, err
		}
	}
	return m, nil
}

/* SetQueryLog logs lookups "for today only", "from now on", or not
 * (1.158.0, decision 255): the page's two choices and its "Stop logging".
 * Not through commit-confirm: logging nobody's traffic cannot cut off the
 * person changing it. dnsmasq is restarted to take it (it has no signal
 * for it). Not while a DHCP or DNS change waits to be confirmed, nor while
 * Router is off. */
func (c *DHCPControl) SetQueryLog(mode string) error {
	if c == nil || c.mgr == nil {
		return fmt.Errorf("DNS cannot be set up from here")
	}
	if c.mgr.Pending() != nil {
		return fmt.Errorf("a DHCP or DNS change is waiting to be confirmed")
	}
	if c.cfg.Gate != nil && !c.cfg.Gate.Enabled("dhcp") {
		return fmt.Errorf("Router is off, so nothing is being looked up here")
	}
	m, err := c.model()
	if err != nil {
		return err
	}
	switch mode {
	case "today":
		m.LogQueries, m.LogQueriesToday = true, true
	case "on":
		m.LogQueries, m.LogQueriesToday = true, false
	case "off":
		m.LogQueries, m.LogQueriesToday = false, false
	default:
		return fmt.Errorf("logging is today, on or off")
	}
	return c.putModel(m)
}

/* MidnightLog switches lookups logged "for today only" off, at midnight;
 * says whether it did. Waits a day while a change waits to be confirmed. */
func (c *DHCPControl) MidnightLog() (bool, error) {
	if c == nil || c.mgr == nil {
		return false, nil
	}
	m, err := c.model()
	if err != nil || !m.LogQueriesToday {
		return false, err
	}
	if c.mgr.Pending() != nil {
		return false, fmt.Errorf("a DHCP or DNS change is waiting to be confirmed; lookups are logged until it is settled and the next midnight")
	}
	m.LogQueries, m.LogQueriesToday = false, false
	if c.cfg.Gate != nil && !c.cfg.Gate.Enabled("dhcp") {
		// Written for when Router is on again; nothing running to restart.
		out, err := json.Marshal(&m)
		if err != nil {
			return false, err
		}
		return true, installFile(c.mgr.ModelPath(), out, 0o600)
	}
	return true, c.putModel(m)
}

func (c *DHCPControl) putModel(m dnsmasqconf.Config) error {
	out, err := json.Marshal(&m)
	if err != nil {
		return err
	}
	if err := installFile(c.mgr.ModelPath(), out, 0o600); err != nil {
		return err
	}
	return c.Ensure()
}

// Pending says a DHCP/DNS change is waiting to be confirmed.
func (c *DHCPControl) Pending() bool {
	return c != nil && c.mgr != nil && c.mgr.Pending() != nil
}

// Ensure writes dnsmasq's configuration for the settings as they are now.
func (c *DHCPControl) Ensure() error {
	if c == nil || c.mgr == nil {
		return fmt.Errorf("DHCP cannot be set up from here")
	}
	return ensureDnsmasqConf(c.mgr, c.bin, c.cfg)
}

/* MoveDnsmasqConf moves the panel's dnsmasq settings from the file it used
 * to write, /etc/dnsmasq.conf, to their own file in /etc/dnsmasq.d (1.106.0,
 * decision 58), once, at start and before the sandbox.
 *
 * dnsmasq reads both the file and the directory, so the file must end up
 * saying nothing: whatever it says is read beside the panel's settings,
 * and a setting in both (log-facility, which the panel always writes) is
 * "illegal repeated keyword" -- dnsmasq will not start (review, 1.106.0).
 *
 *   - The panel's own (its first line says so): moved, and the file given
 *     back to Debian -- the copy kept when the panel first replaced it
 *     (<file>.before-panel) if that is only comments, as Debian's is;
 *     otherwise a file of comments.
 *   - Somebody else's with settings in it (a hand-written one the panel
 *     replaced before 1.106.0 would have been the panel's by now): kept
 *     once as <file>.before-panel, and replaced with comments -- what
 *     the panel did to it before, into its new place.
 *   - Only comments: left alone.
 *
 * A copy kept with settings in it is never put back; the log says where it
 * is. It returns the file the panel's settings are in afterwards: legacy
 * if the move could not be finished, so they are never in both. */
func MoveDnsmasqConf(legacy, now string, logger *log.Logger) string {
	old, err := os.ReadFile(legacy)
	if err != nil || onlyComments(old) {
		return now
	}
	ours := strings.Contains(string(old), panelRenderMark)
	backup := legacy + ".before-panel"
	if ours {
		if _, err := os.Stat(now); errors.Is(err, os.ErrNotExist) {
			if err := os.MkdirAll(filepath.Dir(now), 0o755); err != nil {
				logger.Printf("WARNING: could not move dnsmasq's settings to %s: %v", now, err)
				return legacy
			}
			if err := installFile(now, old, 0o644); err != nil {
				logger.Printf("WARNING: could not move dnsmasq's settings to %s: %v", now, err)
				return legacy
			}
		}
	} else if _, err := os.Stat(backup); errors.Is(err, os.ErrNotExist) {
		if err := installFile(backup, old, 0o644); err != nil {
			logger.Printf("WARNING: %s has settings of its own that dnsmasq would read beside "+
				"the panel's, and could not be kept aside (%v); the panel's settings stay in it", legacy, err)
			return legacy
		}
	}

	back := []byte("# dnsmasq's own settings file, left empty by the panel: its settings\n# are in " +
		now + " (since 1.106.0). Anything set here is read beside them.\n")
	from := "a file of comments"
	if b, err := os.ReadFile(backup); err == nil && onlyComments(b) {
		back, from = b, "Debian's again (from "+backup+")"
	} else if err == nil {
		from += "; the previous one, with settings in it, is kept as " + backup
	}
	if err := installFile(legacy, back, 0o644); err != nil {
		if ours {
			/* Both now say the same: dnsmasq would read every line twice.
			 * The new one goes, and the old one stays the panel's. */
			os.Remove(now)
		}
		logger.Printf("WARNING: could not empty %s (%v); the panel's settings stay in it", legacy, err)
		return legacy
	}
	if ours {
		logger.Printf("moved the panel's dnsmasq settings from %s to %s; %s is %s", legacy, now, legacy, from)
	} else {
		logger.Printf("%s had settings of its own, which dnsmasq would read beside the panel's in %s; "+
			"it is %s", legacy, now, from)
	}
	return now
}

// onlyComments says a dnsmasq configuration sets nothing.
func onlyComments(b []byte) bool {
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			return false
		}
	}
	return true
}

/* serviceTestCmd checks the configuration as the service reads it (review,
 * 1.106.0). In /etc/dnsmasq.d the panel's file is one of several: Debian's
 * unit runs dnsmasq with /etc/dnsmasq.conf and `-7 /etc/dnsmasq.d,...`, and
 * a setting repeated between them stops it starting though each file
 * passes `--test -C` on its own. So there, the whole of what it reads. */
func serviceTestCmd(bin, confPath string) []string {
	dir := filepath.Dir(confPath)
	if filepath.Base(dir) != "dnsmasq.d" {
		return []string{bin, "--test", "-C", confPath}
	}
	return []string{bin, "--test", "-7", dir + ",.dpkg-dist,.dpkg-old,.dpkg-new"}
}

func queryLogMode(args json.RawMessage) (string, error) {
	var a struct {
		Mode string `json:"mode"`
	}
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if err := d.Decode(&a); err != nil {
		return "", proto.Errorf(proto.CodeBadArgs, "%v", err)
	}
	switch a.Mode {
	case "today", "on", "off":
		return a.Mode, nil
	}
	return "", proto.Errorf(proto.CodeBadArgs, "mode: today, on or off")
}
