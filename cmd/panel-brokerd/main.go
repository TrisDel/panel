// Command panel-brokerd is the only privileged process in the panel.
//
// It listens on a unix socket, authenticates callers by asking the kernel who
// they are, and performs verbs from a fixed allowlist compiled into this
// binary. Modules cannot add code here: installing a module only makes the
// broker willing to route existing verbs to that module's uid.
//
// It has no third-party dependencies, does not open a network socket, and does
// not touch the panel database.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"panel/internal/whois"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"panel/internal/broker/server"
	"panel/internal/conf"
	"panel/internal/dnslog"
	"panel/internal/inherit"
	"panel/internal/initsystem"
	"panel/internal/installer"
	"panel/internal/modreg"
	"panel/internal/modstate"
	"panel/internal/nas"
	"panel/internal/netzones"
	"panel/internal/nftconf"
	"panel/internal/sandbox"
	"panel/internal/unboundconf"
	"panel/internal/upgrade"
)

// version is stamped by the Makefile. A build made without it says so.
var version = "dev"

func main() {
	confPath := flag.String("f", "/etc/panel/panel.conf", "configuration file")
	showVersion := flag.Bool("v", false, "print version and exit")
	var callers callerList
	flag.Var(&callers, "caller", "permit `user:module` to call verbs; repeatable")
	flag.Parse()

	if *showVersion {
		fmt.Println("panel-brokerd", version)
		return
	}

	logger := log.New(os.Stderr, "brokerd: ", log.LstdFlags|log.Lmsgprefix)
	if err := run(*confPath, callers, logger); err != nil {
		logger.Fatalf("fatal: %v", err)
	}
}

// callerList collects repeated -caller flags.
type callerList []string

func (c *callerList) String() string     { return strings.Join(*c, ",") }
func (c *callerList) Set(v string) error { *c = append(*c, v); return nil }

