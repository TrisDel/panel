package server

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/ifupdown"
	"panel/internal/nftconf"
)

/* A change awaiting confirmation, and a broker that restarts (1.92.6).
 *
 * Open item 2 since 1.92.0: CommitManager.Recover existed and nothing
 * called it. A change made just before a reboot stayed installed for good,
 * unconfirmed, with pending.json beside it -- which also blocked "Disable
 * VPN" and tunnel deletion for ever, since both refuse while it exists.
 *
 * "Restart" here is a second manager built over the same files, after the
 * first one's timer is stopped: what is left is what was on disk.
 */

// crash stops a manager's timer and forgets it, leaving only the disk.
func crash(m *CommitManager) {
	m.mu.Lock()
	if m.timer != nil {
		m.timer.Stop()
	}
	m.timer, m.pending = nil, nil
	m.mu.Unlock()
}

// passDeadline rewrites pending.json as it reads after the machine was down
// longer than the window.
func passDeadline(t *testing.T, stateDir string) {
	t.Helper()
	path := filepath.Join(stateDir, "pending.json")
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no pending change was recorded: %v", err)
	}
	past := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	os.WriteFile(path, []byte(replaceDeadline(string(body), past)), 0o600)
}

func TestAChangeLeftByAPreviousBrokerIsRolledBackAtStart(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "subject.conf")
	applied := filepath.Join(dir, "applied")
	os.WriteFile(conf, []byte("# as it was\n"), 0o600)
	cfg := CommitConfig{
		Name: "subject", ConfPath: conf, StateDir: filepath.Join(dir, "state"),
		Logger:      log.New(io.Discard, "", 0),
		NoValidator: true,
		// Records what was loaded, so the test can see the undo reach
		// "the kernel", not only the file.
		ApplyCmd: []string{"sh", "-c", "cat " + shQuote(conf) + " >> " + shQuote(applied)},
	}
	m1, err := NewCommitManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m1.CommitWith("# the change that cut the machine off\n",
		CommitOpts{Window: time.Hour, Actor: "robin"}); err != nil {
		t.Fatal(err)
	}
	crash(m1)
	passDeadline(t, cfg.StateDir)
	os.Remove(applied)

	m2, err := NewCommitManager(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := installed(t, conf); got != "# as it was\n" {
		t.Errorf("a change whose window passed while the broker was down is still installed: %q", got)
	}
	if loaded, _ := os.ReadFile(applied); string(loaded) != "# as it was\n" {
		t.Errorf("the restored file was not loaded; loaded: %q", loaded)
	}
	if m2.Pending() != nil {
		t.Error("the new broker still reports the change as pending")
	}
	if _, err := os.Stat(filepath.Join(cfg.StateDir, "pending.json")); err == nil {
		t.Error("pending.json is still there, so anything that refuses while it exists refuses for ever")
	}
}

func TestAChangeStillInItsWindowIsStillPendingAfterARestart(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "subject.conf")
	os.WriteFile(conf, []byte("# as it was\n"), 0o600)
	cfg := CommitConfig{
		Name: "subject", ConfPath: conf, StateDir: filepath.Join(dir, "state"),
		Logger: log.New(io.Discard, "", 0), NoValidator: true,
		ApplyCmd: []string{"true"},
	}
	m1, _ := NewCommitManager(cfg)
	info, err := m1.CommitWith("# being tried\n", CommitOpts{Window: time.Hour, Actor: "robin"})
	if err != nil {
		t.Fatal(err)
	}
	crash(m1)

	m2, _ := NewCommitManager(cfg)
	defer crash(m2)
	p := m2.Pending()
	if p == nil {
		t.Fatal("a change still in its window was forgotten by the restarted broker")
	}
	if installed(t, conf) != "# being tried\n" {
		t.Error("the change being tried was taken away")
	}
	// Still confirmable with the token the page holds.
	if err := m2.Confirm(info.Token); err != nil {
		t.Errorf("the page's token no longer confirms it: %v", err)
	}
}

/* The interfaces: the one subject whose undo depends on more than the
 * file. Rolled back by a broker that did not make the change, it has to
 * bounce the interface that was changed. */
