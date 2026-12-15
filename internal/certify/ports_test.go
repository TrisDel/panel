package certify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/apps"
)

/* The port reading, from a /proc made here: what is declared, what is on
 * loopback only, what sends from a port the kernel chose, and what is
 * listening beyond the recipe (review, 1.109.0). No podman needed. */
func TestThePortsItListensOnAreReadAsTheKernelSaysThem(t *testing.T) {
	proc := t.TempDir()
	pid := filepath.Join(proc, "4242")
	os.MkdirAll(filepath.Join(pid, "fd"), 0o755)
	os.MkdirAll(filepath.Join(pid, "net"), 0o755)
	os.MkdirAll(filepath.Join(proc, "sys", "net", "ipv4"), 0o755)
	os.WriteFile(filepath.Join(proc, "sys", "net", "ipv4", "ip_local_port_range"), []byte("32768\t60999\n"), 0o644)
	for i, ino := range []string{"111", "112", "113", "114", "115", "116"} {
		os.Symlink("socket:["+ino+"]", filepath.Join(pid, "fd", string(rune('3'+i))))
	}
	head := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	line := func(local, remote, st, ino string) string {
		return "   0: " + local + " " + remote + " " + st + " 00000000:00000000 00:00000000 00000000 65534        0 " + ino + " 1\n"
	}
	os.WriteFile(filepath.Join(pid, "net", "tcp"), []byte(head+
		line("00000000:46A0", "00000000:0000", "0A", "111")+ // 0.0.0.0:18080, declared
		line("00000000:1F90", "00000000:0000", "0A", "999")), 0o644) // someone else's
	os.WriteFile(filepath.Join(pid, "net", "tcp6"), []byte(head+
		line("0000000000000000FFFF00000100007F:2328", "00000000000000000000000000000000:0000", "0A", "114")), 0o644) // ::ffff:127.0.0.1:9000
	os.WriteFile(filepath.Join(pid, "net", "udp"), []byte(head+
		line("00000000:A028", "00000000:0000", "07", "112")+ // 0.0.0.0:41000, the kernel's: sending
		line("00000000:1B58", "00000000:0000", "07", "113")+ // 0.0.0.0:7000: listening, not declared
		line("00000000:A029", "0100007F:0035", "01", "115")+ // connected: not listening
		line("0100000A:A02A", "00000000:0000", "07", "116")), 0o644) // 10.0.0.1:41002: bound to an address, listening
	a := apps.App{Name: "Test", Ports: []apps.Port{{Name: "web", Proto: "tcp", Port: 18080, Scope: "local", Web: true}}}
	r := &run{cfg: Config{Proc: proc, Logf: func(string, ...any) {}}, a: a}
	found := newPorts()
	r.listening([]int{4242}, found)
	found.record(r)
	c := r.rep.Checks[0]
	if c.OK || c.Detail != "also on udp/41002, udp/7000, which its recipe does not open; on tcp/18080; "+
		"on this machine only (loopback): tcp/9000; sending from ports the kernel chose: udp/41000" {
		t.Errorf("%+v", c)
	}
	for addr, want := range map[string]bool{"0100007F": true, "0101007F": true, "0100000A": false,
		"00000000000000000000000001000000": true, "0000000000000000FFFF00000100007F": true,
		"0000000000000000FFFF00000100000A": false, "00000000000000000000000000000000": false} {
		if loopbackHex(addr) != want {
			t.Errorf("loopback %s: %v", addr, !want)
		}
	}
	if !strings.Contains(c.Detail, "tcp/9000") {
		t.Error("the loopback listener is not noted")
	}
	/* Ports its recipe keeps closed (1.128.3, Plex's search): a fixed one,
	 * and any UDP port the kernel picked, on whatever address. */
	a.ClosedPorts = []apps.ClosedPort{{Name: "search", Proto: "udp", Port: 7000}, {Name: "search", Proto: "udp", Port: 0}}
	r = &run{cfg: Config{Proc: proc, Logf: func(string, ...any) {}}, a: a}
	found = newPorts()
	r.listening([]int{4242}, found)
	found.record(r)
	if c := r.rep.Checks[0]; !c.OK || c.Detail != "on tcp/18080; on this machine only (loopback): tcp/9000; "+
		"closed to the network, as its recipe says: udp/41002, udp/7000; sending from ports the kernel chose: udp/41000" {
		t.Errorf("with its closed ports: %+v", c)
	}
	// Only any port the kernel picks: 7000 is not one, and is still beyond it.
	a.ClosedPorts = []apps.ClosedPort{{Name: "search", Proto: "udp", Port: 0}}
	r = &run{cfg: Config{Proc: proc, Logf: func(string, ...any) {}}, a: a}
	found = newPorts()
	r.listening([]int{4242}, found)
	found.record(r)
	if c := r.rep.Checks[0]; c.OK || !strings.HasPrefix(c.Detail, "also on udp/7000, which") {
		t.Errorf("with only the kernel's: %+v", c)
	}
	a.ClosedPorts = []apps.ClosedPort{{Name: "search", Proto: "udp", Port: 7000}}
	// Only the fixed one: a port the kernel picked, bound to an address, is still beyond it.
	r = &run{cfg: Config{Proc: proc, Logf: func(string, ...any) {}}, a: a}
	found = newPorts()
	r.listening([]int{4242}, found)
	found.record(r)
	if c := r.rep.Checks[0]; c.OK || !strings.HasPrefix(c.Detail, "also on udp/41002, which") {
		t.Errorf("with only the fixed one: %+v", c)
	}
}

// A process in root's group is root enough (review, 1.109.0).
func TestAProcessInRootsGroupFails(t *testing.T) {
	proc := t.TempDir()
	write := func(pid, groups string) {
		os.MkdirAll(filepath.Join(proc, pid), 0o755)
		os.WriteFile(filepath.Join(proc, pid, "status"), []byte("Name:\tapp\nUid:\t1000\t1000\t1000\t1000\n"+
			"Gid:\t1000\t1000\t1000\t1000\nGroups:\t"+groups+"\nCapInh:\t0000000000000000\nCapPrm:\t0000000000000000\n"+
			"CapEff:\t0000000000000000\nCapBnd:\t0000000000000000\nCapAmb:\t0000000000000000\nNoNewPrivs:\t1\n"), 0o644)
	}
	write("10", "1000")
	write("11", "0 27")
	r := &run{cfg: Config{Proc: proc, Logf: func(string, ...any) {}}}
	if p := r.processes([]int{10}); len(p.root) != 0 || len(p.caps) != 0 {
		t.Errorf("a plain process: %+v", p)
	}
	if p := r.processes([]int{10, 11}); len(p.root) != 1 {
		t.Errorf("in root's group: %+v", p)
	}
}