func run(confPath string, cli callerList, logger *log.Logger) error {
	c, err := conf.Load(confPath)
	if err != nil {
		return err
	}

	socketPath := c.Str("broker_socket", "/var/run/panel/broker.sock")
	auditPath := c.Str("broker_audit_log", "/var/log/panel/broker-audit.log")
	started := time.Now()

	if os.Geteuid() != 0 {
		if !c.Bool("allow_unprivileged_broker", false) {
			return fmt.Errorf("must run as root; set allow_unprivileged_broker for development")
		}
		logger.Printf("WARNING: running unprivileged; this is a development mode only")
	}

	for _, dir := range []string{filepath.Dir(socketPath), filepath.Dir(auditPath)} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
	}

	// Open syslog and the audit file before the sandbox closes the door.
	auditor, err := server.NewAuditor(auditPath)
	if err != nil {
		return fmt.Errorf("audit log: %w", err)
	}
	defer auditor.Close()

	// The master supplies these, derived from the installed manifests. The
	// configuration directive remains for a broker started by hand.
	entries := []string(cli)
	if len(entries) == 0 {
		entries = c.List("broker_callers")
	}
	callers, skipped, err := parseCallers(entries)
	if err != nil {
		return err
	}
	for _, why := range skipped {
		logger.Printf("WARNING: %s", why)
	}
	for _, cl := range callers {
		/* The binary is named too, or the log cannot answer the one
		 * question somebody asks when the boundary is not working: was a
		 * path declared at all? Without it, a caller narrowed by its
		 * executable and one trusted on its uid alone print identically.
		 */
		if cl.Exec != "" {
			logger.Printf("caller uid %d may act as module %q, running %s",
				cl.UID, cl.Module, cl.Exec)
		} else {
			logger.Printf("caller uid %d may act as module %q (any binary -- "+
				"this uid is not narrowed)", cl.UID, cl.Module)
		}
	}

	gid := -1
	if g := c.Str("broker_socket_group", ""); g != "" {
		if gid, err = lookupGID(g); err != nil {
			return err
		}
	}

	/* Who is calling, from the master (1.103.0). Asked for once, and the
	 * answer decides the installer and the sandbox too (review, 1.104.0):
	 * confined, the broker can identify callers only through the master. */
	who := whoIs(logger)

	reg := server.NewRegistry()
	server.RegisterCoreVerbs(reg, version, started)
	server.RegisterSettledVerbs(reg)
	server.RegisterHostnameVerbs(reg, server.HostnameConfig{})
	// The time zone (1.195.0): the house's clock, for the schedules.
	server.RegisterTimezoneVerbs(reg, server.TimezoneConfig{})

	/* Which modules are switched on (1.92.0).
	 *
	 * The manifests are read here, before anything is registered, because
	 * the subjects need the answer at start: a disabled VPN's tunnel is
	 * held down and its split tunnelling is not applied. Read from the
	 * same directory the master and the web tier read, so the three
	 * cannot be looking at different modules.
	 *
	 * panel.conf's modules_disabled still wins; the gate is told which. */
	gate := server.NewModuleGate(server.ModulesConfig{
		StatePath:  c.Str("modules_state", "/var/db/panel/modules/state.json"),
		Modules:    moduleInfo(c),
		DpkgStatus: c.Str("dpkg_status", "/var/lib/dpkg/status"),
		// As the installer is told (cmd/panel-installd, testApps).
		AppUnitDir: os.Getenv("PANEL_TEST_APPS_UNIT_DIR"),
		Logger:     logger,
	})
	/* New, or already in use? Told before anything below writes the
	 * modules' state, which is how it is told (1.98.0; profile.go). */
	gate.InitProfile(c.Str("lan_iface", "") != "")
	/* Router and Firewall became optional at 1.96.0. A machine that
	 * routes today -- it has a LAN interface -- keeps them on; one that
	 * does not has them off (design/appliances.md, decision 1). Once. */
	gate.SeedOnce([]string{"router", "dns", "dhcp", "fw"}, c.Str("lan_iface", "") != "", "the 1.96.0 upgrade")
	// DNS and DHCP as Router is, whatever they were before (review M8).
	gate.AlignParts("the 1.96.0 upgrade: DNS and DHCP follow Router")
	/* Reading the machine's logs.
	 *
	 * By id, from a list declared in the verb -- never by path, which would be
	 * "read any file the broker can reach" wearing a modest name. */
	/* The journal for what Debian keeps nowhere else (1.118.0): the
	 * system's messages and sign-ins, when there is no syslog file. */
	journalctl, _ := exec.LookPath("journalctl")
	if c.Str("log_dir", "") != "" {
		journalctl = "" // a test's own logs, and only those
	}
	server.RegisterLogVerbs(reg, server.LogsConfig{
		Dir:        c.Str("log_dir", ""),
		Journalctl: journalctl,
	})
	/* The firewall: the first Linux verb that changes the machine.
	 *
	 * Built on server.NewCommitManager, which is what the note here said the
	 * first such verb should use. nftables suits it: `nft -c -f` checks a
	 * candidate without loading it and `nft -f` replaces atomically, so a
	 * bad ruleset is caught before the kernel sees it and a rollback is one
	 * step rather than an unwind.
	 *
	 * Registered unconditionally. A machine with no nft binary gets verbs
	 * that fail when called, which is a clearer answer than a verb table
	 * that silently differs between machines -- "fw.ruleset.commit is not a
	 * verb here" sends somebody looking for a configuration problem that
	 * does not exist. */
	/* Which interface faces which way, as panel.conf says at start and as
	 * switching Router on may change it (1.97.0). One value every subject
	 * reads, so they cannot disagree. */
	roles := server.NewNetRoles(c.Str("lan_iface", ""), c.Str("lan_addr", ""), c.Str("wan_iface", ""), c.Path()).
		WithLanPorts(c.List("lan_ports"))
	/* The household page's restarts (1.125.0): the connection, the machine. */
	server.RegisterHouseholdVerbs(reg, server.HouseholdConfig{Roles: roles,
		Ifup: c.Str("ifup_path", ""), Ifdown: c.Str("ifdown_path", "")})
	ifaces := &server.InterfacesControl{}
	/* hostapd's file written again when the radio joins or leaves the
	 * home network's bridge (1.213.0); filled in by the Wi-Fi verbs. */
	wifiCtl := &server.WiFiControl{}
	/* dnsmasq's settings follow a LAN chosen when Router is switched on
	 * (1.97.0); filled in when the DHCP verbs are registered below. */
	dhcpCtl := &server.DHCPControl{}
	/* Paused devices (1.133.0; pauses.go): their list beside the
	 * firewall's state, the router's forward chain dropping what they
	 * send, ended pauses taken off within half a minute. */
	var fwCfg server.FirewallConfig
	pauses := server.NewPauses(server.PausesConfig{
		Path:      filepath.Join(c.Str("fw_state_dir", "/var/db/panel/fw"), "paused.json"),
		Available: func() bool { return fwCfg.RoutesDevices() },
		Changed:   gate.Changed,
		Logger:    logger,
	})
	/* Devices kept from a far end (1.157.0; blocks.go): beside them. */
	blocks := server.NewBlocks(server.BlocksConfig{
		Path:      filepath.Join(c.Str("fw_state_dir", "/var/db/panel/fw"), "blocked.json"),
		Available: func() bool { return fwCfg.RoutesDevices() },
		Changed:   gate.Changed,
	})
	fwCfg = server.FirewallConfig{
		ConfPath: c.Str("fw_conf", "/etc/panel/nftables.conf"),
		StateDir: c.Str("fw_state_dir", "/var/db/panel/fw"),
		NftPath:  c.Str("nft_path", ""),
		/* The same key the VPN subject reads, so the firewall and the
		 * tunnel cannot disagree about which interface it is. */
		TunnelIface:  c.Str("wg_iface", "wg0"),
		ExtraTunnels: extraTunnelIfaces(c.Str("wg_iface", "wg0")),
		/* The ports the day-zero ruleset leaves open, read from the same
		 * config the panel listens on rather than assumed. A default
		 * ruleset that opens 443 on a panel listening elsewhere is a
		 * machine that boots unreachable, which is the one outcome this
		 * subject exists to prevent. */
		PanelPort: firstListenPort(c.List("listen"), 443),
		SSHPort:   c.Int("ssh_port", 22),
		/* The interface the appliance serves DHCP and DNS on. Without it
		 * the day-zero ruleset leaves those ports closed and a fresh
		 * appliance hands out no leases -- which is what shipped at
		 * 1.2.1. */
		LanIface: c.Str("lan_iface", ""),
		/* The uplink, by name, for the share rule -- so NAT does not
		 * depend on eth0 having its lease before the panel starts
		 * (1.91.11). Empty uses the default route, as before. */
		WanIface: c.Str("wan_iface", ""),
		// What the modules call their ports, for "Open to the network".
		Services: moduleServices(c),
		// Router's state, and the ports enabled modules open on a device
		// that is not a router (1.96.0).
		Gate:           gate,
		Roles:          roles,
		ModuleServices: moduleHostServices(c),
		// The panel's own Wi-Fi, a port Router gives the LAN's address (1.145.0).
		PanelAP: server.PanelAccessPoint(c.Str("hostapd_conf", "/etc/hostapd/hostapd.conf")),
		// Where forwarding is switched and kept (1.145.7): stand-ins in smoke.sh.
		ForwardingProc: c.Str("ip_forward_proc", "/proc/sys/net/ipv4/ip_forward"),
		SysctlDir:      c.Str("sysctl_dir", "/etc/sysctl.d"),
		WatchSubnets:   true,
		/* Switching Router starts or stops dnsmasq, and can make the LAN
		 * port a DHCP client -- through the interfaces' own commit path,
		 * filled in when those verbs are registered below. */
		DnsmasqOn:  dnsmasqSwitch(c, "dnsmasq_on", initsystem.OnCmds),
		DnsmasqOff: dnsmasqSwitch(c, "dnsmasq_off", initsystem.OffCmds),
		Interfaces: ifaces,
		DHCP:       dhcpCtl,
		WiFi:       wifiCtl,
		Logger:     logger,
		Auditor:    auditor,
		Paused:     pauses.MACs,
		Blocked:    blocks.Rules,
	}
	/* Unbound in front of dnsmasq (1.201.0; unbound_resolver.go): where
	 * things stand, before anything renders dnsmasq or the networks'
	 * resolver; the resolver below looks again. */
	unboundWanted := func() bool {
		if c.Str("dns_resolver", "auto") == "dnsmasq" {
			return false
		}
		if _, err := os.Stat("/usr/sbin/unbound"); err != nil {
			return false
		}
		return server.PackageInstalled(c.Str("dpkg_status", "/var/lib/dpkg/status"), "unbound")
	}
	server.UnboundWasOn(c.Str("unbound_conf", unboundconf.ConfPath), unboundWanted())
	var networksOn func() []netzones.Network
	var networksMatch func(ctx context.Context)
	fwCfg.ExportNetworks = func(on func() []netzones.Network, match func(ctx context.Context)) {
		networksOn, networksMatch = on, match
	}
	if err := server.RegisterFirewallVerbs(reg, fwCfg); err != nil {
		return err
	}
	server.RegisterPauseVerbs(reg, pauses)
	server.RegisterBlockVerbs(reg, blocks)
	go pauses.Run(context.Background())
	/* Sharing the line fairly (1.149.0, decision 228; shaping.go): CAKE
	 * on the WAN both ways, a device's priority by its hardware address,
	 * kept in place every half minute. */
	shaping := server.NewShaping(server.ShapingConfig{
		StateDir:  c.Str("fw_state_dir", "/var/db/panel/fw"),
		NftPath:   fwCfg.NftPath,
		IPPath:    c.Str("ip_path", ""),
		TcPath:    c.Str("tc_path", ""),
		Available: func() bool { return fwCfg.RoutesDevices() },
		Wan:       fwCfg.Uplink,
		Lan:       fwCfg.Lan,
		SpeedTest: c.Str("speedtest_url", "https://speed.cloudflare.com"),
		Logger:    logger,
	})
	server.RegisterShapingVerbs(reg, shaping)
	go shaping.Run(context.Background())
	/* The panel's own name, with a certificate from Let's Encrypt
	 * (1.150.0, decisions 232 and 236; cert_verbs.go). Its state is
	 * root's; the certificate goes where the master made panel-api's to
	 * read. On a router its DNS answers the name with the LAN address. */
	acmeState := c.Str("acme_state_dir", "/var/db/panel/acme")
	if err := os.MkdirAll(acmeState, 0o700); err != nil {
		logger.Printf("WARNING: certificate state: %v", err)
	}
	certs := server.NewCerts(server.CertConfig{
		StateDir:  acmeState,
		CertDir:   c.Str("acme_cert_dir", "/etc/panel/acme"),
		Directory: c.Str("acme_directory", "https://acme-v02.api.letsencrypt.org/directory"),
		LocalName: func(name string) error {
			if !fwCfg.RoutesDevices() || roles.LanAddr() == "" {
				return nil
			}
			return dhcpCtl.SetLocalName(name, roles.LanAddr())
		},
		Logger: logger,
	})
	server.RegisterCertVerbs(reg, certs)
	go certs.Run(context.Background())
	/* What devices send, counted for the daily allowance (1.141.0): a
	 * table of its own, for the devices panel-api asks about. */
	server.RegisterUsageVerbs(reg, server.NewUsage(server.UsageConfig{
		NftPath:   fwCfg.NftPath,
		Available: func() bool { return fwCfg.RoutesDevices() },
		Lan:       fwCfg.Lan,
		Logger:    logger,
	}))

	/* The dnsmasq configuration, on the same commit-confirm path.
	 *
	 * Applying one means restarting dnsmasq -- SIGHUP does not re-read
	 * the config file, measured rather than assumed -- so a bad
	 * configuration takes the network's DHCP with it until something puts
	 * the old one back. That is what the rollback timer is for.
	 */
	/* The lease script that lets the panel say what a device is
	 * (1.91.8), found beside the other binaries. */
	deviceScript, deviceUser := server.FindDeviceScript(c.Str("sbin_dir", "/usr/local/sbin"))
	/* Where the panel's dnsmasq settings live (1.106.0, decision 58): a
	 * file of their own in /etc/dnsmasq.d, so the confined broker need
	 * not write /etc itself. Moved there once from /etc/dnsmasq.conf, here,
	 * before the sandbox; see dnsmasqConfPath for a machine whose dnsmasq
	 * does not read that directory. */
	dnsmasqConf, chosen, dnsmasqWhy := dnsmasqConfPath(c)
	if dnsmasqWhy != "" {
		logger.Printf("WARNING: %s", dnsmasqWhy)
	}
	/* Only when the panel chose the place: a dnsmasq_conf in panel.conf
	 * is somebody's own arrangement -- and smoke's, which must not touch
	 * the host's /etc/dnsmasq.conf (review, 1.106.0). */
	if chosen && dnsmasqConf != legacyDnsmasqConf {
		dnsmasqConf = server.MoveDnsmasqConf(legacyDnsmasqConf, dnsmasqConf, logger)
	}
	/* The blocked names' one file (1.126.0): beside the panel's dnsmasq
	 * settings, a dot file so dnsmasq's conf-dir skips it. */
	blocklistFile := c.Str("blocklist_file", filepath.Join(filepath.Dir(dnsmasqConf), ".panel-blocked.servers"))
	/* dnsmasq's log: the same file in its settings and in the keeper
	 * below (1.158.0). */
	dnsLog := c.Str("dnsmasq_log", "/var/log/dnsmasq.log")
	server.RegisterUnreserve(reg, dhcpCtl)
	if err := server.RegisterDHCPVerbs(reg, server.DHCPConfig{
		ConfPath:      dnsmasqConf,
		LogFacility:   dnsLog,
		BlocklistFile: blocklistFile,
		EncryptedReady: func() bool {
			return server.PackageInstalled(c.Str("dpkg_status", "/var/lib/dpkg/status"), "dnscrypt-proxy")
		},
		/* The broker's, never a model's (1.92.1). The same key the
		 * blocklist verbs write to, so the two cannot point apart. */
		BlocklistDir:     c.Str("blocklist_dir", "/var/db/panel/blocklists"),
		StateDir:         c.Str("dhcp_state_dir", "/var/db/panel/dhcp"),
		ServiceCmd:       dnsmasqRestart(c),
		DnsmasqPath:      c.Str("dnsmasq_path", ""),
		LanIface:         c.Str("lan_iface", ""),
		LanAddr:          c.Str("lan_addr", ""),
		DeviceScript:     deviceScript,
		DeviceScriptUser: deviceUser,
		/* "panel" and the hostname, answered with the LAN address
		 * (1.91.15). */
		SelfNames: server.MachineNames(hostnameOrEmpty()),
		// Router off: dnsmasq is not written or started (1.96.0).
		Gate:    gate,
		Roles:   roles,
		Control: dhcpCtl,
		Logger:  logger,
		Auditor: auditor,
	}); err != nil {
		return err
	}

	/* The DNS log kept to today (1.158.0, decisions 255-258;
	 * internal/dnslog): started again at midnight and past 200 MB, the
	 * copies logrotate used to keep removed; at midnight, lookups logged
	 * "for today only" are switched off. Looked at every minute. */
	keeper := &dnslog.Keeper{
		Path:   dnsLog,
		Reopen: dnslog.ReopenPid(c.Str("dnsmasq_pidfile", "/run/dnsmasq/dnsmasq.pid")),
		Logger: logger,
		Midnight: func(context.Context) {
			if did, err := dhcpCtl.MidnightLog(); err != nil {
				logger.Printf("lookups logged for today only: %v", err)
			} else if did {
				logger.Printf("lookups logged for today only: switched off at midnight")
			}
		},
	}
	go keeper.Run(context.Background(), time.Minute)

	/* Installing and upgrading go through the installer (1.104.0). */
	jobs := installerOps(c, socketPath, who != nil, logger)

	/* Upgrading the panel from inside it.
	 *
	 * No verb takes a path: the upload arrives as a spool file panel-api
	 * writes, and the broker reads a fixed location. A verb that accepted
	 * a path would be "stage any file on this machine as a release".
	 */
	if err := server.RegisterUpgradeVerbs(reg, server.UpgradeConfig{
		SbinDir: c.Str("sbin_dir", "/usr/local/sbin"),
		/* The share ROOT, not web_dir.
		 *
		 * A release's share/ holds web/ and modules/ side by side, and
		 * install.sh copies it to /usr/local/share/panel. Pointing this
		 * at web_dir copied it one level too deep: web/ ended up
		 * containing web/ and modules/, and the panel served a directory
		 * listing of them instead of the interface.
		 *
		 * Derived from web_dir rather than configured separately, so the
		 * two cannot disagree -- a second key would be a second thing to
		 * get wrong, which is what this tree keeps finding.
		 */
		ShareDir: filepath.Dir(c.Str("web_dir", "/usr/local/share/panel/web")),
		WorkDir:  c.Str("upgrade_dir", "/var/db/panel/upgrade"),
		Version:  version,
		// panel-api writes the upload; everything else here is root's.
		SpoolOwner: c.Str("panel_user", "_panel"),
		/* How the panel restarts itself, so an upgrade does not send
		 * somebody to a terminal. Configurable because a machine that
		 * runs the panel some other way should say so rather than have
		 * this guess. */
		ServiceCmd: serviceCmd(c),
		Ops:        jobs,
		Logger:     logger,
		Auditor:    auditor,
	}); err != nil {
		return err
	}

	/* Backups.
	 *
	 * Every path comes from panel.conf here, and none from the caller:
	 * the verb reads what configuration names and nothing else, so that
	 * the request cannot turn it into "encrypt any file on this appliance
	 * and hand it back".
	 *
	 * `-f` is honoured rather than assuming /etc/panel/panel.conf, since
	 * a backup that silently saved a configuration file the panel is not
	 * running from would be a backup of the wrong machine.
	 */
	/* The modules a restore switches, after the restart that follows it
	 * (1.146.0, decision 225); it is given the installer below. */
	restoreModules := server.NewRestoreModules(gate, c.Str("restore_dir", "/var/db/panel/restore"), logger)
	if err := server.RegisterBackupVerbs(reg, server.BackupConfig{
		Version:      version,
		LanIface:     c.Str("lan_iface", ""),
		Roles:        roles,
		PanelConf:    confPath,
		FirewallDir:  c.Str("fw_state_dir", "/var/db/panel/fw"),
		DHCPDir:      c.Str("dhcp_state_dir", "/var/db/panel/dhcp"),
		WGStateDir:   c.Str("wg_state_dir", "/var/db/panel/wg"),
		SplitDir:     c.Str("split_state_dir", "/var/db/panel/split"),
		WireGuardDir: c.Str("wg_dir", "/etc/wireguard"),
		WGIface:      c.Str("wg_iface", "wg0"),
		TLSCert:      c.Str("tls_cert", "/etc/panel/panel.crt"),
		TLSKey:       c.Str("tls_key", "/etc/panel/panel.key"),
		BlocklistDir: c.Str("blocklist_dir", "/var/db/panel/blocklists"),
		RestoreDir:   c.Str("restore_dir", "/var/db/panel/restore"),
		Gate:         gate,
		Modules:      restoreModules,
		Logger:       logger,
	}); err != nil {
		return err
	}

	/* The Wi-Fi access point (1.145.0): hostapd's file through
	 * commit-confirm, and -- the radio being the home network's port --
	 * its address through the interfaces below. Before them (1.213.0): a
	 * change to the ports undone at start, once the interfaces can be
	 * changed, writes this file again too. */
	if _, err := server.RegisterWiFiVerbs(reg, server.WiFiConfig{
		ConfPath:      c.Str("hostapd_conf", "/etc/hostapd/hostapd.conf"),
		StateDir:      c.Str("wifi_state_dir", "/var/db/panel/wifi"),
		Logger:        logger,
		Auditor:       auditor,
		SysRoot:       "/sys",
		BootConfig:    c.Str("boot_config", "/boot/firmware/config.txt"),
		Lan:           func() (string, string) { return roles.Lan(), roles.LanAddr() },
		Ifaces:        ifaces,
		InterfacesDir: filepath.Join(filepath.Dir(c.Str("interfaces_conf", "/etc/network/interfaces")), "interfaces.d"),
		Bridge: func(iface string) string {
			if roles.Lan() == server.LANBridge && roles.HomePort(iface) {
				return server.LANBridge
			}
			return ""
		},
		Control: wifiCtl,
	}); err != nil {
		return err
	}

	/* The access points (1.194.0): MikroTik APs, reached over the network
	 * with the panel's own login on each, kept here and nowhere else. */
	if err := server.RegisterAPVerbs(reg, server.APConfig{
		StateDir: c.Str("ap_state_dir", "/var/db/panel/ap"),
		Logger:   logger,
		Auditor:  auditor,
		/* A new access point (1.218.0) copies the panel's own Wi-Fi when
		 * it is on, and keeps its address on the panel's DHCP. */
		MainWiFi: func() (string, string, string, bool) {
			if !gate.Enabled("wifi") {
				return "", "", "", false
			}
			st, ok := wifiCtl.Settings()
			return st.SSID, st.Passphrase, st.Country, ok
		},
		Reserve: dhcpCtl.Reserve,
		/* The router's Isolated and Guest networks that are on (1.223.0):
		 * what the access points carry. */
		// The panel marks downloads while sharing the line is on (1.227.0).
		Marking: shaping.Marking,
		Networks: func() map[string]int {
			out := map[string]int{}
			if networksOn != nil {
				for _, n := range networksOn() {
					out[n.ID] = n.VLAN
				}
			}
			return out
		},
	}); err != nil {
		return err
	}

	/* Blocklist files, which the broker writes and panel-api decides.
	 *
	 * The metadata -- what is configured, when it last fetched -- is in
	 * SQLite, which only panel-api can write. The files are in a directory
	 * root owns. Neither tier can do both, which is the design: the api
	 * decides what should be blocked, the broker is told to write it.
	 */
	/* The VPN tunnel.
	 *
	 * wg-quick has no check mode, so wgconf.Validate is the only thing
	 * between a bad model and an interface left half up -- and wg-quick
	 * does not unwind a failed bring-up. VerifyCmd asks `wg show`
	 * afterwards, because an interface that exists and does not route
	 * looks like success to an exit code.
	 */
	/* Handed from the VPN subject to the split one, so split tunnelling
	 * can set `Table = off` through the tunnel's own commit manager
	 * rather than writing its file. Registration order matters: the VPN
	 * subject fills this in, and the split subject is registered after. */
	var applyTunnel func(ctx context.Context, body string) error
	/* And the other way, for deleting the tunnel (1.91.12): the split
	 * subject hands back a function that clears it. Called through the
	 * closure below because it is filled in after this registration. */
	var clearSplit func(ctx context.Context) (bool, error)
	/* And split tunnelling's pause and resume, for disabling and enabling
	 * the VPN module (1.92.0) -- filled in the same way. */
	var pauseSplit, resumeSplit func(ctx context.Context) error
	/* And the same three, and applying a configuration, for any tunnel
	 * by its interface (1.211.0): the tunnels after the first, wg1 to
	 * wg7, each dialing out with devices of its own. */
	var applyTunnelFor func(ctx context.Context, iface, body string) error
	var clearSplitFor func(ctx context.Context, iface string) (bool, error)
	var pauseSplitFor, resumeSplitFor func(ctx context.Context, iface string) error
	extraTunnels := extraTunnelIfaces(c.Str("wg_iface", "wg0"))
	var extraSplit []server.SplitTunnel
	for _, iface := range extraTunnels {
		extraSplit = append(extraSplit, server.SplitTunnel{Iface: iface,
			WGConfPath: filepath.Join(c.Str("wg_dir", "/etc/wireguard"), iface+".conf")})
	}

	if err := server.RegisterWireguardVerbs(reg, server.WireguardConfig{
		ExportApply: func(fn func(ctx context.Context, body string) error) {
			applyTunnel = fn
		},
		Dir:         c.Str("wg_dir", "/etc/wireguard"),
		Interface:   c.Str("wg_iface", "wg0"),
		WgQuickPath: c.Str("wg_quick_path", ""),
		WgPath:      c.Str("wg_path", ""),
		StateDir:    c.Str("wg_state_dir", "/var/db/panel/wg"),
		ClearSplit: func(ctx context.Context) (bool, error) {
			if clearSplit == nil {
				return false, nil
			}
			return clearSplit(ctx)
		},
		Gate: gate,
		PauseSplit: func(ctx context.Context) error {
			if pauseSplit == nil {
				return nil
			}
			return pauseSplit(ctx)
		},
		ResumeSplit: func(ctx context.Context) error {
			if resumeSplit == nil {
				return nil
			}
			return resumeSplit(ctx)
		},
		IPPath:  c.Str("ip_path", ""),
		Logger:  logger,
		Auditor: auditor,
		// Up at start, unless taken down on the VPN page (1.134.0, decision 182).
		UpAtStart: c.Bool("vpn_up_at_start", true),
		Extra:     extraTunnels,
		ClearSplitFor: func(ctx context.Context, iface string) (bool, error) {
			if clearSplitFor == nil {
				return false, nil
			}
			return clearSplitFor(ctx, iface)
		},
		PauseSplitFor: func(ctx context.Context, iface string) error {
			if pauseSplitFor == nil {
				return nil
			}
			return pauseSplitFor(ctx, iface)
		},
		ResumeSplitFor: func(ctx context.Context, iface string) error {
			if resumeSplitFor == nil {
				return nil
			}
			return resumeSplitFor(ctx, iface)
		},
		ExportApplyFor: func(fn func(ctx context.Context, iface, body string) error) {
			applyTunnelFor = fn
		},
	}); err != nil {
		return err
	}

	/* Split tunnelling, beside the tunnel it routes to.
	 *
	 * Its own state directory: the list of clients is not part of the
	 * WireGuard configuration -- WireGuard knows nothing about it -- and
	 * mixing them would mean a tunnel model carrying something wg-quick
	 * would never write.
	 */
	if err := server.RegisterSplitVerbs(reg, server.SplitConfig{
		StateDir:    c.Str("split_state_dir", "/var/db/panel/split"),
		NftPath:     c.Str("nft_path", ""),
		IPPath:      c.Str("ip_path", ""),
		TunnelIface: c.Str("wg_iface", "wg0"),
		/* The same file the VPN subject writes, read to find the far end
		 * that has to stay OFF the tunnel. */
		WGConfPath: filepath.Join(c.Str("wg_dir", "/etc/wireguard"),
			c.Str("wg_iface", "wg0")+".conf"),
		Apply: applyTunnel,
		ExportClear: func(fn func(ctx context.Context) (bool, error)) {
			clearSplit = fn
		},
		ExportPause: func(pause, resume func(ctx context.Context) error) {
			pauseSplit, resumeSplit = pause, resume
		},
		Extra:    extraSplit,
		ApplyFor: applyTunnelFor,
		ExportClearFor: func(fn func(ctx context.Context, iface string) (bool, error)) {
			clearSplitFor = fn
		},
		ExportPauseFor: func(pause, resume func(ctx context.Context, iface string) error) {
			pauseSplitFor, resumeSplitFor = pause, resume
		},
		Gate:   gate,
		Logger: logger,
	}); err != nil {
		return err
	}

	/* Encrypted DNS (1.127.0): the watch that falls back to the plain
	 * servers while dnscrypt-proxy does not answer, through the blocked
	 * names' file. */
	threads := 1
	if runtime.NumCPU() >= 2 {
		threads = 2
	}
	/* The interfaces file, which nothing owned until 1.22.1.
	 *
	 * ifupdown has no dry run, so this is the subject with the least to
	 * check and the most to lose: the rollback timer is the protection
	 * rather than a second line of defence.
	 */
	if err := server.RegisterInterfaceVerbs(reg, server.InterfacesConfig{
		ConfPath:   c.Str("interfaces_conf", "/etc/network/interfaces"),
		StateDir:   c.Str("interfaces_state_dir", "/var/db/panel/net"),
		IfupPath:   c.Str("ifup_path", ""),
		IfdownPath: c.Str("ifdown_path", ""),
		Logger:     logger,
		Auditor:    auditor,
		Control:    ifaces,
	}); err != nil {
		return err
	}

	resolver := server.NewResolver(server.ResolverConfig{
		Want: unboundWanted,
		Routing: func() bool {
			return gate.Enabled("router") && gate.Enabled("dhcp") && gate.Enabled("dns")
		},
		Model: dhcpCtl.Model,
		Home: func() (netip.Addr, netip.Prefix, bool) {
			lan := c.Str("lan_iface", "")
			if roles != nil && roles.Lan() != "" {
				lan = roles.Lan()
			}
			return lanPrefix(lan)
		},
		Networks: func() []netzones.Network {
			if networksOn == nil {
				return nil
			}
			return networksOn()
		},
		SelfNames:      server.MachineNames(hostnameOrEmpty()),
		BlocklistDir:   c.Str("blocklist_dir", "/var/db/panel/blocklists"),
		StateDir:       c.Str("dhcp_state_dir", "/var/db/panel/dhcp"),
		ConfPath:       c.Str("unbound_conf", unboundconf.ConfPath),
		LogGroup:       "_panel-dns",
		DnsmasqChanged: dhcpCtl.Ensure,
		NetworksChanged: func(ctx context.Context) {
			if networksMatch != nil {
				networksMatch(ctx)
			}
		},
		LeaseFiles: []string{"/var/lib/misc/dnsmasq.leases", "/var/lib/misc/panel-networks.leases"},
		Run:        server.RunOutside,
		Threads:    threads,
		CertBundle: caBundle(),
		Logger:     logger,
	})
	server.RegisterResolverVerbs(reg, resolver)
	server.RegisterAdblockVerbs(reg, resolver)
	gate.OnChange(func(context.Context, string, string) { resolver.Kick() })
	go resolver.Run(context.Background())
	/* Unbound's lookups' log, kept to today as dnsmasq's is: emptied by a
	 * command outside the sandbox, which does not reach /var/log. */
	unboundKeeper := &dnslog.Keeper{
		Path: unboundconf.LogPath,
		Empty: func(path, marker string) error {
			out, err := server.RunOutside(context.Background(), []string{"/bin/sh", "-c",
				`: > "$1" && printf '%s' "$2" >> "$1"`, "sh", path, marker})
			if err != nil {
				return fmt.Errorf("%v: %s", err, strings.TrimSpace(out))
			}
			return nil
		},
		Reopen: func() error {
			if !server.BehindUnbound() {
				return nil
			}
			_, err := server.RunOutside(context.Background(), []string{"unbound-control", "log_reopen"})
			return err
		},
		Logger: logger,
	}
	go unboundKeeper.Run(context.Background(), time.Minute)

	var blockCfg server.BlocklistConfig
	dpkgStatus := c.Str("dpkg_status", "/var/lib/dpkg/status")
	encDNS := server.NewEncryptedDNS(server.EncryptedDNSConfig{
		Model: dhcpCtl.Upstream,
		Reload: func(context.Context) error {
			_, err := server.ReloadBlocklists(blockCfg)
			return err
		},
		Installed: func() bool { return server.PackageInstalled(dpkgStatus, "dnscrypt-proxy") },
		Logger:    logger,
	})
	blockCfg = server.BlocklistConfig{
		Dir:         c.Str("blocklist_dir", "/var/db/panel/blocklists"),
		File:        blocklistFile,
		DnsmasqPath: c.Str("dnsmasq_path", ""),
		Logger:      logger,
		Auditor:     auditor,
		Upstream:    encDNS.Upstream,
		Lists:       resolver.ReloadLists,
	}
	if err := server.RegisterBlocklistVerbs(reg, blockCfg); err != nil {
		return err
	}
	/* Containers (1.107.0): Podman, through its own API socket, which
	 * systemd starts -- so the containers run outside this sandbox. */
	var containersOn [][]string
	if v := c.List("containers_on"); len(v) > 0 {
		containersOn = [][]string{v}
	}
	server.RegisterContainersVerbs(reg, server.ContainersConfig{
		Socket:    c.Str("containers_socket", ""),
		OnCmds:    containersOn,
		Systemctl: c.List("containers_systemctl"),
		Gate:      gate,
		Logger:    logger,
	})
	server.RegisterModuleVerbs(reg, gate)
	server.RegisterProfileVerbs(reg, gate)
	/* Installing a module's packages, and removing them (1.94.0; step 2
	 * of design/appliances.md). The bundle upload shares the upgrade's
	 * spool, which the master makes the web tier's to write: no verb
	 * takes a path. */
	inst := server.NewInstaller(server.InstallConfig{
		StateDir: filepath.Dir(c.Str("modules_state", "/var/db/panel/modules/state.json")),
		Spool:    filepath.Join(c.Str("upgrade_dir", "/var/db/panel/upgrade"), "spool", "bundle.tar.gz"),
		SpoolUID: server.SpoolUID(c.Str("panel_user", "_panel")),
		Keyring:  c.Str("debian_keyring", "/usr/share/keyrings/debian-archive-keyring.gpg"),
		Ops:      jobs,
		Logger:   logger,
	}, gate)
	server.RegisterInstallVerbs(reg, inst)
	restoreModules.SetInstaller(inst)
	/* Half a minute in, as the rest of the broker is up and Router has
	 * settled what it had pending; then whenever an undo asks. */
	go restoreModules.Run(context.Background(), 30*time.Second)
	// This machine onto a disk from the browser, while it runs live (1.139.0).
	server.RegisterMachineVerbs(reg, server.MachineConfig{Installer: inst})
	encDNS.SetInstaller(inst)
	server.RegisterEncryptedDNSVerbs(reg, encDNS)
	go encDNS.Run(context.Background())
	/* Debian's updates, each night in this machine's slot unless switched
	 * off, and whether a restart is needed (1.129.0; os_updates.go). */
	osUpdates := server.NewOSUpdates(server.OSUpdatesConfig{
		Installer: inst, Auditor: auditor, Logger: logger,
		Pending: func() bool {
			st, err := upgrade.ReadState(upgrade.Config{WorkDir: c.Str("upgrade_dir", "/var/db/panel/upgrade")})
			return err != nil || st != nil
		},
	})
	server.RegisterOSUpdatesVerbs(reg, osUpdates)
	// The panel's own services, watched (1.207.0): one restarting over and over is said.
	server.RegisterServicesVerbs(reg, server.ServicesConfig{})
	if c.Bool("os_updates", true) {
		go osUpdates.Run(context.Background())
	}
	/* What an update added to a module that is on, installed by itself
	 * once the update is confirmed (1.118.0; catchup.go). A minute's
	 * wait first: the installer is started beside this process. */
	if c.Bool("modules_catch_up", true) {
		upgradeDir := c.Str("upgrade_dir", "/var/db/panel/upgrade")
		go inst.CatchUp(context.Background(), server.CatchUpConfig{
			Version: version,
			Pending: func() bool {
				st, err := upgrade.ReadState(upgrade.Config{WorkDir: upgradeDir})
				return err != nil || st != nil
			},
			First: time.Minute,
		})
	}
	/* Apps (1.109.0; Media before it): the applications the installer
	 * sets up from the catalogue, and what the panel keeps of them.
	 * apps_urls, apps_folders and apps_systemctl are for tests:
	 * "jellyfin=http://127.0.0.1:1234", "media=/srv/x". */
	if t := os.Getenv("PANEL_TEST_APPS_TRUST"); t != "" {
		logger.Printf("WARNING: apps are treated as certified because a test says so (PANEL_TEST_APPS_TRUST=%s), not for real", t)
	}
	server.RegisterAppsVerbs(reg, server.AppsConfig{
		StateDir:      c.Str("apps_state_dir", "/var/db/panel/apps"),
		MediaStateDir: c.Str("media_state_dir", "/var/db/panel/media"),
		DataRoot:      os.Getenv("PANEL_TEST_APPS_DIR"),
		URLs:          pairs(c.List("apps_urls")),
		// Stand-ins run as whoever runs the test; the real apps as their own.
		CheckListener: c.Str("apps_urls", "") == "",
		Folders:       pairs(c.List("apps_folders")),
		Version:       version,
		Systemctl:     c.List("apps_systemctl"),
		// The mount units: the shares other panels gave this one (1.182.0).
		UnitDir:   c.Str("nas_units", ""),
		Installer: inst,
		Gate:      gate,
		Logger:    logger,
		// The NAS module's disks, for an app's folders and data (1.115.0); tests' own.
		DiskUnits: c.Str("nas_units", ""),
		DiskProc:  c.Str("nas_proc", ""),
		/* The machine's name servers followed (1.137.0): an app restarted
		 * when they change; apps_dns_every = 0 turns it off. */
		ResolvConf: c.Str("apps_resolv_conf", "/etc/resolv.conf"),
		DNSEvery:   c.Dur("apps_dns_every", 30*time.Second),
	})

	/* The NAS (1.115.0): the disks, read here from /sys, /proc and udev's
	 * records; formatted, mounted and ejected by the installer. nas_sys,
	 * nas_proc, nas_run and nas_units are for tests. */
	server.RegisterNASVerbs(reg, server.NASConfig{
		Roots: nas.Roots{Sys: c.Str("nas_sys", nas.Machine.Sys), Proc: c.Str("nas_proc", nas.Machine.Proc),
			Run: c.Str("nas_run", nas.Machine.Run)},
		UnitDir:   c.Str("nas_units", ""),
		Installer: inst,
		Gate:      gate,
		Logger:    logger,
		/* Mirrors and the monthly checks (1.119.0): looked at every
		 * minute, and the installer asked to tend when there is something
		 * to (installer/mirror.go). */
		Tend: time.Minute,
		// Shares (1.116.0). For tests: where its state and Samba's
		// configuration go, the passwd read, the tools run.
		StateDir:  c.Str("nas_state_dir", ""),
		SmbConf:   c.Str("nas_smb_conf", ""),
		Passwd:    c.Str("nas_passwd", ""),
		Systemctl: c.List("nas_systemctl"),
		Useradd:   c.Str("nas_useradd", ""),
		Userdel:   c.Str("nas_userdel", ""),
		Groupadd:  c.Str("nas_groupadd", ""),
		// Who is using the shares (1.168.0): for tests, a stand-in.
		Smbstatus: c.List("nas_smbstatus"),
	})

	/* SSH access for panel administrators (1.93.0). The verbs only act on
	 * Linux accounts the panel made or was told to take over; see
	 * internal/broker/server/sshuser_verbs.go. `ssh_accounts = false`
	 * leaves them out entirely, and the Accounts page says so. */
	if c.Bool("ssh_accounts", true) {
		server.RegisterSSHAccountVerbs(reg, server.SSHAccountsConfig{
			StateDir: c.Str("ssh_state_dir", "/var/db/panel/ssh"),
			KeysDir:  c.Str("ssh_keys_dir", "/etc/ssh/panel_keys"),
			DropIn:   c.Str("ssh_dropin", "/etc/ssh/sshd_config.d/10-panel-accounts.conf"),
			Logger:   logger,
		})
	}
	logger.Printf("verb table: %d verbs registered", len(reg.List()))
	/* The net module's group may send echoes, for its line checks
	 * (1.145.1, decision 220; its own account's group since 1.147.0). */
	if said, err := server.EnsurePingGroup(c.Str("ping_group_range", "/proc/sys/net/ipv4/ping_group_range"),
		c.Str("sysctl_dir", "/etc/sysctl.d"), groupOfModule(callers, "net")); err != nil {
		logger.Printf("WARNING: pings for the line checks: %v", err)
	} else if said != "" {
		logger.Printf("%s", said)
	}

	srv, err := server.New(server.Config{
		SocketPath:  socketPath,
		SocketGroup: gid,
		SocketMode:  0o660,
		Callers:     callers,
		Registry:    reg,
		Auditor:     auditor,
		CallTimeout: c.Dur("broker_call_timeout", 30*time.Second),
		Enter:       gate.Enter,
		WhoIs:       who,
		Logger:      logger,
	})
	if err != nil {
		return err
	}
	if inherit.Supervised() {
		ln, err := inherit.Listener("broker")
		if err != nil {
			return err
		}
		if err := srv.Adopt(ln); err != nil {
			return err
		}
		logger.Printf("adopted the listener on %s from the master", socketPath)
	} else {
		if err := srv.Listen(); err != nil {
			return fmt.Errorf("listen on %s: %w", socketPath, err)
		}
		logger.Printf("listening on %s", socketPath)
	}

	prepareEtc(c, dnsmasqConf, logger)
	if err := applySandbox(c, auditPath, dnsmasqConf, reg, who != nil, logger); err != nil {
		return err
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		s := <-sig
		logger.Printf("caught %s, shutting down", s)
		srv.Close()
	}()

	return srv.Serve()
}

