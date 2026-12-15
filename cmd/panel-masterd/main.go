// Command panel-masterd starts and supervises the panel.
//
// It is the only process that begins as root and stays that way. Everything
// else is its child, running under its own account, and receives its listening
// socket already open. That is what lets the panel answer on port 443 without
// the process parsing HTTP ever having been privileged, and it is why a module
// needs no write access to the directory its socket lives in.
//
// One systemd unit, panel.service, starts the lot, in the manner of
// postfix's master(8).
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"os/user"
	"panel/internal/whois"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"panel/internal/conf"
	"panel/internal/installer"
	"panel/internal/modreg"
	"panel/internal/modstate"
	"panel/internal/sandbox"
	"panel/internal/selfcert"
	"panel/internal/supervise"
)

var version = "dev"

func main() {
	confPath := flag.String("f", "/etc/panel/panel.conf", "configuration file")
	showVersion := flag.Bool("v", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println("panel-masterd", version)
		return
	}

	logger := log.New(os.Stderr, "panel: ", log.LstdFlags|log.Lmsgprefix)
	if err := run(*confPath, logger); err != nil {
		logger.Fatalf("fatal: %v", err)
	}
}

func run(confPath string, logger *log.Logger) error {
	c, err := conf.Load(confPath)
	if err != nil {
		return err
	}
	sandbox.PreloadTimezone()

	if os.Geteuid() != 0 && !c.Bool("allow_unprivileged_master", false) {
		return fmt.Errorf("must run as root; set allow_unprivileged_master for development")
	}

	var (
		panelUser  = c.Str("panel_user", "_panel")
		panelGroup = c.Str("panel_group", "_panel")
		/* The group of the broker's socket (1.147.0): every module's own
		 * account is in it, and so is panel_user. */
		modGroup   = c.Str("module_group", "_panel-mod")
		sbinDir    = c.Str("sbin_dir", "/usr/local/sbin")
		libexecDir = c.Str("libexec_dir", "/usr/local/libexec/panel")
		moduleDir  = c.Str("module_dir", "/usr/local/share/panel/modules")
		brokerSock = c.Str("broker_socket", "/var/run/panel/broker.sock")
	)

	// Rlimits are inherited, so setting this before anything is started
	// covers every child.
	if !c.Bool("allow_core_dumps", false) {
		if err := forbidCoreDumps(); err != nil {
			logger.Printf("WARNING: could not disable core dumps: %v", err)
		}
	} else {
		logger.Printf("WARNING: core dumps are enabled; a dump of the broker or the " +
			"interface contains whatever they were holding in memory")
	}

	/* panel_group has to be a group the web account is actually in.
	 *
	 * It owns every module socket and the state directories, at mode
	 * 0660 -- so if panel-api is not a member, it cannot open any of
	 * them. The symptom is every card on the dashboard reading "not
	 * reporting", with nothing in the log about a group, which is a
	 * documented afternoon lost at 0.9x.
	 *
	 * Checked rather than assumed because the two are configured
	 * separately: the account comes from panel_user and the group from
	 * panel_group, and nothing else compares them.
	 */
	/* The panel's own files, before anything is started.
	 *
	 * Two releases were spent telling an operator which chown to run after
	 * an install left panel.conf root:root and panel.db root-owned. The
	 * panel runs as root here, knows which account it drops to, and knows
	 * where its files are -- so it fixes them itself. See ownpaths.go.
	 */
	ensureOwnPaths(c, panelUser, panelGroup, logger)

	if gids, err := lookupGroups(panelUser); err == nil {
		if g, err := user.LookupGroup(panelGroup); err == nil {
			want, _ := strconv.Atoi(g.Gid)
			in := false
			for _, have := range gids {
				if have == want {
					in = true
					break
				}
			}
			if !in {
				logger.Printf("WARNING: panel_group is %q (gid %d) but %s is "+
					"not in it -- module sockets will not be readable and "+
					"every page will report nothing",
					panelGroup, want, panelUser)
			}
		} else {
			logger.Printf("WARNING: panel_group %q does not exist", panelGroup)
		}
	}

	/* The modules, and an account for each daemon (1.147.0, decision
	 * 226), before anything is started and while this process is still
	 * root; see accounts.go. */
	all, problems := modreg.Discover(moduleDir)
	for _, p := range problems {
		logger.Printf("module rejected: %v", p)
	}
	tools := systemAccountTools(c.Str("module_useradd", "/usr/sbin/useradd"),
		c.Str("module_groupadd", "/usr/sbin/groupadd"), c.Str("module_usermod", "/usr/sbin/usermod"))
	ensureAccounts(all, panelUser, modGroup, tools, logger)
	for _, m := range all {
		ensureReadable(m, tools, logger)
	}

	/* The memory's kind from the firmware's tables, while this is root
	 * (1.148.0; dmi.go), for a module that asks (wants_memory). */
	memoryKind := firmwareMemory(c.Str("dmi_tables", dmiTables))

	if err := prepareRuntimeDirs(brokerSock, modGroup, panelGroup, logger); err != nil {
		return err
	}
	/* Where the broker writes the panel's name's certificate (1.150.0;
	 * decision 232): panel_group's and setgid, so what it writes there is
	 * panel-api's to read -- the broker may not chown. */
	if err := certDir(c.Str("acme_cert_dir", "/etc/panel/acme"), panelGroup); err != nil {
		logger.Printf("WARNING: the certificate directory: %v", err)
	}

	// Where modules keep what they write. Separate from the broker's own state,
	// which is root-only: a module staging a file and the privileged tier
	// keeping a pending commit have opposite requirements, and pointing both at
	// one directory means one of them cannot do its job.
	stateBase := moduleStateBase(c.Str("module_state_dir", ""))
	if err := makePassage(stateBase); err != nil {
		logger.Printf("WARNING: module state directory: %v", err)
	}
	/* The upload spool, which panel-api writes and the broker reads.
	 *
	 * Everything else under upgrade_dir is root's -- the staged release,
	 * the previous version, the marker the init script reads. The spool
	 * is the one place a lower tier has to write, because it is where a
	 * release lands before anything privileged looks at it.
	 *
	 * Here rather than in the broker because the broker must not chown --
	 * `pledge_guard_test` enforces that, and it refused the first version
	 * of this fix. The master is the process that legitimately holds
	 * CAP_CHOWN.
	 */
	upgradeDir := c.Str("upgrade_dir", "/var/db/panel/upgrade")

	/* The parent has to be traversable, which is the part I got wrong
	 * twice.
	 *
	 * Giving the spool to panel-api is not enough: a directory it owns
	 * inside one it cannot enter is a directory it cannot reach, and the
	 * upload failed with "permission denied" on a spool that already
	 * existed and already belonged to it.
	 *
	 * 0751 rather than a group: traverse for everyone, list and read for
	 * nobody but root. The spool inside is 0750 and owned by the api, so
	 * nothing is opened up by allowing the walk -- and it does not depend
	 * on which group the account turns out to be in, which has been wrong
	 * twice today on its own.
	 *
	 * The same fault as /etc/panel at 1.24.2: a mode tightened without
	 * the account that needs it being given a way through.
	 */
	if err := os.MkdirAll(upgradeDir, 0o751); err != nil {
		logger.Printf("WARNING: upgrade directory: %v", err)
	} else if err := os.Chmod(upgradeDir, 0o751); err != nil {
		logger.Printf("WARNING: upgrade directory mode: %v", err)
	}

	spoolDir := filepath.Join(upgradeDir, "spool")
	if err := makeOwned(spoolDir, panelUser, panelGroup); err != nil {
		logger.Printf("WARNING: upload spool: %v -- uploading a release will fail", err)
	}

	if err := ensureCertificate(c, panelUser, logger); err != nil {
		return err
	}

	/* Only modules with a daemon (1.96.0). A group -- Router -- has none:
	 * its parts are started and stopped by their own state entries, which
	 * the broker writes together with the group's. */
	mods := daemonModules(all)
	disabled := map[string]bool{}
	for _, id := range modstate.Disabled(c.List("modules_disabled")) {
		disabled[id] = true
	}
	/* A part of a group turned off in panel.conf is off too (review M8,
	 * 1.96.0): modules_disabled = router stops DNS and DHCP. */
	for _, m := range all {
		if m.PartOf != "" && disabled[m.PartOf] {
			disabled[m.ID] = true
		}
	}

	// Who may call the broker, worked out from the manifests rather than
	// written down twice. Installing a module is not an occasion to edit a
	// configuration file and get a uid wrong.
	/* The binary comes with it, which is what makes the modules
	 * distinguishable.
	 *
	 * Every module runs as root, so a caller list of uid:module maps one
	 * uid to all six -- the firewall module could invoke a VPN verb, and
	 * the audit log could only say "sys,net,fw". The manifest already
	 * names each module's executable, so the broker can be told which
	 * binary a connection must be running and check it against
	 * /proc/<pid>/exe.
	 *
	 * Worked out here rather than written in a configuration file for the
	 * same reason the uid is: installing a module should not be an
	 * occasion to edit a file and get a path wrong.
	 */
	brokerArgs := []string{"-f", confPath, "-caller",
		panelUser + ":core:" + filepath.Join(sbinDir, "panel-api")}
	for _, m := range mods {
		if disabled[m.ID] || m.RunAs == "" {
			continue
		}
		entry := m.RunAs + ":" + m.ID
		if m.Exec != "" {
			entry += ":" + m.Exec
		}
		brokerArgs = append(brokerArgs, "-caller", entry)
	}

	/* Who is calling the broker, the master says (1.103.0; package whois):
	 * the daemon it started as that pid, over a line made for the broker
	 * alone at each start. */
	var g *supervise.Group
	whoIs := func(pid int32) (string, bool) {
		for _, st := range g.Status() {
			if st.Running && int32(st.PID) == pid {
				return st.Name, true
			}
		}
		return "", false
	}

	g = supervise.NewGroup(logger)

	// The broker first, so it is listening before anything that calls it.
	g.Add(&supervise.Child{
		Name: "brokerd",
		Path: filepath.Join(sbinDir, "panel-brokerd"),
		Args: brokerArgs,
		Env:  memEnv("brokerd"),
		Pairs: []*supervise.Pair{{Name: "whois", Serve: func(c *net.UnixConn) {
			whois.ServeConn(c, whoIs)
		}}},
		// Deliberately root: it is the privileged tier.
		Listeners: []*supervise.Listener{{
			Name: "broker", Net: "unix", Addr: brokerSock,
			// The module daemons' group, which panel-api is in too (1.147.0).
			Owner: "root", Group: modGroup, Mode: 0o660,
		}},
	})

	/* The installer (1.104.0; decision 54): root and NOT confined, started
	 * only for a job, for the jobs a confined broker cannot do -- a module's packages
	 * installed or removed, the panel upgraded. It answers only the
	 * broker, which it tells from everything else by asking this process,
	 * as the broker does (whois). Its socket is root's alone. A release
	 * without it (a half-copied upgrade) still starts: installing and
	 * upgrading then say the installer is not running. */
	installerSock := c.Str("installer_socket", filepath.Join(filepath.Dir(brokerSock), "installer.sock"))
	if path := filepath.Join(sbinDir, "panel-installd"); fileExists(path) {
		g.Add(&supervise.Child{
			Name: "installd",
			Path: path,
			Args: []string{"-f", confPath},
			Env:  memEnv("installd"),
			/* Started only when the broker connects -- for a job -- and
			 * gone when it has none (decision 54). */
			OnDemand: true,
			Pairs: []*supervise.Pair{{Name: "whois", Serve: func(c *net.UnixConn) {
				whois.ServeConn(c, whoIs)
			}}},
			// Deliberately root, and deliberately unconfined.
			Listeners: []*supervise.Listener{{
				Name: "installer", Net: "unix", Addr: installerSock,
				Owner: "root", Group: "root", Mode: 0o600,
			}},
		})
	} else {
		logger.Printf("WARNING: %s is not there; modules cannot be installed and the panel cannot be upgraded from the page", path)
	}

	/* A module's daemon, built fresh each time it is started -- at boot
	 * or when it is enabled later (1.92.0). Nil when its binary is not
	 * there, which is logged by the caller. */
	moduleChild := func(m *modreg.Module) *supervise.Child {
		exec := m.Exec
		if exec == "" {
			exec = filepath.Join(libexecDir, "panel-mod-"+m.ID)
		}
		if _, err := os.Stat(exec); err != nil {
			logger.Printf("module %s: %s is not there; skipping", m.ID, exec)
			return nil
		}
		// A module that needs to know where the panel answers is told, rather
		// than reading a configuration file it has no business opening.
		args := append([]string{"-socket", m.Socket, "-broker", brokerSock}, m.Args...)
		if m.WantsMemory && memoryKind != "" {
			args = append(args, "-memory", memoryKind)
		}
		if m.WantsPanelPort {
			args = append(args, "-panel-port", strconv.Itoa(panelPort(c)))
		}
		if m.WantsState {
			dir := filepath.Join(stateBase, m.ID)
			// Made here, with the module's ownership, for the same reason its
			// socket is: everything above this is root-owned, so the module
			// cannot create it and should not be able to.
			if err := makeOwned(dir, m.RunAs, panelGroup); err != nil {
				logger.Printf("WARNING: module %s state directory: %v", m.ID, err)
			}
			args = append(args, "-state", dir)
		}
		return &supervise.Child{
			Name: "mod-" + m.ID,
			Path: exec,
			Args: args,
			Env:  memEnv("mod-" + m.ID),
			User: m.RunAs,
			// What its manifest names, handed across (1.147.0).
			Ambient: ambientOf(m),
			/* panel-api's to call, and root's: not the module's own account,
			 * and not the other modules', which are not in panel_group
			 * (1.147.0). The daemon is handed the socket open. */
			Listeners: []*supervise.Listener{{
				Name: "sock", Net: "unix", Addr: m.Socket,
				Owner: "root", Group: panelGroup, Mode: 0o660,
			}},
		}
	}

	/* Which modules are enabled is the broker's state file (1.92.0), read
	 * here with the same Resolve the broker gates with, so the daemons
	 * running and the verbs allowed cannot disagree. A module that is
	 * disabled is not started, and its socket is not bound: a socket with
	 * nobody behind it reads as a daemon that hangs. */
	statePath := c.Str("modules_state", "/var/db/panel/modules/state.json")
	st, err := modstate.Load(statePath)
	if err != nil {
		logger.Printf("WARNING: the module state could not be read, so every "+
			"module is treated as enabled: %v", err)
	}
	for _, m := range mods {
		if disabled[m.ID] {
			logger.Printf("module %s is disabled in the configuration", m.ID)
			continue
		}
		if on, why := modstate.Resolve(m.ID, m.Base, false, m.DefaultOff, st); !on {
			logger.Printf("module %s is disabled (%s); not starting it", m.ID, why)
			continue
		}
		if child := moduleChild(m); child != nil {
			g.Add(child)
		}
	}

	// The API tier last, and unprivileged. Its listeners are bound here, which
	// is how it can answer on a low port without ever having been root.
	apiListeners := []*supervise.Listener{}
	for i, a := range listenAddrs(c) {
		apiListeners = append(apiListeners, &supervise.Listener{
			Name: fmt.Sprintf("api-%d", i), Net: "tcp", Addr: a,
		})
	}
	if len(apiListeners) == 0 {
		return fmt.Errorf("listen names no addresses")
	}
	/* Plain HTTP, only to say the panel is elsewhere.
	 *
	 * Bound here like the rest, so answering on port 80 costs no privilege the
	 * panel did not already have: the socket is opened by this process and
	 * handed down to one that has never been root.
	 *
	 * Named apart from the others because what is served on it is different --
	 * a redirect and nothing else. The API tells them apart by name. */
	for i, a := range redirectAddrs(c) {
		apiListeners = append(apiListeners, &supervise.Listener{
			Name: fmt.Sprintf("redirect-%d", i), Net: "tcp", Addr: a,
		})
	}
	g.Add(&supervise.Child{
		Name:      "api",
		Path:      filepath.Join(sbinDir, "panel-api"),
		Args:      []string{"-f", confPath},
		Env:       memEnv("api"),
		User:      panelUser,
		Listeners: apiListeners,
	})

	// Bind everything before starting anything, so a bad address is reported
	// with nothing running rather than with half the panel up.
	if err := g.Open(); err != nil {
		return err
	}
	logger.Printf("panel-masterd %s supervising %d processes", version, len(g.Children()))

	/* The master is deliberately the least restricted of the eight, and
	 * saying why is more useful than a tight ruleset would be.
	 *
	 * It forks every other daemon, and **a child in an account of its own
	 * cannot hold a capability its parent has dropped**: it is handed it as
	 * an ambient capability, which has to be one the master holds (1.147.0;
	 * until then every module started as root and the point was moot). So
	 * the master keeps what its children are handed -- CAP_NET_ADMIN for
	 * the network module and CAP_KILL for the DNS module -- plus what it
	 * needs itself to put them where they belong: CAP_CHOWN for the
	 * sockets, CAP_SETUID and CAP_SETGID to start each child in its own
	 * account. The broker and the installer are root, and get theirs from
	 * that.
	 *
	 * That is six capabilities out of forty: five until 1.92.4, when
	 * CapDACReadSearch joined them (see below; this line said six before
	 * it was true). Not the dramatic result the
	 * sys module gets, and still the difference between a supervisor that
	 * could load a kernel module and one that cannot.
	 *
	 * No Landlock here at all, and this is the part worth being plain
	 * about: the master execs binaries from a directory it is configured
	 * with, opens sockets in another, and reads a config from a third --
	 * and a ruleset that got any of those wrong would take down the whole
	 * panel rather than one page. The children restrict themselves, which
	 * is where the restriction belongs: each knows what it needs and the
	 * master does not.
	 *
	 * No pledge equivalent either, deliberately -- see internal/sandbox
	 * for why seccomp is not one.
	 */
	/* A hold on services an interrupted install left (review, 1.104.0).
	 * The installer removes one when it starts, but it starts only for a
	 * job; the broker used to do it at every panel start, and a
	 * policy-rc.d left answering "not now" keeps the machine's own
	 * security updates from restarting what they update. So here, while
	 * this process may still write /usr/sbin. */
	if installer.NewLocal(installer.Config{Logger: logger}).ReleaseServices() {
		logger.Printf("removed the hold on services an interrupted module install left (policy-rc.d)")
	}

	/* The network ports' work over the cores (1.200.0; internal/netspread),
	 * once now, while nothing limits this process, and then every minute
	 * from the loop below -- with root's files and CAP_NET_ADMIN, which
	 * the drop keeps. */
	if c.Bool("net_spread", true) {
		spreadOnce(logger, "")
	}

	if err := sandbox.DropTo(
		sandbox.CapChown,    // socket and directory ownership
		sandbox.CapSetUID,   // dropping children to their accounts
		sandbox.CapSetGID,   //
		sandbox.CapNetAdmin, // handed to the network module (modreg.Capabilities)
		sandbox.CapNetRaw,   // and this, for the DNS answers that name its connections (1.156.0)
		sandbox.CapKill,     // handed to the DNS module
		/* Reading and passing through directories it does not own
		 * (1.92.4). The master follows the module state file under
		 * /var/db/panel, which install.sh makes _panel's and 0750. Until
		 * 1.92.3 this drop reached one thread and the master read it from
		 * the others; once it reached all of them, the operator's Pi logged
		 * "cannot read the module state: permission denied" and followed
		 * no module change. Read and search only -- it writes nothing. */
		sandbox.CapDACReadSearch,
	); err != nil {
		logger.Printf("WARNING: could not drop capabilities: %v", err)
	}
	logger.Printf("sandbox: %s, by design: it starts every other process", sandbox.Applied())

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	grace := c.Dur("shutdown_grace", 10*time.Second)

	/* Enabling and disabling a module without a restart (1.92.0).
	 *
	 * The broker writes the state file; this follows it. Polled, once a
	 * second: a file of a few hundred bytes, read and compared, and the
	 * page's "enabled" becomes a running daemon within about a second of
	 * the broker saying so. inotify would be quicker and is one more thing
	 * to get wrong across a rename; the poll also notices a file put back
	 * by hand or by a restore. */
	w := &moduleWatch{
		path: statePath, mods: mods, forced: disabled,
		group: g, child: moduleChild, grace: grace, logger: logger,
	}
	go w.run(ctx, time.Second)
	if c.Bool("net_spread", true) {
		go spreadNetwork(ctx, logger, time.Minute)
	}
	return g.Run(ctx, grace)
}

