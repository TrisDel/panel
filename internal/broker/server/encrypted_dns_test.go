package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/dnsmasqconf"
	"panel/internal/installer"
)

/* The watch (1.127.0): two failures in a row and the plain servers go
 * beside the forwarder, two answers in a row and they come away; a single
 * miss changes nothing; switched off, nothing is asked and nothing added. */
func TestEncryptedDNSFallsBackAndReturns(t *testing.T) {
	on := true
	var probeErr error
	reloads := 0
	e := NewEncryptedDNS(EncryptedDNSConfig{
		Model:  func() (bool, []string) { return on, []string{"1.1.1.1", "9.9.9.9"} },
		Probe:  func(context.Context) error { return probeErr },
		Reload: func(context.Context) error { reloads++; return nil },
		Logger: log.New(io.Discard, "", 0),
	})
	ctx := context.Background()
	look := func(err error) { probeErr = err; e.Tick(ctx) }
	look(nil)
	if e.Upstream() != nil || e.Status()["using"] != "encrypted" || reloads != 0 {
		t.Fatalf("answering: %v %v %d", e.Upstream(), e.Status(), reloads)
	}
	down := errors.New("no answer in 3 seconds")
	look(down)
	if e.Upstream() != nil || reloads != 0 {
		t.Errorf("one miss changed it over: %v", e.Upstream())
	}
	look(nil)
	look(down)
	look(down)
	if strings.Join(e.Upstream(), ",") != "1.1.1.1,9.9.9.9" || reloads != 1 || e.Status()["using"] != "plain" ||
		e.Status()["problem"] != "no answer in 3 seconds" {
		t.Fatalf("after two misses: %v %v %d", e.Upstream(), e.Status(), reloads)
	}
	look(down)
	look(nil)
	if e.Upstream() == nil {
		t.Error("one answer took the fallback away")
	}
	look(nil)
	if e.Upstream() != nil || reloads != 2 || e.Status()["using"] != "encrypted" {
		t.Errorf("after two answers: %v %d", e.Upstream(), reloads)
	}
	// Falling back, then switched off: the plain lines go, nothing is asked.
	look(down)
	look(down)
	on = false
	if e.Upstream() != nil {
		t.Error("switched off, the plain lines are still offered before the next look")
	}
	asked := false
	e.cfg.Probe = func(context.Context) error { asked = true; return nil }
	e.Tick(ctx)
	if asked || e.Upstream() != nil || reloads != 4 || e.Status()["using"] != "" {
		t.Errorf("switched off: asked %v, %v, %d reloads, %v", asked, e.Upstream(), reloads, e.Status())
	}
}

/* With the real dnsmasq: the forwarder silent and the fallback written
 * into the blocked names' file, lookups are answered by the plain server;
 * the forwarder back and the fallback taken away, by it alone. */
func TestEncryptedDNSFallbackWithDnsmasq(t *testing.T) {
	bin := dnsmasqForTest(t)
	fwd := fakeAnswering(t, 1)
	plain := fakeAnswering(t, 2)
	dir := t.TempDir()
	out := filepath.Join(t.TempDir(), ".panel-blocked.servers")
	if _, err := AssembleServers(dir, out, nil); err != nil {
		t.Fatal(err)
	}
	port := freeUDPPort(t)
	cmd := startDnsmasq(t, bin, port, "--server="+fwd.addr, "--servers-file="+out)
	ask := func() string {
		for i := 0; i < 40; i++ {
			if a, err := dnsAnswer(port, "x"+time.Now().Format("150405.000000")+".example"); err == nil {
				return a
			}
			time.Sleep(50 * time.Millisecond)
		}
		return "no answer"
	}
	if a := ask(); a != "192.0.2.1" {
		t.Fatalf("through the forwarder: %s", a)
	}
	fwd.silent(true)
	AssembleServers(dir, out, []string{plain.addr})
	cmd.Process.Signal(sighup)
	time.Sleep(300 * time.Millisecond)
	if a := ask(); a != "192.0.2.2" {
		t.Errorf("with the forwarder silent and the fallback in: %s", a)
	}
	fwd.silent(false)
	AssembleServers(dir, out, nil)
	cmd.Process.Signal(sighup)
	time.Sleep(300 * time.Millisecond)
	if a := ask(); a != "192.0.2.1" {
		t.Errorf("with the fallback taken away: %s", a)
	}
	// Taken away indeed: the forwarder silent again, nothing answers.
	fwd.silent(true)
	if a, err := dnsAnswer(port, "gone.example"); err == nil {
		t.Errorf("the plain server still answers after it was taken away: %s", a)
	}
}