/* applySandbox confines the broker (1.104.0; design/appliances.md,
 * decisions 53-56).
 *
 * # WHY NOW, AND WHY NOT BEFORE
 *
 * Until 1.103.0 the broker told its callers apart by reading
 * /proc/<pid>/exe, which Landlock forbids a confined process to do for a
 * process outside its domain -- so it was never confined. Since 1.103.0 the
 * master says who is calling (whois), and since 1.104.0 the jobs a
 * confined process cannot do -- packages, whose scripts write anywhere, and
 * upgrades, which replace what root runs -- are the installer's. So it is
 * confined whenever the master started it. A broker started by hand has
 * neither, and is not.
 *
 * # WHAT IT KEEPS, AND WHAT THAT IS WORTH (1.106.0, decision 58)
 *
 * It writes the subjects' own places and nothing else: /etc/panel,
 * /etc/dnsmasq.d, /etc/network, /etc/wireguard, /etc/sysctl.d, the
 * panel's SSH keys and sshd's drop-in directory, /proc/sys/net, /tmp (a
 * shell's here-document), and its state directories. The tools that
 * wrote elsewhere run through systemd-run: ifupdown, wg-quick and
 * resolvconf, useradd and chpasswd and the rest, and systemctl enable.
 *
 * Taken away: /etc outside those (apt's settings, which the unconfined
 * installer reads; cron; systemd's units; sudoers; ld.so.preload;
 * /etc/passwd and /etc/shadow), /run, /home, /var/log, /proc outside
 * /proc/sys/net; the programs root runs -- /usr, /usr/local/sbin -- and
 * /boot, /root, /opt, /srv; running anything outside /usr.
 *
 * What that is worth, plainly. It limits where a MISTAKE in the broker can
 * write -- a path built wrong, a name not checked. It is not a wall against
 * code running inside the broker: that code can ask systemd-run for a
 * root shell, as this broker does for ifup. And each place it keeps
 * leads to root running something by design: panel.conf (the master and
 * the installer read their paths from it), a dnsmasq dhcp-script, an
 * ifupdown hook, a WireGuard PostUp, a sysctl, an sshd setting. A wrong
 * write there is a wrong write to the thing the subject exists to
 * configure. README.md says the same.
 *
 * broker_unveil = no turns it off (decision 55), and says so.
 */