/* moduleStateBase is where the module daemons' own directories go
 * (1.226.0). It was /var/db/panel/mod, inside the panel's own 0750
 * directory, which a module's account cannot enter -- unseen until the
 * net module became the first to ask for one (wants_state). That old
 * value, still in every panel.conf shipped before (panel.conf is never
 * replaced on update), is read as the new default. */
func moduleStateBase(configured string) string {
	if configured == "" || filepath.Clean(configured) == "/var/db/panel/mod" {
		return defaultModuleStateBase
	}
	return configured
}

// defaultModuleStateBase is moduleStateBase's answer when panel.conf says nothing of its own.
const defaultModuleStateBase = "/var/db/panel-mod"

/* makePassage makes dir root's, 0711: every account may pass through to
 * its own directory inside, and none may list what is there. */
func makePassage(dir string) error {
	if err := os.MkdirAll(dir, 0o711); err != nil {
		return err
	}
	if os.Geteuid() != 0 {
		return nil
	}
	if err := os.Chown(dir, 0, 0); err != nil {
		return fmt.Errorf("chown %s: %w", dir, err)
	}
	return os.Chmod(dir, 0o711)
}

// prepareRuntimeDirs creates the directories the sockets live in.
//
// They are owned by root and are not group writable. Nothing but the master
// creates anything here, which is what stops one module from binding a socket
// in another module's name.
// makeOwned creates a directory belonging to one account, readable by the
// panel group and nobody else.
func makeOwned(dir, owner, group string) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	uid, _, err := lookupIDs(owner)
	if err != nil {
		return err
	}
	gid := -1
	if group != "" {
		if _, g, err := lookupIDs(group); err == nil {
			gid = g
		} else if grp, err := user.LookupGroup(group); err == nil {
			if n, err := strconv.Atoi(grp.Gid); err == nil {
				gid = n
			}
		}
	}
	if os.Geteuid() != 0 {
		return nil
	}
	if err := os.Chown(dir, uid, gid); err != nil {
		return fmt.Errorf("chown %s: %w", dir, err)
	}
	return os.Chmod(dir, 0o750)
}