/* The install job: the lists, dnscrypt-proxy, then the installer's DoH;
 * the package already there, straight to setting it up. */
func TestEncryptedDNSInstallJob(t *testing.T) {
	f := newInstallFixture(t)
	ops := &dohOps{Ops: f.in.Ops()}
	cfg := f.cfg
	cfg.Ops = ops
	f.in = NewInstaller(cfg, f.gate)
	f.reg = NewRegistry()
	status := filepath.Join(f.root, "status")
	e := NewEncryptedDNS(EncryptedDNSConfig{Installer: f.in, Logger: log.New(io.Discard, "", 0),
		Installed: func() bool { return PackageInstalled(status, "dnscrypt-proxy") }})
	RegisterEncryptedDNSVerbs(f.reg, e)
	if got := f.call(t, "dns.encrypted.install", map[string]any{}); got["ok"] != true {
		t.Fatalf("install: %v", got)
	}
	j := f.wait(t)
	if j.State != "done" || stepTexts(j) != "Updating the package lists | Installing dnscrypt-proxy | Setting it up for DNS over HTTPS" {
		t.Fatalf("%s %s: %s", j.State, j.Problem, stepTexts(j))
	}
	calls, _ := os.ReadFile(filepath.Join(f.root, "calls"))
	if !strings.Contains(string(calls), "install") || !strings.Contains(string(calls), "dnscrypt-proxy") || ops.n != 1 {
		t.Errorf("apt: %s; set up %d times", calls, ops.n)
	}
	if !PackageInstalled(status, "dnscrypt-proxy") || e.Status()["installed"] != true {
		t.Error("not installed after")
	}
	// The settings follow the job through the status (1.127.1), under its own action.
	if sj, _ := e.Status()["job"].(*Job); sj == nil || sj.State != "done" || sj.Action != "encrypted" || len(sj.Steps) != 3 {
		t.Errorf("the status's job: %+v", e.Status()["job"])
	}
	os.Remove(filepath.Join(f.root, "calls"))
	f.call(t, "dns.encrypted.install", map[string]any{})
	j = f.wait(t)
	if calls, _ := os.ReadFile(filepath.Join(f.root, "calls")); strings.Contains(string(calls), "install") || ops.n != 2 || j.State != "done" {
		t.Errorf("again: %s, set up %d times, %s", calls, ops.n, j.State)
	}
}

type dohOps struct {
	installer.Ops
	mu sync.Mutex
	n  int
}

func (o *dohOps) DoH(context.Context) (string, error) {
	o.mu.Lock()
	o.n++
	o.mu.Unlock()
	return "wrote it", nil
}

var _ = proto.Actor{}

var sighup = syscall.SIGHUP

func dnsmasqForTest(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("dnsmasq")
	if err != nil {
		t.Skip("no dnsmasq here")
	}
	if os.Geteuid() != 0 {
		t.Skip("dnsmasq is run as root here")
	}
	return bin
}