func applySandbox(c *conf.Conf, auditPath, dnsmasqConf string, reg *server.Registry, identified bool, logger *log.Logger) error {
	sandbox.PreloadTimezone()
	if !sandbox.Supported() {
		logger.Printf("WARNING: the sandbox (Landlock) is unavailable on this machine; running unsandboxed")
		return nil
	}
	if !identified {
		logger.Printf("sandbox: not applied: the master cannot be asked who is calling " +
			"(not started by it), so callers are identified through /proc, which Landlock would close")
		server.MarkSandboxed(false)
		return nil
	}
	if !c.Bool("broker_unveil", true) {
		logger.Printf("WARNING: broker_unveil = no; the broker is not confined")
		server.MarkSandboxed(false)
		return nil
	}

	/* Each verb declares what it needs, and the broker's own list says
	 * the rest (brokerPaths). */
	units := append(brokerPaths(c, auditPath, dnsmasqConf), reg.Unveils()...)
	failed := 0
	for _, u := range units {
		if err := sandbox.Unveil(u.Path, u.Perms); err != nil {
			logger.Printf("WARNING: unveil %s (%s): %v", u.Path, u.Perms, err)
			failed++
		}
	}
	logger.Printf("unveiled %d paths (%d failed)", len(units)-failed, failed)
	if err := sandbox.UnveilBlock(); err != nil {
		return fmt.Errorf("unveil block: %w", err)
	}
	/* What is in force: on a kernel without Landlock (the Pi) only
	 * no_new_privs is, and the broker does not claim to be confined
	 * (review, 1.104.0). */
	server.MarkSandboxed(sandbox.Available())
	/* Tools that start something long-lived go through systemd from now
	 * on (decision 56): started from here, it would be confined for life.
	 * Only where systemd runs the machine; elsewhere they run as before. */
	if initsystem.Detect("/") == initsystem.Systemd {
		server.SetOutsideSandbox(true)
		logger.Printf("sandbox: ifup and ifdown run through systemd-run, outside it")
		// And systemd-run needs the system bus (1.111.1).
		if _, err := os.Stat("/run/dbus/system_bus_socket"); err != nil {
			logger.Printf("WARNING: %s: install it (apt install dbus)", server.NoBusMessage)
		}
	}
	// What the kernel says is in force, not what was asked for.
	logger.Printf("sandbox: %s", sandbox.Applied())
	probes := []string{c.Str("sbin_dir", "/usr/local/sbin"), c.Str("upgrade_dir", "/var/db/panel/upgrade")}
	if dnsmasqConf != legacyDnsmasqConf {
		// /etc itself -- writable, and said so, on the one kind of machine
		// that keeps /etc/dnsmasq.conf (dnsmasqConfPath).
		probes = append(probes, "/etc")
	}
	probeSandbox(logger, probes...)
	return nil
}

