package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/ifupdown"
)

// InterfacesConfig configures the interface verbs.
type InterfacesConfig struct {
	// ConfPath is /etc/network/interfaces.
	ConfPath string
	// StateDir holds the previous file while a commit is unconfirmed.
	StateDir string
	// IfupPath and IfdownPath are the tools. Named so a test can point
	// them somewhere harmless.
	IfupPath   string
	IfdownPath string
	// IPPath is ip(8), for flushing an interface taken out of the file.
	IPPath  string
	Logger  *log.Logger
	Auditor *Auditor
	// Control, when given, is filled in so another subject can change an
	// interface through the same manager (1.96.0: Router's LAN port).
	Control *InterfacesControl
}

/* InterfacesControl changes an interface from inside the broker, through
 * the interfaces' own commit manager -- so the change has the same confirm
 * window, rollback and audit as one from the Network page (1.96.0). */
type InterfacesControl struct {
	mgr      *CommitManager
	confPath string
	ifdown   string
	ip       string
	logger   *log.Logger
	/* Hold, when set, refuses a change from the Network page with its
	 * reason (1.97.0): not while switching Router on waits to be
	 * confirmed, whose undoing puts the LAN port back. */
	Hold func() string
	/* Owned, when set, says why one interface is not changed from the
	 * Network page (1.213.0): the home network's bridge and its ports are
	 * the Ports card's, and a stanza written for one by hand would take it
	 * out of the bridge. */
	Owned func(iface string) string
	// whenReady runs once the interfaces' verbs are registered (1.97.0).
	whenReady []func()
}

/* WhenReady runs fn once the control can change interfaces: now, if it
 * already can; otherwise when RegisterInterfaceVerbs fills it in. Switching
 * Router on that was undone while the broker was down puts the LAN port
 * back from here, since the firewall is registered first. */
func (c *InterfacesControl) WhenReady(fn func()) {
	if c.mgr != nil {
		fn()
		return
	}
	c.whenReady = append(c.whenReady, fn)
}

// Method is how an interface gets its address in the file: static, dhcp,
// manual; "" when the file does not mention it.
func (c *InterfacesControl) Method(iface string) string {
	if c == nil || c.mgr == nil {
		return ""
	}
	body, err := os.ReadFile(c.confPath)
	if err != nil {
		return ""
	}
	for _, i := range ifupdown.Parse(string(body)).Interfaces() {
		if i.Name == iface && i.Family == "inet" {
			return i.Method
		}
	}
	return ""
}

// Body is the file as it is now ("" when there is none; an error when it
// could not be read, which is not the same thing -- review, 1.97.0).
func (c *InterfacesControl) Body() (string, error) {
	if c == nil || c.mgr == nil {
		return "", fmt.Errorf("the interfaces cannot be changed from here")
	}
	b, err := os.ReadFile(c.confPath)
	if os.IsNotExist(err) {
		return "", nil
	}
	return string(b), err
}

/* SetStatic gives an interface a fixed IPv4 address, /24, at once (1.97.0:
 * the LAN port chosen when Router is switched on). No confirm window of
 * its own: it is undone with the Router switch it belongs to (Restore). */
func (c *InterfacesControl) SetStatic(iface, addr, actor, note string) error {
	if c == nil || c.mgr == nil {
		return fmt.Errorf("the interfaces cannot be changed from here")
	}
	if !validIfaceForShell(iface) {
		return fmt.Errorf("%q is not an interface name", iface)
	}
	body, err := renderInterfaces(c.confPath, ifupdown.Interface{Name: iface, Auto: true, Family: "inet",
		Method: "static", Address: addr, Netmask: "255.255.255.0"})
	if err != nil {
		return err
	}
	/* A DHCP client first taken down while the file still says dhcp
	 * (review, 1.98.0): ifdown follows the file as it is, and after the
	 * static stanza is written it would only remove the address -- the
	 * client would go on running, and put a lease or a link-local address
	 * back beside the LAN's. Every port is a DHCP client on a fresh
	 * install, so this is the usual case. */
	if c.Method(iface) == "dhcp" {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		argv := outside([]string{c.ifdown, iface})
		if out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput(); err != nil {
			c.logf("%s %s: %v: %s", c.ifdown, iface, err, strings.TrimSpace(string(out)))
		}
	}
	_, err = c.mgr.CommitWith(body, CommitOpts{NoConfirm: true, Actor: actor, Note: note, Scope: iface})
	return err
}