/* prepareRuntimeDirs makes the broker's directory, the module daemons'
 * group's to pass through to the broker's socket, and the module sockets'
 * directory inside it, panel_group's: panel-api's and not the modules'
 * (1.147.0). */
// certDir makes dir root:group 02750.
func certDir(dir, group string) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	if os.Geteuid() != 0 {
		return nil
	}
	if err := chownToGroup(dir, group); err != nil {
		return err
	}
	return os.Chmod(dir, 0o750|os.ModeSetgid) // not 0o2750: os.Chmod reads setgid only as ModeSetgid
}

func prepareRuntimeDirs(brokerSock, modGroup, panelGroup string, logger *log.Logger) error {
	base := filepath.Dir(brokerSock)
	for _, d := range []struct{ path, group string }{
		{base, modGroup}, {filepath.Join(base, "mod"), panelGroup},
	} {
		if err := os.MkdirAll(d.path, 0o750); err != nil {
			return err
		}
		if err := chownToGroup(d.path, d.group); err != nil {
			logger.Printf("WARNING: %v", err)
		}
	}
	return nil
}

func ensureCertificate(c *conf.Conf, owner string, logger *log.Logger) error {
	if !c.Bool("tls_self_signed", false) {
		return nil
	}
	certPath, keyPath := selfcert.Resolve(c.Str("tls_cert", ""), c.Str("tls_key", ""), true)
	if certPath == "" || keyPath == "" {
		return fmt.Errorf("tls_self_signed is set but no certificate path could be determined")
	}

	uid, gid, err := lookupIDs(owner)
	if err != nil {
		return err
	}
	res, err := selfcert.Ensure(certPath, keyPath, selfcert.Options{}, uid, gid)
	if err != nil {
		return fmt.Errorf("self-signed certificate: %w", err)
	}
	/* Every group the account will have, not only its primary one. A
	 * directory owned by a group it merely belongs to is one the process
	 * can enter, and refusing to start over that is refusing over
	 * something that would have worked. */
	gids, err := lookupGroups(owner)
	if err != nil {
		return err
	}
	if err := selfcert.Readable(keyPath, gids...); err != nil {
		return fmt.Errorf("%s could not be read by %s: %w\n"+
			"  put the key somewhere that account can reach, or name paths\n"+
			"  explicitly with tls_cert and tls_key", keyPath, owner, err)
	}
	if res.Generated {
		logger.Printf("issued a self-signed certificate for %s", strings.Join(res.Hosts, ", "))
		logger.Printf("valid until %s", res.NotAfter.Format("2006-01-02"))
		logger.Printf("SHA-256 fingerprint, to check against the browser on first connection:")
		logger.Printf("    %s", res.Fingerprint)
	} else {
		logger.Printf("certificate fingerprint %s", res.Fingerprint)
	}
	return nil
}