/* brokerPaths is the broker's own part of its sandbox: the tools it runs,
 * the machine files its subjects and their tools write, and the panel's
 * own directories, from panel.conf. Verbs add what they declare. */
func brokerPaths(c *conf.Conf, auditPath, dnsmasqConf string) []server.UnveilPath {
	p := []server.UnveilPath{
		// Programs: to run them and read what they read. Not to write them.
		{Path: "/usr", Perms: "rx"},
		{Path: "/bin", Perms: "rx"}, {Path: "/sbin", Perms: "rx"},
		{Path: "/lib", Perms: "rx"}, {Path: "/lib64", Perms: "rx"},
		/* The machine's configuration: read. Written only in the subjects'
		 * own places, below (1.106.0, decision 58) -- not apt's settings,
		 * cron, systemd's units, sudoers or ld.so.preload. */
		{Path: "/etc", Perms: "r"},
		/* /run read: the tools that wrote there (wg-quick, resolvconf,
		 * ifupdown, useradd's locks) run through systemd-run now, and
		 * /run/systemd/system is where a unit would be dropped. */
		{Path: "/run", Perms: "r"},
		// A shell's here-document is a file in /tmp.
		{Path: "/tmp", Perms: "rwc"},
		/* /proc read; written only under /proc/sys/net -- ip_forward,
		 * wg-quick's src_valid_mark (review, 1.104.0: all of /proc
		 * writable reached kernel.core_pattern and sysrq-trigger). */
		{Path: "/proc", Perms: "r"},
		{Path: "/proc/sys/net", Perms: "rw"},
		{Path: "/sys", Perms: "r"},
		{Path: "/dev/null", Perms: "rw"},
	}
	/* The graphics chip's nodes, read (1.126.0): the apps that use it are
	 * checked against the machine at start. Only where there are some: the
	 * sandbox makes a directory it grants that is missing. */
	if _, err := os.Stat("/dev/dri"); err == nil {
		p = append(p, server.UnveilPath{Path: "/dev/dri", Perms: "r"})
	}
	p = append(p, []server.UnveilPath{
		{Path: "/dev/zero", Perms: "r"}, {Path: "/dev/urandom", Perms: "r"}, {Path: "/dev/random", Perms: "r"},
		{Path: "/dev/log", Perms: "rw"},
		// dpkg's status, apt's lists, dnsmasq's leases; and logs, which
		// the log verbs read. (useradd, which updated lastlog, runs
		// through systemd-run since 1.106.0.)
		{Path: "/var/lib", Perms: "r"},
		{Path: "/var/cache", Perms: "r"},
		{Path: "/var/log", Perms: "r"},
		/* dnsmasq's log, written: emptied at midnight and past 200 MB
		 * (1.158.0, internal/dnslog). The file only, not /var/log. */
		{Path: c.Str("dnsmasq_log", "/var/log/dnsmasq.log"), Perms: "rw"},
		// The panel's data is read; written only where a subject keeps its
		// own. NOT the upgrade directory: that is the installer's.
		{Path: "/var/db/panel", Perms: "r"},
		{Path: filepath.Dir(auditPath), Perms: "rwc"},
		{Path: c.Str("module_dir", "/usr/local/share/panel/modules"), Perms: "r"},
	}...)
	for _, k := range []struct{ key, def string }{
		{"fw_state_dir", "/var/db/panel/fw"},
		{"dhcp_state_dir", "/var/db/panel/dhcp"},
		{"interfaces_state_dir", "/var/db/panel/net"},
		{"wg_state_dir", "/var/db/panel/wg"},
		{"split_state_dir", "/var/db/panel/split"},
		{"wifi_state_dir", "/var/db/panel/wifi"},
		{"ap_state_dir", "/var/db/panel/ap"},
		{"blocklist_dir", "/var/db/panel/blocklists"},
		{"restore_dir", "/var/db/panel/restore"},
		{"wg_dir", "/etc/wireguard"},
	} {
		p = append(p, server.UnveilPath{Path: c.Str(k.key, k.def), Perms: "rwc"})
	}
	p = append(p, server.UnveilPath{
		Path: filepath.Dir(c.Str("modules_state", "/var/db/panel/modules/state.json")), Perms: "rwc"})
	/* A file is replaced by writing its neighbour and renaming: the
	 * directory it is in. These are the subjects' own places in /etc:
	 * /etc/panel (the firewall's ruleset, panel.conf and the certificate,
	 * which a restore writes), /etc/dnsmasq.d, /etc/network. */
	for _, f := range []string{
		c.Str("fw_conf", "/etc/panel/nftables.conf"),
		dnsmasqConf,
		c.Str("interfaces_conf", "/etc/network/interfaces"),
		// hostapd's file (1.145.0): /etc/hostapd, made here if hostapd is not installed yet.
		c.Str("hostapd_conf", "/etc/hostapd/hostapd.conf"),
		// The blocked names' file (1.126.0): beside dnsmasqConf unless panel.conf says otherwise.
		c.Str("blocklist_file", filepath.Join(filepath.Dir(dnsmasqConf), ".panel-blocked.servers")),
	} {
		p = append(p, server.UnveilPath{Path: filepath.Dir(f), Perms: "rwc"})
	}
	/* panel.conf's own directory: a restore writes it, and so does
	 * switching Router on, which records the LAN (review, 1.106.0; the
	 * same as fw_conf's on a Debian install, /etc/panel). */
	if c.Path() != "" {
		p = append(p, server.UnveilPath{Path: filepath.Dir(c.Path()), Perms: "rwc"})
	}
	// Forwarding and split tunnelling's settings for the next boot.
	p = append(p, server.UnveilPath{Path: "/etc/sysctl.d", Perms: "rwc"})
	/* Only where sshd is installed (review, 1.106.0): the sandbox makes a
	 * missing directory it grants, and a /etc/ssh made here would read as
	 * openssh being installed. */
	dropIn := filepath.Dir(c.Str("ssh_dropin", "/etc/ssh/sshd_config.d/10-panel-accounts.conf"))
	if _, err := os.Stat(filepath.Dir(dropIn)); err != nil {
		return p
	}
	if c.Bool("ssh_accounts", true) {
		/* The panel's keys and its sshd settings. The accounts themselves
		 * (useradd, chpasswd, ...) are made through systemd-run since
		 * 1.106.0, so neither /etc/passwd's directory nor /home is here. */
		p = append(p,
			server.UnveilPath{Path: c.Str("ssh_keys_dir", "/etc/ssh/panel_keys"), Perms: "rwc"},
			server.UnveilPath{Path: filepath.Dir(c.Str("ssh_dropin",
				"/etc/ssh/sshd_config.d/10-panel-accounts.conf")), Perms: "rwc"})
	}
	return p
}