func TestAnInterfaceChangeIsUndoneOnTheRightInterfaceAfterARestart(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	tool := func(name string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("#!/bin/sh\necho \""+name+" $1\" >> "+shQuote(calls)+"\n"), 0o755)
		return p
	}
	cfg := InterfacesConfig{
		ConfPath:   filepath.Join(dir, "interfaces"),
		StateDir:   filepath.Join(dir, "state"),
		IfupPath:   tool("ifup"),
		IfdownPath: tool("ifdown"),
		Logger:     log.New(io.Discard, "", 0),
	}
	os.WriteFile(cfg.ConfPath, []byte(existingInterfaces), 0o644)

	reg := NewRegistry()
	if err := RegisterInterfaceVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	v, _ := reg.Lookup("net.iface.commit")
	args, _ := json.Marshal(map[string]any{
		"iface": "eth1",
		"interface": ifupdown.Interface{
			Name: "eth1", Auto: true, Family: "inet", Method: "static",
			Address: "10.9.9.1", Netmask: "255.255.255.0",
		},
		"window_sec": 3600,
	})
	if _, err := v.Run(context.Background(), proto.Request{Verb: "net.iface.commit", Args: args,
		Actor: proto.Actor{User: "robin", RemoteAddr: "192.168.50.133:1"}}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(cfg.ConfPath); !strings.Contains(string(b), "10.9.9.1") {
		t.Fatalf("the change was not installed:\n%s", b)
	}
	// The first broker's timer is an hour off; it does not fire in this test.
	passDeadline(t, cfg.StateDir)
	os.Remove(calls)

	if err := RegisterInterfaceVerbs(NewRegistry(), cfg); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(cfg.ConfPath); string(b) != existingInterfaces {
		t.Errorf("the interfaces were not put back:\n%s", b)
	}
	got, _ := os.ReadFile(calls)
	if !strings.Contains(string(got), "ifup eth1") {
		t.Errorf("the undo did not bring eth1 back up; it ran:\n%s", got)
	}
}

/* The firewall's own start-up re-renders from the stored model, which
 * during a window is the model from BEFORE the change. It must leave a
 * change in its window alone. */
func TestAFirewallChangeInItsWindowSurvivesTheStartUpReconcile(t *testing.T) {
	nftBin, err := exec.LookPath("nft")
	if err != nil {
		t.Skip("no nft here")
	}
	dir := t.TempDir()
	cfg := FirewallConfig{
		ConfPath: filepath.Join(dir, "nftables.conf"),
		StateDir: filepath.Join(dir, "state"),
		LanIface: "eth1", PanelPort: 8443, SSHPort: 22,
		Logger: log.New(io.Discard, "", 0),
	}
	mcfg := CommitConfig{Name: "fw", ConfPath: cfg.ConfPath, StateDir: cfg.StateDir,
		Logger: cfg.Logger, CheckCmd: []string{nftBin, "-c", "-f"},
		ApplyCmd: []string{nftBin, "-f", cfg.ConfPath}}
	defer func() {
		exec.Command(nftBin, "delete", "table", "inet", "filter").Run()
		exec.Command(nftBin, "delete", "table", "inet", "nat").Run()
	}()

	rs := nftconf.DayZero(cfg.PanelPort, cfg.SSHPort, cfg.LanIface)
	body, _ := rs.RenderFor(time.Now(), currentWAN(context.Background()), cfg.TunnelIface)
	os.MkdirAll(cfg.StateDir, 0o700)
	os.WriteFile(cfg.ConfPath, []byte(body), 0o644)
	b, _ := json.Marshal(rs)
	m1, err := NewCommitManager(mcfg)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(m1.ModelPath(), b, 0o600)

	changed := *rs
	changed.Rules = append(append([]nftconf.Rule{}, rs.Rules...), nftconf.Rule{
		ID: "being_tried", Action: "drop", Chain: "input", Quick: true,
		Proto: "tcp", Port: "2222", Label: "the change being tried",
	})
	newBody, err := changed.RenderFor(time.Now(), currentWAN(context.Background()), cfg.TunnelIface)
	if err != nil {
		t.Fatal(err)
	}
	nb, _ := json.Marshal(changed)
	if _, err := m1.CommitWith(newBody, CommitOpts{Window: time.Hour, Actor: "robin", Model: nb}); err != nil {
		t.Fatal(err)
	}
	crash(m1)

	m2, err := NewCommitManager(mcfg)
	if err != nil {
		t.Fatal(err)
	}
	defer crash(m2)
	if err := ensureRuleset(m2, nftBin, cfg); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(cfg.ConfPath)
	if !strings.Contains(string(after), "being_tried") {
		t.Errorf("the start-up reconcile undid a change still awaiting confirmation")
	}
	if m2.Pending() == nil {
		t.Error("the change is no longer pending")
	}
}