// panelPort is the port the first listen address answers on, which is what a
// module needs when it has to reason about the panel's own reachability.
func panelPort(c *conf.Conf) int {
	for _, a := range listenAddrs(c) {
		if i := strings.LastIndex(a, ":"); i >= 0 {
			if n, err := strconv.Atoi(a[i+1:]); err == nil {
				return n
			}
		}
	}
	return 443
}

// redirectAddrs is where to answer plain HTTP with a redirect to https.
//
// Empty by default: a panel that is not serving TLS has nothing to redirect to,
// and opening a port nobody asked for is not a favour.
func redirectAddrs(c *conf.Conf) []string {
	out := []string{}
	for _, a := range c.List("redirect_listen") {
		if strings.HasPrefix(a, "*:") {
			a = a[1:]
		}
		out = append(out, a)
	}
	return out
}

func listenAddrs(c *conf.Conf) []string {
	entries := c.List("listen")
	if len(entries) == 0 {
		return []string{"127.0.0.1:8080"}
	}
	out := make([]string, 0, len(entries))
	for _, a := range entries {
		if strings.HasPrefix(a, "*:") {
			a = a[1:]
		}
		out = append(out, a)
	}
	return out
}

// daemonModules is the modules the master runs a process for: all but groups.
func daemonModules(all []*modreg.Module) []*modreg.Module {
	var out []*modreg.Module
	for _, m := range all {
		if !m.Group {
			out = append(out, m)
		}
	}
	return out
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