/* probeSandbox checks the one thing confining the broker is most for:
 * that it cannot write where the programs root runs are, nor the release
 * the installer installs. Tried, not inferred -- a line saying "landlock"
 * is what was asked for, and this is what the kernel does. */
func probeSandbox(logger *log.Logger, dirs ...string) {
	for _, dir := range dirs {
		probe := filepath.Join(dir, ".panel-confinement-probe")
		f, err := os.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, os.ErrExist) {
			/* One left by an unconfined broker that stopped between the
			 * two calls below; removing it is itself a write. */
			if rerr := os.Remove(probe); rerr == nil {
				f, err = os.OpenFile(probe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			} else {
				err = rerr
			}
		}
		switch {
		case err == nil:
			f.Close()
			os.Remove(probe)
			if sandbox.Available() {
				logger.Printf("WARNING: sandbox: the broker can write %s, which it should not be able to", dir)
			} else {
				logger.Printf("sandbox: %s is writable: no landlock in this kernel", dir)
			}
		case errors.Is(err, os.ErrPermission):
			logger.Printf("sandbox: checked: writing %s is refused", dir)
		default:
			logger.Printf("sandbox: could not check %s: %v", dir, err)
		}
	}
}

/* dnsmasqRestart is the same question for the resolver.
 *
 * Detected for the same reason, and named separately because the two can
 * legitimately differ: a machine may run the panel under something unusual
 * while dnsmasq is an ordinary service, or the other way round.
 */
