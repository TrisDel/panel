package server

import (
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

/* The lists put together for dnsmasq (1.126.0): every x.conf in the
 * directory, never x.conf.paused, each name once, as server=/name/,
 * world-readable, and nothing that is not a name. */
func TestAssembleBlocklists(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(t.TempDir(), "etc", ".panel-blocked.servers")
	// Not made where dnsmasq's directory is missing: no dnsmasq there.
	if _, err := AssembleBlocklists(dir, out); err == nil {
		t.Error("written where dnsmasq's directory is not")
	}
	reg := NewRegistry()
	RegisterBlocklistVerbs(reg, BlocklistConfig{Dir: dir, File: out})
	if _, err := os.Stat(filepath.Dir(out)); err == nil {
		t.Error("the broker's start made dnsmasq's directory")
	}
	os.MkdirAll(filepath.Dir(out), 0o755)
	os.WriteFile(filepath.Join(dir, "a.conf"), []byte("# list a\naddress=/ads.example.com/\naddress=/Track.Example.net/\naddress=/x.test/\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "b.conf"), []byte("address=/ads.example.com/\naddress=/evil/\nlog-queries\naddress=/bad\nname/\naddress=/a/b/\nserver=/z.example/\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "c.conf.paused"), []byte("address=/paused.example/\n"), 0o644)
	n, err := AssembleBlocklists(dir, out)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	got := strings.Join(strings.Split(strings.TrimSpace(string(b)), "\n")[1:], ",")
	want := "server=/ads.example.com/,server=/evil/,server=/track.example.net/,server=/x.test/,server=/z.example/"
	if got != want || n != 5 {
		t.Errorf("%d names:\n%s\nwant %s", n, got, want)
	}
	if fi, _ := os.Stat(out); fi.Mode().Perm() != 0o644 {
		t.Errorf("mode %v: dnsmasq reads it as its own account", fi.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(out), ".panel-blocked.new")); len(left) != 0 {
		t.Errorf("left beside it: %v", left)
	}
	// No lists: an empty file, so names switched off go.
	os.Remove(filepath.Join(dir, "a.conf"))
	os.Remove(filepath.Join(dir, "b.conf"))
	if n, _ := AssembleBlocklists(dir, out); n != 0 {
		t.Errorf("%d names from no lists", n)
	}
}

/* With the real dnsmasq: a list switched off is unblocked, and one
 * switched on blocked, on SIGHUP alone -- which conf-dir never did (the
 * operator's router kept blocking a list switched off for a day). */
func TestBlocklistsReloadOnSIGHUP(t *testing.T) {
	bin, err := exec.LookPath("dnsmasq")
	if err != nil {
		t.Skip("no dnsmasq here")
	}
	if os.Geteuid() != 0 {
		t.Skip("dnsmasq is run as root here")
	}
	up := fakeUpstream(t)
	dir := t.TempDir()
	out := filepath.Join(t.TempDir(), ".panel-blocked.servers")
	os.WriteFile(filepath.Join(dir, "on.conf"), []byte("address=/ads.example.com/\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "off.conf.paused"), []byte("address=/later.example/\n"), 0o644)
	if _, err := AssembleBlocklists(dir, out); err != nil {
		t.Fatal(err)
	}
	port := freeUDPPort(t)
	cmd := exec.Command(bin, "--keep-in-foreground", "--conf-file=/dev/null", "--no-resolv", "--no-hosts",
		"--listen-address=127.0.0.1", "--bind-interfaces", fmt.Sprintf("--port=%d", port), "--user=root",
		"--pid-file=", "--server="+up, "--servers-file="+out)
	said := &lockedBuf{}
	cmd.Stderr = said // what dnsmasq says when it will not start, for the failure below
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	ask := func(name string) string {
		for i := 0; i < 40; i++ {
			if rc, err := dnsRcode(port, name); err == nil {
				return rc
			}
			time.Sleep(50 * time.Millisecond)
		}
		return "no answer"
	}
	if ask("ads.example.com") != "NXDOMAIN" || ask("later.example") != "NOERROR" {
		t.Fatalf("before: ads %s, later %s; dnsmasq said: %s", ask("ads.example.com"), ask("later.example"), said.String())
	}
	// The household page's fifteen minutes in reverse: one list off, one back.
	os.Rename(filepath.Join(dir, "on.conf"), filepath.Join(dir, "on.conf.paused"))
	os.Rename(filepath.Join(dir, "off.conf.paused"), filepath.Join(dir, "off.conf"))
	if _, err := AssembleBlocklists(dir, out); err != nil {
		t.Fatal(err)
	}
	cmd.Process.Signal(syscall.SIGHUP)
	time.Sleep(300 * time.Millisecond)
	if a, l := ask("ads.example.com"), ask("later.example"); a != "NOERROR" || l != "NXDOMAIN" {
		t.Errorf("after SIGHUP: ads %s (switched off), later %s (switched on)", a, l)
	}
}

// fakeUpstream answers every question with no records and NOERROR.
func fakeUpstream(t *testing.T) string {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			r := append([]byte{}, buf[:n]...)
			r[2] |= 0x80 // a response
			r[3] = 0x80  // recursion available, NOERROR
			pc.WriteTo(r, addr)
		}
	}()
	a := pc.LocalAddr().(*net.UDPAddr)
	return fmt.Sprintf("127.0.0.1#%d", a.Port)
}

/* freeUDPPort is a port free for UDP and for TCP both (1.138.1): dnsmasq
 * listens on both, and a port free only for UDP -- its TCP twin one of the
 * package's own connections' -- made it exit at once, and the test read
 * "no answer" under the whole package's load. */
func freeUDPPort(t *testing.T) int {
	for i := 0; i < 50; i++ {
		pc, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := pc.LocalAddr().(*net.UDPAddr).Port
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		pc.Close()
		if err == nil {
			l.Close()
			return port
		}
	}
	t.Fatal("no port free for both UDP and TCP")
	return 0
}

// dnsRcode asks 127.0.0.1:port for name's A record and says the answer's code.
func dnsRcode(port int, name string) (string, error) {
	q := []byte{0x12, 0x34, 0x01, 0x00, 0, 1, 0, 0, 0, 0, 0, 0}
	for _, l := range strings.Split(name, ".") {
		q = append(q, byte(len(l)))
		q = append(q, l...)
	}
	q = append(q, 0, 0, 1, 0, 1)
	c, err := net.Dial("udp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return "", err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Second))
	if _, err := c.Write(q); err != nil {
		return "", err
	}
	r := make([]byte, 1500)
	n, err := c.Read(r)
	if err != nil || n < 4 || binary.BigEndian.Uint16(r) != 0x1234 {
		return "", fmt.Errorf("no answer: %v", err)
	}
	return map[byte]string{0: "NOERROR", 2: "SERVFAIL", 3: "NXDOMAIN", 5: "REFUSED"}[r[3]&0x0f], nil
}
