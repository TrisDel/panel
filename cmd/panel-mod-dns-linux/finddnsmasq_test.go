package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// fakeProc writes a /proc with the given processes: pid -> comm, ppid, cgroup, cmdline.
func fakeProc(t *testing.T, procs map[int][4]string) string {
	t.Helper()
	root := t.TempDir()
	for pid, p := range procs {
		d := filepath.Join(root, strconv.Itoa(pid))
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "comm"), []byte(p[0]+"\n"), 0o644)
		os.WriteFile(filepath.Join(d, "stat"), []byte(strconv.Itoa(pid)+" ("+p[0]+") S "+p[1]+" 1 1 0"), 0o644)
		os.WriteFile(filepath.Join(d, "cgroup"), []byte("0::"+p[2]+"\n"), 0o644)
		os.WriteFile(filepath.Join(d, "cmdline"), []byte(strings.ReplaceAll(p[3], " ", "\x00")), 0o644)
	}
	os.WriteFile(filepath.Join(root, "uptime"), []byte("1 1"), 0o644)
	return root
}

/* The home's resolver, every time (1.199.2): with the Isolated and Guest
 * networks' own dnsmasq running too, either was picked at random, and the
 * DNS page's figures failed half the time. */
func TestTheHomeResolverIsFoundBesideTheNetworksOne(t *testing.T) {
	home := [4]string{"dnsmasq", "1", "/system.slice/dnsmasq.service", "/usr/sbin/dnsmasq -x /run/dnsmasq/dnsmasq.pid -u dnsmasq"}
	child := [4]string{"dnsmasq", "812", "/system.slice/dnsmasq.service", "/usr/sbin/dnsmasq -x /run/dnsmasq/dnsmasq.pid -u dnsmasq"}
	nets := [4]string{"dnsmasq", "1", "/system.slice/panel-networks-dns.service", "/usr/sbin/dnsmasq --keep-in-foreground --conf-file=/etc/panel/networks-dnsmasq.conf"}
	netsByConf := [4]string{"dnsmasq", "1", "/", "/usr/sbin/dnsmasq --keep-in-foreground --conf-file=/etc/panel/networks-dnsmasq.conf"}
	other := [4]string{"sshd", "1", "/system.slice/ssh.service", "sshd"}
	for i := 0; i < 20; i++ { // map order differs run to run: every time, the same
		proc := fakeProc(t, map[int][4]string{812: home, 813: child, 1348898: nets, 1348899: netsByConf, 400: other})
		if pid, err := findDnsmasqIn(proc); err != nil || pid != 812 {
			t.Fatalf("found %d, %v; want 812", pid, err)
		}
	}
	// The networks' alone: said so, not signalled.
	proc := fakeProc(t, map[int][4]string{1348898: nets})
	if _, err := findDnsmasqIn(proc); err == nil || !strings.Contains(err.Error(), "only the Isolated and Guest") {
		t.Errorf("only the networks' resolver: %v", err)
	}
	// Two home resolvers: refused rather than guessed.
	proc = fakeProc(t, map[int][4]string{812: home, 900: home})
	if _, err := findDnsmasqIn(proc); err == nil {
		t.Error("two home resolvers, one picked")
	}
	if _, err := findDnsmasqIn(fakeProc(t, map[int][4]string{400: other})); err == nil || err.Error() != "dnsmasq is not running" {
		t.Errorf("none: %v", err)
	}
}