func dnsmasqRestart(c *conf.Conf) []string {
	if v := c.List("dnsmasq_restart"); len(v) > 0 {
		return v
	}
	return initsystem.RestartCmd(initsystem.Detect("/"), "dnsmasq")
}

/* dnsmasqSwitch is how switching Router starts or stops dnsmasq (1.96.0):
 * panel.conf's key (one command, its arguments separated by commas, as
 * dnsmasq_restart), or what this machine's init does. */
func dnsmasqSwitch(c *conf.Conf, key string, detect func(initsystem.Kind, string) [][]string) [][]string {
	if v := c.List(key); len(v) > 0 {
		return [][]string{v}
	}
	return detect(initsystem.Detect("/"), "dnsmasq")
}

/* serviceCmd is how the panel restarts itself.
 *
 * Configurable because a machine that runs the panel some other way should
 * say so rather than have this guess -- and defaulted because requiring it
 * in every panel.conf would be a line everybody copies and nobody reads.
 *
 * THE DEFAULT IS DETECTED, not assumed: systemd's restart where systemd
 * runs (internal/initsystem).
 *
 * A wrong default here is worse than no default. It fails at the one moment
 * it is needed -- after an upgrade has replaced the binaries, when the panel
 * is trying to come back as the new version -- and until then everything
 * looks fine. So an init this does not recognise yields no command at all
 * and the caller says so.
 */
func serviceCmd(c *conf.Conf) []string {
	if v := c.List("panel_service_cmd"); len(v) > 0 {
		return v
	}
	return initsystem.RestartCmd(initsystem.Detect("/"), "panel")
}

/* parseCallers reads entries of the form "user:module" or
 * "user:module:/path/to/binary".
 *
 * The third field is what distinguishes the root modules from each other.
 * Without it a uid maps to every module that shares it, and all six
 * modules run as root -- so the firewall module could invoke a VPN verb
 * and the audit log could only ever say "sys,net,fw".
 *
 * Optional, so an existing panel.conf keeps working: a caller with no
 * path is trusted on its uid alone, exactly as before. The trade is
 * stated in the configuration file rather than left for somebody to
 * discover.
 */
/* parseCallers reads the callers. A module whose account is not there is
 * left out, and said in `skipped`, rather than stopping the broker
 * (1.147.0): the master makes each module's account, and one it could not
 * make leaves that module unable to start -- not the whole panel. Every
 * other mistake is refused. */
func parseCallers(entries []string) (callers []server.Caller, skipped []string, err error) {
	if len(entries) == 0 {
		return nil, nil, fmt.Errorf("broker_callers is empty; nobody would be able to reach the broker")
	}
	out := make([]server.Caller, 0, len(entries))
	for _, e := range entries {
		name, rest, ok := strings.Cut(e, ":")
		if !ok || name == "" || rest == "" {
			return nil, nil, fmt.Errorf("broker_callers: %q should look like \"user:module\"", e)
		}
		module, exec, _ := strings.Cut(rest, ":")
		if module == "" {
			return nil, nil, fmt.Errorf("broker_callers: %q names no module", e)
		}
		uid, err := lookupUID(name)
		if err != nil {
			if module == "core" {
				return nil, nil, err
			}
			skipped = append(skipped, fmt.Sprintf("module %s cannot reach the broker: %v", module, err))
			continue
		}
		/* A path that is not there is a configuration mistake worth
		 * refusing over: the module would be unable to reach the broker
		 * at all, and the symptom -- every page reporting nothing --
		 * says nothing about a path. */
		if exec != "" {
			if _, err := os.Stat(exec); err != nil {
				return nil, nil, fmt.Errorf("broker_callers: %q names a binary that is not there: %w",
					e, err)
			}
		}
		out = append(out, server.Caller{UID: uid, Module: module, Exec: exec})
	}
	return out, skipped, nil
}

/* groupOfModule is the primary group of the account a module's daemon
 * runs as, from the callers the master named; root's when it is not
 * known. */
func groupOfModule(callers []server.Caller, module string) int {
	for _, cl := range callers {
		if cl.Module != module {
			continue
		}
		u, err := user.LookupId(strconv.FormatUint(uint64(cl.UID), 10))
		if err != nil {
			return 0
		}
		gid, _ := strconv.Atoi(u.Gid)
		return gid
	}
	return 0
}

func lookupUID(name string) (uint32, error) {
	if n, err := strconv.ParseUint(name, 10, 32); err == nil {
		return uint32(n), nil
	}
	u, err := user.Lookup(name)
	if err != nil {
		return 0, fmt.Errorf("no such user %q: %w", name, err)
	}
	n, err := strconv.ParseUint(u.Uid, 10, 32)
	return uint32(n), err
}

func lookupGID(name string) (int, error) {
	if n, err := strconv.Atoi(name); err == nil {
		return n, nil
	}
	g, err := user.LookupGroup(name)
	if err != nil {
		return -1, fmt.Errorf("no such group %q: %w", name, err)
	}
	return strconv.Atoi(g.Gid)
}

// firstListenPort pulls the port out of the first listen directive.
//
// The panel can listen on several addresses; the day-zero ruleset needs a
// port to open and they are conventionally the same port on each. Falls
// back rather than failing: a machine whose config this cannot parse should
// still boot with something reachable, and 443 is what the appliance's own
// panel.conf sets.
func firstListenPort(listens []string, fallback int) int {
	for _, l := range listens {
		if _, port, err := net.SplitHostPort(strings.TrimSpace(l)); err == nil {
			if n, err := strconv.Atoi(port); err == nil && n > 0 {
				return n
			}
		}
	}
	return fallback
}

/* moduleServices is the ports the installed modules declare, by name
 * (1.95.0). A port that is not a number was refused by Validate. */