func TestSharingIsRefusedWhileAFirewallChangeAwaitsConfirmation(t *testing.T) {
	nftBin, err := exec.LookPath("nft")
	if err != nil {
		t.Skip("no nft here")
	}
	dir := t.TempDir()
	cfg := FirewallConfig{
		ConfPath: filepath.Join(dir, "nftables.conf"),
		StateDir: filepath.Join(dir, "state"),
		LanIface: "eth1", PanelPort: 8443, SSHPort: 22,
		NftPath: nftBin,
		Logger:  log.New(io.Discard, "", 0),
	}
	defer func() {
		exec.Command(nftBin, "delete", "table", "inet", "filter").Run()
		exec.Command(nftBin, "delete", "table", "inet", "nat").Run()
	}()
	rs := nftconf.DayZero(cfg.PanelPort, cfg.SSHPort, cfg.LanIface)
	body, _ := rs.RenderFor(time.Now(), currentWAN(context.Background()), cfg.TunnelIface)
	os.MkdirAll(cfg.StateDir, 0o700)
	os.WriteFile(cfg.ConfPath, []byte(body), 0o644)
	b, _ := json.Marshal(rs)
	os.WriteFile(filepath.Join(cfg.StateDir, "model.json"), b, 0o600)
	snap := filepath.Join(cfg.StateDir, "rollback-x.conf")
	os.WriteFile(snap, []byte(body), 0o600)
	open, _ := json.Marshal(map[string]any{"token": "t", "snapshot": snap,
		"deadline": time.Now().Add(time.Hour), "actor": "robin"})
	os.WriteFile(filepath.Join(cfg.StateDir, "pending.json"), open, 0o600)

	reg := NewRegistry()
	if err := RegisterFirewallVerbs(reg, cfg); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(cfg.ConfPath)
	got, err := callVerb(t, reg, "fw.sharing.set", map[string]any{"sharing": false})
	if err != nil {
		t.Fatal(err)
	}
	if got["ok"] == true {
		t.Error("sharing was changed while a firewall change awaited confirmation")
	}
	if after, _ := os.ReadFile(cfg.ConfPath); string(after) != string(before) {
		t.Error("the ruleset file was rewritten under the pending change")
	}
}

/* Two commits at once (1.92.6). CommitWith checked "nothing pending" under
 * the lock and then let go of it for the install, so two commits arriving
 * together both installed, and the second's record replaced the first's --
 * whose undo was then lost. One must be refused. */
func TestTwoCommitsAtOnceDoNotBothGoThrough(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "subject.conf")
	os.WriteFile(conf, []byte("# as it was\n"), 0o600)
	m, _ := NewCommitManager(CommitConfig{
		Name: "subject", ConfPath: conf, StateDir: filepath.Join(dir, "state"),
		Logger: log.New(io.Discard, "", 0), NoValidator: true,
		ApplyCmd: []string{"sh", "-c", "sleep 0.2"},
	})
	defer crash(m)
	errs := make(chan error, 2)
	for _, body := range []string{"# first\n", "# second\n"} {
		go func(b string) {
			_, err := m.CommitWith(b, CommitOpts{Window: time.Hour, Actor: "robin"})
			errs <- err
		}(body)
	}
	ok := 0
	for i := 0; i < 2; i++ {
		if <-errs == nil {
			ok++
		}
	}
	if ok != 1 {
		t.Errorf("%d of two simultaneous commits went through; exactly one should", ok)
	}
}