func startDnsmasq(t *testing.T, bin string, port int, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(bin, append([]string{"--keep-in-foreground", "--conf-file=/dev/null", "--no-resolv", "--no-hosts",
		"--listen-address=127.0.0.1", "--bind-interfaces", fmt.Sprintf("--port=%d", port), "--user=root", "--pid-file="}, args...)...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	return cmd
}

// answering is an upstream answering every A question with 192.0.2.<n>, or nothing while silent.
type answering struct {
	addr string
	mu   sync.Mutex
	mute bool
}

func (a *answering) silent(v bool) { a.mu.Lock(); a.mute = v; a.mu.Unlock() }

func fakeAnswering(t *testing.T, n byte) *answering {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	a := &answering{addr: fmt.Sprintf("127.0.0.1#%d", pc.LocalAddr().(*net.UDPAddr).Port)}
	go func() {
		buf := make([]byte, 1500)
		for {
			k, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			a.mu.Lock()
			mute := a.mute
			a.mu.Unlock()
			if mute || k < 12 {
				continue
			}
			r := append([]byte{}, buf[:k]...)
			r[2] |= 0x80
			r[3] = 0x80
			r[7] = 1 // one answer
			r = append(r, 0xc0, 0x0c, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, 192, 0, 2, n)
			pc.WriteTo(r, from)
		}
	}()
	return a
}

// dnsAnswer is the address in the first answer to name's A question.
func dnsAnswer(port int, name string) (string, error) {
	q := []byte{0x43, 0x21, 0x01, 0x00, 0, 1, 0, 0, 0, 0, 0, 0}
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
	c.SetDeadline(time.Now().Add(2 * time.Second))
	c.Write(q)
	r := make([]byte, 1500)
	n, err := c.Read(r)
	if err != nil {
		return "", err
	}
	if n < 4 || r[7] == 0 {
		return "", fmt.Errorf("no answer record (rcode %d)", r[3]&0x0f)
	}
	ip := r[n-4 : n]
	return fmt.Sprintf("%d.%d.%d.%d", ip[0], ip[1], ip[2], ip[3]), nil
}

// The probe: an answer is an answer; silence, a closed port and a server failure are not.
func TestProbeDNS(t *testing.T) {
	up := fakeAnswering(t, 1)
	addr := strings.Replace(up.addr, "#", ":", 1)
	ctx := func() context.Context {
		c, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		t.Cleanup(cancel)
		return c
	}
	if err := probeDNS(ctx(), addr); err != nil {
		t.Errorf("answering: %v", err)
	}
	up.silent(true)
	if err := probeDNS(ctx(), addr); err == nil {
		t.Error("silence taken for an answer")
	}
	if err := probeDNS(ctx(), "127.0.0.1:1"); err == nil {
		t.Error("a closed port taken for an answer")
	}
	pc, _ := net.ListenPacket("udp", "127.0.0.1:0")
	defer pc.Close()
	go func() {
		b := make([]byte, 1500)
		n, from, err := pc.ReadFrom(b)
		if err != nil {
			return
		}
		r := append([]byte{}, b[:n]...)
		r[2] |= 0x80
		r[3] = 0x82 // SERVFAIL
		pc.WriteTo(r, from)
	}()
	if err := probeDNS(ctx(), pc.LocalAddr().String()); err == nil || !strings.Contains(err.Error(), "server failure") {
		t.Errorf("a server failure: %v", err)
	}
}

/* Switching it on (1.127.0): refused until it is installed; then the
 * rendered file asks only the forwarder, and the stored settings tell
 * the watch it is on, with the fallback. */
func TestEncryptedSettingNeedsItInstalled(t *testing.T) {
	stubStartup(t, nil)
	dir := t.TempDir()
	ready := false
	ctl := &DHCPControl{}
	cfg := DHCPConfig{BlocklistDir: filepath.Join(t.TempDir(), "blocklists"), ConfPath: filepath.Join(dir, "dnsmasq.conf"), StateDir: filepath.Join(dir, "state"),
		LanIface: "eth1", LanAddr: "192.168.50.1", ServiceCmd: []string{"true"},
		BlocklistFile:  filepath.Join(dir, ".panel-blocked.servers"),
		EncryptedReady: func() bool { return ready }, Control: ctl}
	reg := NewRegistry()
	if err := RegisterDHCPVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	def := runDHCP(t, reg, "dns.conf.default", map[string]any{})
	m := def["model"].(*dnsmasqconf.Config)
	m.Encrypted = true
	got := runDHCP(t, reg, "dns.conf.render", m)
	if got["ok"] != false || !strings.Contains(fmt.Sprint(got["problems"]), "not installed") {
		t.Fatalf("on before it is installed: %v", got)
	}
	ready = true
	got = runDHCP(t, reg, "dns.conf.render", m)
	if got["ok"] != true || !strings.Contains(got["body"].(string), "\nserver=127.0.2.1\n") {
		t.Fatalf("installed: %v", got)
	}
	if on, _ := ctl.Upstream(); on {
		t.Error("on before it was committed")
	}
	// As committed: the stored settings.
	b, _ := os.ReadFile(ctl.mgr.ModelPath())
	var stored map[string]any
	json.Unmarshal(b, &stored)
	stored["encrypted"] = true
	stored["upstreams"] = []string{"1.0.0.1"}
	b, _ = json.Marshal(stored)
	os.WriteFile(ctl.mgr.ModelPath(), b, 0o600)
	if on, fb := ctl.Upstream(); !on || strings.Join(fb, ",") != "1.0.0.1" {
		t.Errorf("the watch reads %v %v", on, fb)
	}
}