func moduleServices(c *conf.Conf) []server.OpenService {
	mods, _ := modreg.Discover(c.Str("module_dir", "/usr/local/share/panel/modules"))
	var out []server.OpenService
	for _, m := range mods {
		for _, p := range m.Provides {
			if n, err := strconv.Atoi(p.Port); err == nil {
				out = append(out, server.OpenService{Name: p.Name, Proto: p.Proto, Port: n})
			}
		}
	}
	return out
}

// moduleHostServices is every module's declared ports, for the base
// firewall of a device that is not a router (1.96.0).
func moduleHostServices(c *conf.Conf) []nftconf.HostService {
	mods, _ := modreg.Discover(c.Str("module_dir", "/usr/local/share/panel/modules"))
	var out []nftconf.HostService
	for _, m := range mods {
		for _, p := range m.Provides {
			out = append(out, nftconf.HostService{Module: m.ID, Name: p.Name, Proto: p.Proto, Port: p.Port, Scope: p.Scope})
		}
	}
	return out
}

/* moduleInfo is what the gate needs from the installed manifests.
 *
 * A manifest that fails to validate is left out here as it is by the
 * master and the web tier, so it is not a module anywhere. */
func moduleInfo(c *conf.Conf) []server.ModuleInfo {
	forced := map[string]bool{}
	for _, id := range modstate.Disabled(c.List("modules_disabled")) {
		forced[id] = true
	}
	mods, _ := modreg.Discover(c.Str("module_dir", "/usr/local/share/panel/modules"))
	out := make([]server.ModuleInfo, 0, len(mods))
	for _, m := range mods {
		out = append(out, server.ModuleInfo{
			ID: m.ID, Name: m.Name, Base: m.Base,
			Packages: m.Packages, ForcedOff: forced[m.ID],
			Group: m.Group, PartOf: m.PartOf, Requires: m.Requires, Hidden: m.Hidden,
			DefaultOff: m.DefaultOff,
		})
	}
	return out
}

// hostnameOrEmpty is os.Hostname without the error: a machine whose
// hostname cannot be read still answers to "panel".
func hostnameOrEmpty() string {
	h, _ := os.Hostname()
	return h
}

/* whoIs asks the master who is calling (1.103.0, decision 53), over the
 * line it passed at start; nil for a broker started by hand, which reads
 * the caller's binary as before. */
func whoIs(logger *log.Logger) func(int32) (string, error) {
	if !inherit.Has("whois") {
		logger.Printf("callers: identified by their binaries (no master to ask)")
		return nil
	}
	conn, err := inherit.Conn("whois")
	if err != nil {
		logger.Printf("WARNING: callers: the master's line is not usable (%v); identified by their binaries", err)
		return nil
	}
	c := whois.NewClient(conn)
	logger.Printf("callers: identified by the master")
	return c.Who
}

/* installerOps is who installs and upgrades (1.104.0; decision 54): the
 * installer the master started, when there is a master -- the broker is
 * confined then, and a package's scripts started from here would be
 * confined with it. A broker started by hand does the jobs itself (nil),
 * and is not confined either. */
func installerOps(c *conf.Conf, brokerSock string, identified bool, logger *log.Logger) installer.Ops {
	if !identified {
		logger.Printf("installing and upgrading: done here (no master, so no installer)")
		return nil
	}
	path := c.Str("installer_socket", filepath.Join(filepath.Dir(brokerSock), "installer.sock"))
	logger.Printf("installing and upgrading: by panel-installd, on %s", path)
	return &installer.Client{Path: path}
}

// legacyDnsmasqConf is where the panel wrote dnsmasq's settings until 1.106.0.
const legacyDnsmasqConf = "/etc/dnsmasq.conf"

// dnsmasqDefaults is Debian's /etc/default/dnsmasq, replaced in a test.
var dnsmasqDefaults = "/etc/default/dnsmasq"

/* dnsmasqConfPath is where the panel writes dnsmasq's settings, and, when
 * that is not where it would like, why (1.106.0, decision 58).
 *
 * panel.conf's dnsmasq_conf, if it says. Otherwise /etc/dnsmasq.d/panel.conf
 * -- a directory of its own, so the confined broker writes that directory
 * and not /etc. Debian's dnsmasq reads it: its unit runs dnsmasq with
 * `-7 $CONFIG_DIR`, and /etc/default/dnsmasq sets CONFIG_DIR to
 * /etc/dnsmasq.d (read from the package at 1.106.0). A machine where that
 * line has been taken out would not read the file at all, and would run
 * dnsmasq on its stock settings: that one keeps /etc/dnsmasq.conf, and
 * with it /etc writable, and says so. */
func dnsmasqConfPath(c *conf.Conf) (path string, chosen bool, why string) {
	if v := c.Str("dnsmasq_conf", ""); v != "" {
		return v, false, ""
	}
	const dir = "/etc/dnsmasq.d"
	b, err := os.ReadFile(dnsmasqDefaults)
	if err != nil {
		/* No Debian dnsmasq package yet (Router never switched on): the
		 * package's own default, which reads the directory, is what it
		 * will get. */
		return dir + "/panel.conf", true, ""
	}
	/* The last CONFIG_DIR= wins, as it does when the shell reads the file
	 * (review, 1.106.0). */
	reads := false
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		v, ok := strings.CutPrefix(line, "CONFIG_DIR=")
		if !ok {
			continue
		}
		first := strings.TrimRight(strings.Split(strings.Trim(v, `"'`), ",")[0], "/")
		reads = first == dir
	}
	if reads {
		return dir + "/panel.conf", true, ""
	}
	return legacyDnsmasqConf, true, dnsmasqDefaults + " does not have dnsmasq read " + dir +
		", so its settings stay in " + legacyDnsmasqConf + " and the broker may write all of /etc"
}

/* prepareEtc makes the broker's places in /etc that are not there yet, with
 * the modes their owners give them, before the sandbox (review, 1.106.0).
 *
 * The sandbox cannot grant a directory that does not exist, so it makes
 * one -- 0750, which is wrong in /etc: sshd reads a user's key file in
 * /etc/ssh/panel_keys as that user, and could not. And one made after the
 * sandbox (a package installed later: dnsmasq for Router, wireguard-tools
 * for the VPN) would be outside it until the next start. */
func prepareEtc(c *conf.Conf, dnsmasqConf string, logger *log.Logger) {
	type etcDir struct {
		path string
		mode os.FileMode
	}
	dirs := []etcDir{
		{"/etc/sysctl.d", 0o755},
		{c.Str("wg_dir", "/etc/wireguard"), 0o700}, // as wireguard-tools makes it
	}
	if dnsmasqConf != legacyDnsmasqConf {
		dirs = append(dirs, etcDir{filepath.Dir(dnsmasqConf), 0o755})
	}
	dropIn := filepath.Dir(c.Str("ssh_dropin", "/etc/ssh/sshd_config.d/10-panel-accounts.conf"))
	if _, err := os.Stat(filepath.Dir(dropIn)); err == nil && c.Bool("ssh_accounts", true) {
		dirs = append(dirs, etcDir{dropIn, 0o755},
			etcDir{c.Str("ssh_keys_dir", "/etc/ssh/panel_keys"), 0o755})
	}
	for _, d := range dirs {
		if _, err := os.Stat(d.path); err == nil {
			continue
		}
		if err := os.MkdirAll(d.path, d.mode); err != nil {
			logger.Printf("WARNING: could not make %s: %v", d.path, err)
		}
	}
}

// pairs reads "key=value" entries; one without "=" is left out.
func pairs(list []string) map[string]string {
	out := map[string]string{}
	for _, e := range list {
		if k, v, ok := strings.Cut(e, "="); ok && k != "" {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

/* lanPrefix is the home network's address on lan and its prefix: the
 * interface's first IPv4 address, as the kernel has it now. */
func lanPrefix(lan string) (netip.Addr, netip.Prefix, bool) {
	if lan == "" {
		return netip.Addr{}, netip.Prefix{}, false
	}
	ifc, err := net.InterfaceByName(lan)
	if err != nil {
		return netip.Addr{}, netip.Prefix{}, false
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		return netip.Addr{}, netip.Prefix{}, false
	}
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok || n.IP.To4() == nil {
			continue
		}
		ip, _ := netip.AddrFromSlice(n.IP.To4())
		bits, _ := n.Mask.Size()
		return ip, netip.PrefixFrom(ip, bits).Masked(), true
	}
	return netip.Addr{}, netip.Prefix{}, false
}

// caBundle is Debian's CA file when it is there, for Unbound's DoT (1.201.1).
func caBundle() string {
	if _, err := os.Stat(unboundconf.CABundle); err != nil {
		return ""
	}
	return unboundconf.CABundle
}

/* extraTunnelIfaces are the tunnels after the first (1.211.0): wg1 to wg7,
 * or the seven next when the first is one of those. Eight in all. */
func extraTunnelIfaces(first string) []string {
	var out []string
	for i := 1; len(out) < 7 && i < 16; i++ {
		if iface := fmt.Sprintf("wg%d", i); iface != first {
			out = append(out, iface)
		}
	}
	return out
}
