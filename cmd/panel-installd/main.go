// Command panel-installd installs and removes modules' packages and upgrades
// the panel, for the broker (1.104.0; design/appliances.md, decision 54).
//
// The broker is confined, and whatever it starts is confined with it -- a
// package's maintainer scripts included. This process is not: the master
// starts it as root and it applies no sandbox, which is the reason it
// exists. What keeps it narrow instead is what it will do: a fixed set of
// jobs with every command line built here (internal/installer), for one
// caller -- the broker the master started, as the master says.
//
// It is only ever started by panel-masterd, and refuses to run otherwise:
// without the master there is nobody to say who is calling.
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"panel/internal/conf"
	"panel/internal/inherit"
	"panel/internal/installer"
	"panel/internal/nas"
	"panel/internal/upgrade"
	"panel/internal/whois"
)

// version is stamped by the Makefile.
var version = "dev"

func main() {
	confPath := flag.String("f", "/etc/panel/panel.conf", "configuration file")
	showVersion := flag.Bool("v", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("panel-installd", version)
		return
	}
	logger := log.New(os.Stderr, "installd: ", log.LstdFlags|log.Lmsgprefix)
	if err := run(*confPath, logger); err != nil {
		logger.Fatalf("fatal: %v", err)
	}
}

func run(confPath string, logger *log.Logger) error {
	c, err := conf.Load(confPath)
	if err != nil {
		return err
	}
	if os.Geteuid() != 0 && !c.Bool("allow_unprivileged_broker", false) {
		return fmt.Errorf("must run as root")
	}
	if !inherit.Has("whois") || !inherit.Has("installer") {
		return fmt.Errorf("panel-installd is started by panel-masterd only: " +
			"without the master nobody can say who is calling")
	}
	conn, err := inherit.Conn("whois")
	if err != nil {
		return fmt.Errorf("the master's line: %w", err)
	}
	who := whois.NewClient(conn)
	ln, err := inherit.Listener("installer")
	if err != nil {
		return err
	}

	upgradeDir := c.Str("upgrade_dir", "/var/db/panel/upgrade")
	uploader := c.Str("panel_user", "_panel")
	uid := installer.SpoolUID(uploader)
	if uid < 0 {
		logger.Printf("WARNING: no account %q; uploads are not checked for their owner", uploader)
	}
	local := installer.NewLocal(installer.Config{
		BundleSpool: filepath.Join(upgradeDir, "spool", "bundle.tar.gz"),
		UploadUID:   uid,
		Keyring:     c.Str("debian_keyring", "/usr/share/keyrings/debian-archive-keyring.gpg"),
		Upgrade: upgrade.Config{
			SbinDir: c.Str("sbin_dir", "/usr/local/sbin"),
			// The share ROOT, derived from web_dir as the broker does.
			ShareDir: filepath.Dir(c.Str("web_dir", "/usr/local/share/panel/web")),
			WorkDir:  upgradeDir,
			Version:  version,
		},
		Version: version,
		// panelctl, for an install onto a disk from the browser (1.139.0).
		Machine: installer.MachineConfig{
			Panelctl: filepath.Join(c.Str("sbin_dir", "/usr/local/sbin"), "panelctl"),
			Conf:     c.Path(),
		},
		Apps:   testApps(logger),
		Disks:  testDisks(logger),
		Logger: logger,
	})
	// A hold on services a crash left behind.
	local.ReleaseServices()

	allow := installer.BrokerOnly(who.Who)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		s := <-sig
		logger.Printf("caught %s, shutting down", s)
		ln.Close()
	}()
	logger.Printf("panel-installd %s: started for a job from the broker; "+
		"not confined, by design (decision 54)", version)
	/* Started only for a job (decision 54): the master starts it when the
	 * broker connects, and it goes once a minute passes with nothing to
	 * do. The master starts it again for the next. */
	if err := installer.ServeUntilIdle(ln, local, allow, logger, time.Minute); err != nil && !errors.Is(err, net.ErrClosed) {
		return err
	}
	return nil
}

/* testApps is where the applications go (1.108.0): the defaults, unless
 * the environment the panel was started with says otherwise -- smoke's
 * units in its own tree, a podman and a systemctl that only take notes,
 * an existing account rather than one added to the machine.
 *
 * The environment, not panel.conf (review, 1.108.0): the confined broker
 * may write panel.conf, and this process is root and unconfined -- a
 * podman named there would be run by it. Nobody but whoever starts the
 * panel sets its environment. */
func testApps(logger *log.Logger) installer.AppConfig {
	a := installer.AppConfig{
		UnitDir:   os.Getenv("PANEL_TEST_APPS_UNIT_DIR"),
		DataRoot:  os.Getenv("PANEL_TEST_APPS_DIR"),
		Podman:    os.Getenv("PANEL_TEST_APPS_PODMAN"),
		Systemctl: os.Getenv("PANEL_TEST_APPS_SYSTEMCTL"),
		Account:   os.Getenv("PANEL_TEST_APPS_ACCOUNT"),
	}
	if a.UnitDir+a.DataRoot+a.Podman+a.Systemctl+a.Account != "" {
		logger.Printf("WARNING: applications are set up as a test says (PANEL_TEST_APPS_*), not for real")
	}
	return a
}

/* testDisks is where the disks are read and mounted (1.115.0): the
 * machine's, unless the environment says otherwise -- smoke's own /sys,
 * /proc and udev records with disks that are not there, its units, a
 * mount root under /srv, and a systemctl that only takes notes. The
 * environment for the reason testApps gives. */
func testDisks(logger *log.Logger) installer.DiskConfig {
	d := installer.DiskConfig{
		UnitDir:   os.Getenv("PANEL_TEST_NAS_UNITS"),
		MountRoot: os.Getenv("PANEL_TEST_NAS_MOUNTS"),
		Systemctl: os.Getenv("PANEL_TEST_NAS_SYSTEMCTL"),
		// An existing account a shared folder is made for, rather than panel-nas made here.
		ShareAccount: os.Getenv("PANEL_TEST_NAS_SHARE_ACCOUNT"),
	}
	if root := os.Getenv("PANEL_TEST_NAS_ROOT"); root != "" {
		d.Roots = nas.Roots{Sys: filepath.Join(root, "sys"), Proc: filepath.Join(root, "proc"), Run: filepath.Join(root, "run")}
		d.Dev = filepath.Join(root, "dev")
	}
	if d.UnitDir+d.MountRoot+d.Systemctl+d.Dev+d.ShareAccount != "" {
		logger.Printf("WARNING: disks are read and mounted as a test says (PANEL_TEST_NAS_*), not for real")
	}
	return d
}