/* PutBack puts one interface's stanza back as it was in prev (1.97.0: the
 * LAN port, when switching Router on is undone), leaving every other stanza
 * as it is now -- somebody may have changed another port meanwhile. At once,
 * no window: it is the undoing of a change that was not confirmed.
 *
 * An interface prev did not mention is taken down while its stanza is still
 * in the file (ifdown needs it), and its address flushed: bringing up an
 * interface the file does not name is something ifup refuses. */
func (c *InterfacesControl) PutBack(iface, prev, actor, note string) error {
	if c == nil || c.mgr == nil {
		return fmt.Errorf("the interfaces cannot be changed from here")
	}
	if !validIfaceForShell(iface) {
		return fmt.Errorf("%q is not an interface name", iface)
	}
	if c.mgr.Pending() != nil {
		return fmt.Errorf("an interface change is waiting to be confirmed")
	}
	cur, err := os.ReadFile(c.confPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	was := ifupdown.Parse(prev).Stanza(iface)
	f := ifupdown.Parse(string(cur))
	f.ReplaceStanza(iface, was)
	/* Down while the file still says static, and the LAN address flushed
	 * (review, 1.97.0): brought up afterwards from a dhcp or manual stanza,
	 * ifdown would only release a lease and the /24 would stay until a
	 * reboot. Bounded, so a hung tool cannot hold every module up. */
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, cmd := range [][]string{outside([]string{c.ifdown, iface}), {c.ip, "-4", "addr", "flush", "dev", iface}} {
		if out, err := exec.CommandContext(ctx, cmd[0], cmd[1:]...).CombinedOutput(); err != nil {
			c.logf("%s: %v: %s", strings.Join(cmd, " "), err, strings.TrimSpace(string(out)))
		}
	}
	scope := iface
	if len(was) == 0 {
		scope = downScope + iface
	}
	_, err = c.mgr.CommitWith(f.Render(), CommitOpts{NoConfirm: true, Actor: actor, Note: note, Scope: scope})
	return err
}

// Pending says an interface change is waiting to be confirmed.
func (c *InterfacesControl) Pending() bool {
	return c != nil && c.mgr != nil && c.mgr.Pending() != nil
}

func (c *InterfacesControl) logf(format string, args ...any) {
	if c.logger != nil {
		c.logger.Printf(format, args...)
	}
}

/* portsScope marks a change of several interfaces at once (1.213.0, the
 * ports' roles: the home network's bridge and its members, the internet's
 * port), the names after it separated by commas. */
const portsScope = "ports:"

/* rearrangeScript is how a ports change is applied, and undone: each
 * interface it names is taken out of any bridge and its IPv4 addresses
 * flushed -- they were taken down already, while the file still said
 * how (Rearrange) -- the bridge deleted when the file no longer has it,
 * and then each one the file brings up at start (auto, allow-hotplug) is
 * brought up, in the order given: the bridge first. ifup decides the
 * outcome; a port with no cable that will not come up is not a failure
 * of the others, so all are tried and the first failure is what is
 * returned. */
func rearrangeScript(names []string, conf, ifup, ip string) string {
	var b strings.Builder
	q := shQuote
	for _, n := range names {
		fmt.Fprintf(&b, "%s link set %s nomaster >/dev/null 2>&1 || true; %s -4 addr flush dev %s >/dev/null 2>&1 || true\n",
			q(ip), q(n), q(ip), q(n))
	}
	fmt.Fprintf(&b, "grep -Eq '^iface %s ' %s || %s link del %s >/dev/null 2>&1 || true\n", LANBridge, q(conf), q(ip), LANBridge)
	b.WriteString("rc=0\n")
	for _, n := range names {
		fmt.Fprintf(&b, "if grep -Eq '^(auto|allow-hotplug)( .*)? %s( |$)' %s; then %s %s || rc=1; fi\n",
			strings.ReplaceAll(n, ".", "\\."), q(conf), q(ifup), q(n))
	}
	b.WriteString("exit $rc\n")
	return b.String()
}

/* Rearrange installs body -- the file with several interfaces changed at
 * once, for the ports' roles (1.213.0) -- and applies it: each of names
 * taken down first while the file still says how (a DHCP client stopped,
 * as SetStatic learnt), then rearrangeScript. No window of its own: it is
 * undone with the ports' change it belongs to, by Rearrange again with the
 * file from before. */
func (c *InterfacesControl) Rearrange(body string, names []string, actor, note string) error {
	if c == nil || c.mgr == nil {
		return fmt.Errorf("the interfaces cannot be changed from here")
	}
	if len(names) == 0 {
		return fmt.Errorf("no interfaces to change")
	}
	for _, n := range names {
		if !validIfaceForShell(n) {
			return fmt.Errorf("%q is not an interface name", n)
		}
	}
	if c.mgr.Pending() != nil {
		return fmt.Errorf("an interface change is waiting to be confirmed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for _, n := range names {
		argv := outside([]string{c.ifdown, n})
		if out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput(); err != nil {
			c.logf("%s %s: %v: %s", c.ifdown, n, err, strings.TrimSpace(string(out)))
		}
	}
	_, err := c.mgr.CommitWith(body, CommitOpts{NoConfirm: true, Actor: actor, Note: note,
		Scope: portsScope + strings.Join(names, ",")})
	return err
}

/* downScope marks a change that takes an interface out of the file: the
 * apply flushes its addresses rather than bringing it up (see PutBack). */
const downScope = "down:"

// ToDHCP makes an interface a DHCP client, awaiting confirmation.
func (c *InterfacesControl) ToDHCP(iface, actor, note string) (*PendingInfo, error) {
	if c == nil || c.mgr == nil {
		return nil, fmt.Errorf("the interfaces cannot be changed from here")
	}
	if !validIfaceForShell(iface) {
		return nil, fmt.Errorf("%q is not an interface name", iface)
	}
	body, err := renderInterfaces(c.confPath, ifupdown.Interface{Name: iface, Auto: true, Family: "inet", Method: "dhcp"})
	if err != nil {
		return nil, err
	}
	return c.mgr.CommitWith(body, CommitOpts{Window: DefaultConfirmWindow, Actor: actor, Note: note, Scope: iface})
}

/* RegisterInterfaceVerbs adds the verbs that change an interface.
 *
 * # ONE INTERFACE AT A TIME, NOT A NETWORKING RESTART
 *
 * `/etc/init.d/networking restart` applies whatever is in the file without
 * the panel knowing which stanza changed, and takes the uplink down with
 * everything else -- so every client's connections break and the panel
 * drops for everybody, not just the person making the change.
 *
 * `ifdown <iface> && ifup <iface>` touches one. The panel knows which,
 * because the drawer edits one row, and it matches what somebody actually
 * did. The uplink stays up unless the uplink is what they changed.
 *
 * # THIS IS THE SUBJECT WITH THE LEAST TO CHECK AND THE MOST TO LOSE
 *
 * nftables has `nft -c -f`. dnsmasq has `--test`. ifupdown has nothing:
 * the only way to find out whether a configuration works is to apply it,
 * and a wrong one takes the network with it.
 *
 * So the guard is threefold and none of it is a check mode: the model
 * refuses what it can see is wrong, `Evaluate` warns when it can tell the
 * caller would be cut off, and the rollback timer puts the old file back
 * when nobody confirms. The timer is the real protection here, not a
 * second line of defence.
 */
func RegisterInterfaceVerbs(reg *Registry, cfg InterfacesConfig) error {
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	if cfg.ConfPath == "" {
		cfg.ConfPath = "/etc/network/interfaces"
	}
	ifup := cfg.IfupPath
	if ifup == "" {
		ifup = "ifup"
	}
	ifdown := cfg.IfdownPath
	if ifdown == "" {
		ifdown = "ifdown"
	}
	ipPath := cfg.IPPath
	if ipPath == "" {
		ipPath = "ip"
	}

	/* Which interface to bounce is decided per commit, so the apply
	 * command cannot be a fixed slice the way the firewall's is.
	 *
	 * It is the change's Scope, stored with it, and set here by Prepare
	 * just before the manager applies or undoes that change (1.92.6) --
	 * so a rollback by a broker that restarted mid-window bounces the
	 * right interface rather than running `ifup ''`.
	 */
	var target string

	apply := []string{"sh", "-c", ""}
	down := false
	var several []string // a ports change's interfaces (1.213.0)
	rebuild := func() {
		if several != nil {
			apply[2] = rearrangeScript(several, cfg.ConfPath, ifup, ipPath)
			return
		}
		if down {
			/* Out of the file (1.97.0, see PutBack): taken down already;
			 * any address it kept is flushed. Nothing to bring up. */
			apply[2] = fmt.Sprintf("%s -4 addr flush dev %s >/dev/null 2>&1 || true",
				shQuote(ipPath), shQuote(target))
			return
		}
		/* `ifdown` is allowed to fail: an interface that was not up is
		 * not an error, and on a first configuration there is nothing to
		 * take down. `ifup` is what decides the outcome. */
		apply[2] = fmt.Sprintf("%s %s >/dev/null 2>&1 || true; %s %s",
			shQuote(ifdown), shQuote(target), shQuote(ifup), shQuote(target))
	}

	mgr, err := NewCommitManager(CommitConfig{
		Name:     "interfaces",
		ConfPath: cfg.ConfPath,
		StateDir: cfg.StateDir,
		Logger:   cfg.Logger,
		Auditor:  cfg.Auditor,

		/* No CheckCmd, declared rather than left empty.
		 *
		 * ifupdown has no dry run. NoValidator says that is the truth
		 * about the tool rather than a forgotten setting -- an empty
		 * CheckCmd is refused by default so a subject that does have a
		 * validator cannot lose it silently.
		 */
		NoValidator: true,
		ApplyCmd:    apply,
		/* Through systemd when the broker is confined (decision 56):
		 * ifup starts a DHCP client, which would otherwise be confined
		 * with the broker for as long as it runs. */
		Outside: true,

		/* Recovering means putting the old file back and bouncing the
		 * interface again -- restoring the file alone leaves the running
		 * configuration wrong. */
		RecoverCmd: apply,

		Prepare: func(scope string) error {
			/* Checked here, where it reaches a shell -- a scope read back
			 * from pending.json is as much input as one from a caller. */
			several = nil
			if names, ok := strings.CutPrefix(scope, portsScope); ok {
				for _, n := range strings.Split(names, ",") {
					if !validIfaceForShell(n) {
						return fmt.Errorf("the change names %q, which is not an interface", n)
					}
					several = append(several, n)
				}
				if len(several) == 0 {
					return fmt.Errorf("the change names no interfaces")
				}
				rebuild()
				return nil
			}
			down = strings.HasPrefix(scope, downScope)
			scope = strings.TrimPrefix(scope, downScope)
			if !validIfaceForShell(scope) {
				return fmt.Errorf("the change does not name an interface to bring back up (%q)", scope)
			}
			target = scope
			rebuild()
			return nil
		},
	})
	if err != nil {
		return err
	}
	if cfg.Control != nil {
		cfg.Control.mgr, cfg.Control.confPath = mgr, cfg.ConfPath
		cfg.Control.ifdown, cfg.Control.ip, cfg.Control.logger = ifdown, ipPath, cfg.Logger
		for _, fn := range cfg.Control.whenReady {
			fn()
		}
		cfg.Control.whenReady = nil
	}

	registerCommitVerbs(reg, commitVerbs{
		/* From the interface model merged into the file as it is now,
		 * never the caller's text (1.92.1): a body could carry `up
		 * <command>`, which ifup runs as root. */
		Render: func(ctx context.Context, req proto.Request) (rendered, error) {
			var a struct {
				Iface     string              `json:"iface"`
				Interface *ifupdown.Interface `json:"interface"`
			}
			if err := json.Unmarshal(req.Args, &a); err != nil {
				return rendered{}, proto.Errorf(proto.CodeBadArgs, "args must be an object")
			}
			if a.Interface == nil {
				return rendered{Problems: []string{"no interface was sent; the panel " +
					"renders the file from it"}}, nil
			}
			// The one brought back up is the one changed, not another.
			if a.Iface != a.Interface.Name {
				return rendered{Problems: []string{"the interface to restart is not " +
					"the one being changed"}}, nil
			}
			if cfg.Control != nil && cfg.Control.Owned != nil {
				if why := cfg.Control.Owned(a.Iface); why != "" {
					return rendered{Problems: []string{why}}, nil
				}
			}
			body, err := renderInterfaces(cfg.ConfPath, *a.Interface)
			if err != nil {
				return rendered{Problems: []string{err.Error()}}, nil
			}
			return rendered{Body: body}, nil
		},
		Module:  "net",
		Prefix:  "net.iface",
		Subject: "the network interfaces",
		Manager: mgr,
		/* Which interface to bounce, learned from the commit's own
		 * arguments -- see BeforeCommit. */
		BeforeCommit: func(args json.RawMessage) (string, error) {
			var a struct {
				Iface string `json:"iface"`
			}
			if err := json.Unmarshal(args, &a); err != nil {
				return "", proto.Errorf(proto.CodeBadArgs, "args must be an object")
			}
			/* Refused here with a caller's message; Prepare checks again
			 * where it reaches the shell. */
			if !validIfaceForShell(a.Iface) {
				return "", proto.Errorf(proto.CodeBadArgs,
					"the commit must name the interface to bring back up")
			}
			return a.Iface, nil
		},
		Hold: func() string {
			if cfg.Control != nil && cfg.Control.Hold != nil {
				return cfg.Control.Hold()
			}
			return ""
		},
	})

	// What is in the file, as the page shows it.
	reg.Add(&Verb{
		Name:       "net.iface.list",
		Module:     "net",
		Summary:    "The interfaces as they are configured, not as the kernel has them.",
		Mutates:    false,
		HighVolume: true,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			body, err := os.ReadFile(cfg.ConfPath)
			if err != nil {
				if os.IsNotExist(err) {
					/* No file is a state, not an error: a machine
					 * configured entirely by DHCP from the initramfs has
					 * none, and the page should offer to write one rather
					 * than report a fault. */
					return map[string]any{"interfaces": []any{}, "configured": false}, nil
				}
				return map[string]any{"unavailable": err.Error()}, nil
			}
			f := ifupdown.Parse(string(body))
			return map[string]any{
				"interfaces": f.Interfaces(),
				"configured": true,
			}, nil
		},
	})

	/* Render one edit into a whole file, without installing it.
	 *
	 * The page sends the interface it changed and gets back the complete
	 * file that would result -- which is what the commit then takes. The
	 * merge happens here rather than in the browser because it is the
	 * part that must not lose anything: an option the panel does not
	 * understand survives only if the same code that parsed it writes it
	 * back.
	 */
	reg.Add(&Verb{
		Name:    "net.iface.render",
		Module:  "net",
		Summary: "Apply one interface change to the configuration, without installing it.",
		Mutates: false,
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var want ifupdown.Interface
			if err := json.Unmarshal(req.Args, &want); err != nil {
				return nil, proto.Errorf(proto.CodeBadArgs, "args must be an interface")
			}
			if cfg.Control != nil && cfg.Control.Owned != nil {
				if why := cfg.Control.Owned(want.Name); why != "" {
					return map[string]any{"ok": false, "problems": []string{why}}, nil
				}
			}

			rendered, err := renderInterfaces(cfg.ConfPath, want)
			if err != nil {
				return map[string]any{"ok": false, "problems": []string{err.Error()}}, nil
			}
			f := ifupdown.Parse(rendered)

			/* What this would do to the person asking.
			 *
			 * Reported, not enforced. Evaluate says "I cannot tell" far
			 * more often than it says anything else -- a DHCP interface
			 * has no address in the file -- and refusing every change the
			 * panel cannot fully judge would make the page useless. The
			 * drawer shows this and the rollback timer is what actually
			 * protects somebody.
			 */
			d := f.Evaluate(req.Actor.RemoteAddr)

			return map[string]any{
				"ok":   true,
				"body": rendered,
				// The interface to bounce, which the commit needs and the
				// page should not have to work out.
				"iface": want.Name,
				// And the model itself, which the commit renders from
				// (1.92.1) -- the body above is for showing, not sending.
				"interface": want,
				"strands":   d.Strands,
				"certain":   d.Certain,
				"why":       d.Why,
			}, nil
		},
	})

	return nil
}

/* renderInterfaces is one interface's change merged into the file as it
 * is now: net.iface.render's work, and what net.iface.commit installs
 * (1.92.1). */
func renderInterfaces(path string, want ifupdown.Interface) (string, error) {
	body, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	f := ifupdown.Parse(string(body))
	if err := f.SetInterface(want); err != nil {
		return "", err
	}
	return f.Render(), nil
}

/* validIfaceForShell is stricter than the model's own name check.
 *
 * The model allows what ifupdown allows, including ':' for aliases. This
 * is the set that may reach a shell command, and it is deliberately
 * smaller: no colon, because an alias is not something the panel writes,
 * and nothing that is not a letter, a digit, a dot, a dash or an
 * underscore.
 */
func validIfaceForShell(s string) bool {
	if s == "" || len(s) > 15 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '-', c == '_':
		default:
			return false
		}
	}
	return strings.Trim(s, ".") != ""
}
