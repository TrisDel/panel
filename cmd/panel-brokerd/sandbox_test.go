package main

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/broker/server"
	"panel/internal/conf"
)

func loadConf(t *testing.T, body string) *conf.Conf {
	t.Helper()
	p := filepath.Join(t.TempDir(), "panel.conf")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := conf.Load(p)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// under is whether path is dir or beneath it.
func under(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

/* What the broker is confined for (1.104.0): it cannot write the programs
 * root runs, nor the release the installer installs. The broker's own list
 * and every verb's declared needs together, as applySandbox builds them. */
func TestTheConfinedBrokerCannotWriteWhatRootRuns(t *testing.T) {
	// The upgrade directory is a temporary one -- registering the verbs
	// makes its spool -- and not under /tmp, which the broker may write.
	base, err := os.MkdirTemp("/var/tmp", "panel-sandbox-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	up := filepath.Join(base, "upgrade")
	for _, body := range []string{
		"upgrade_dir = " + up + "\n", // otherwise the defaults: a Debian install
		"sbin_dir = /opt/panel/sbin\nupgrade_dir = " + up + "\n",
	} {
		c := loadConf(t, body)
		sbin := c.Str("sbin_dir", "/usr/local/sbin")
		upgradeDir := c.Str("upgrade_dir", "/var/db/panel/upgrade")
		forbidden := []string{sbin, filepath.Join(sbin, "panel-brokerd"), upgradeDir,
			filepath.Join(upgradeDir, "staged"), filepath.Join(upgradeDir, "spool"),
			"/usr/bin", "/usr/local/sbin", "/usr/local/share/panel/web", "/boot", "/root",
			"/var/cache/panel/modules", "/usr/sbin/policy-rc.d"}

		forbidden = append(forbidden, "/proc/sys/kernel/core_pattern", "/proc/sysrq-trigger",
			"/proc/sys/kernel/modprobe",
			/* /etc outside the subjects' own places (1.106.0, decision
			 * 58): each of these has root run something. */
			"/etc/apt/apt.conf.d/99x", "/etc/apt/sources.list.d/x.list", "/etc/ld.so.preload",
			"/etc/cron.d/x", "/etc/systemd/system/x.service", "/etc/sudoers.d/x",
			"/etc/profile.d/x.sh", "/etc/passwd", "/etc/shadow", "/etc/dnsmasq.conf",
			"/run/systemd/system/x.service", "/home/admin/.bashrc", "/root/.ssh/authorized_keys",
			"/etc/rc2.d/S01x", "/etc/init.d/x", "/etc/security/limits.d/x", "/etc/pam.d/sshd")

		reg := server.NewRegistry()
		if err := server.RegisterUpgradeVerbs(reg, server.UpgradeConfig{
			SbinDir: sbin, ShareDir: "/usr/local/share/panel", WorkDir: upgradeDir,
			Logger: log.New(io.Discard, "", 0),
		}); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		gate := server.NewModuleGate(server.ModulesConfig{
			StatePath: filepath.Join(dir, "state.json"), Logger: log.New(io.Discard, "", 0)})
		server.RegisterInstallVerbs(reg, server.NewInstaller(server.InstallConfig{
			StateDir: dir, Spool: filepath.Join(upgradeDir, "spool", "bundle.tar.gz"),
			Logger: log.New(io.Discard, "", 0)}, gate))
		/* And the verbs that declare /etc paths of their own, as main
		 * registers them (review, 1.106.0). */
		server.RegisterSSHAccountVerbs(reg, server.SSHAccountsConfig{
			StateDir: filepath.Join(dir, "ssh"), KeysDir: "/etc/ssh/panel_keys",
			DropIn: "/etc/ssh/sshd_config.d/10-panel-accounts.conf", Logger: log.New(io.Discard, "", 0)})
		if err := server.RegisterBackupVerbs(reg, server.BackupConfig{
			Version: "1", PanelConf: "/etc/panel/panel.conf", FirewallDir: filepath.Join(dir, "fw"),
			DHCPDir: filepath.Join(dir, "dhcp"), WireGuardDir: "/etc/wireguard", WGIface: "wg0",
			TLSCert: "/etc/panel/panel.crt", TLSKey: "/etc/panel/panel.key",
			BlocklistDir: filepath.Join(dir, "bl"), RestoreDir: filepath.Join(dir, "restore"),
			Logger: log.New(io.Discard, "", 0)}); err != nil {
			t.Fatal(err)
		}
		paths := append(brokerPaths(c, "/var/log/panel/broker-audit.log", "/etc/dnsmasq.d/panel.conf"), reg.Unveils()...)
		for _, u := range paths {
			if strings.Contains(u.Perms, "x") {
				// Programs run from where programs are, and nowhere written.
				ok := false
				for _, d := range []string{"/usr", "/bin", "/sbin", "/lib", "/lib64", sbin,
					filepath.Join(upgradeDir, "previous")} {
					ok = ok || under(u.Path, d)
				}
				if !ok || strings.ContainsAny(u.Perms, "wc") {
					t.Errorf("%q grants %q: running programs from there", u.Path, u.Perms)
				}
			}
			if !strings.ContainsAny(u.Perms, "wc") {
				continue
			}
			for _, f := range forbidden {
				if under(f, u.Path) {
					t.Errorf("%q grants %q, which reaches %s", u.Path, u.Perms, f)
				}
			}
		}
	}
}

// A broker the master did not start is not confined: it could not tell
// its callers apart if it were.
func TestABrokerStartedByHandIsNotConfined(t *testing.T) {
	c := loadConf(t, "")
	var buf strings.Builder
	if err := applySandbox(c, filepath.Join(t.TempDir(), "a.log"), "/etc/dnsmasq.d/panel.conf", server.NewRegistry(),
		false, log.New(&buf, "", 0)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "not started by it") {
		t.Errorf("said: %s", buf.String())
	}
}

// broker_unveil = no is the way out (decision 55), and it says so. (Were
// this not honoured, the test process itself would be confined.)
func TestBrokerUnveilNoTurnsItOffAndSaysSo(t *testing.T) {
	c := loadConf(t, "broker_unveil = no\n")
	var buf strings.Builder
	if err := applySandbox(c, filepath.Join(t.TempDir(), "a.log"), "/etc/dnsmasq.d/panel.conf", server.NewRegistry(),
		true, log.New(&buf, "", 0)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "WARNING: broker_unveil = no; the broker is not confined") {
		t.Errorf("said: %s", buf.String())
	}
	// Here, not under /tmp, which a confined broker may write.
	if f, err := os.CreateTemp(".", ".still-free-"); err != nil {
		t.Errorf("this process was confined: %v", err)
	} else {
		f.Close()
		os.Remove(f.Name())
	}
}

// Where dnsmasq's settings go (1.106.0, decision 58).
func TestDnsmasqsSettingsGoInTheirOwnDirectoryWhereDnsmasqReadsIt(t *testing.T) {
	oldD := dnsmasqDefaults
	defer func() { dnsmasqDefaults = oldD }()
	dir := t.TempDir()
	dnsmasqDefaults = filepath.Join(dir, "dnsmasq")
	c := loadConf(t, "")
	cases := []struct {
		name, defaults, want string
		warns                bool
	}{
		{"not installed yet", "", "/etc/dnsmasq.d/panel.conf", false},
		{"Debian's own", "# comment\nCONFIG_DIR=/etc/dnsmasq.d,.dpkg-dist,.dpkg-old,.dpkg-new\n",
			"/etc/dnsmasq.d/panel.conf", false},
		{"with a slash", "CONFIG_DIR=\"/etc/dnsmasq.d/\"\n", "/etc/dnsmasq.d/panel.conf", false},
		{"taken out", "#CONFIG_DIR=/etc/dnsmasq.d,.dpkg-dist\n", "/etc/dnsmasq.conf", true},
		{"elsewhere", "CONFIG_DIR=/srv/dnsmasq\n", "/etc/dnsmasq.conf", true},
		{"the last one wins", "CONFIG_DIR=/etc/dnsmasq.d\nCONFIG_DIR=/srv/x\n", "/etc/dnsmasq.conf", true},
		// Alpine's case, /etc/dnsmasq.conf with no Debian package, went at 1.145.10.
	}
	for _, k := range cases {
		os.Remove(dnsmasqDefaults)
		if k.defaults != "" {
			os.WriteFile(dnsmasqDefaults, []byte(k.defaults), 0o644)
		}
		got, chosen, why := dnsmasqConfPath(c)
		if got != k.want || !chosen || (why != "") != k.warns {
			t.Errorf("%s: %q, %v, %q", k.name, got, chosen, why)
		}
	}
	// panel.conf's own say wins, and is not the panel's choice to move.
	if got, chosen, _ := dnsmasqConfPath(loadConf(t, "dnsmasq_conf = /x/y.conf\n")); got != "/x/y.conf" || chosen {
		t.Errorf("dnsmasq_conf: %s, chosen %v", got, chosen)
	}
}
