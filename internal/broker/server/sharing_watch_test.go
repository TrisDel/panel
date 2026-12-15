package server

import (
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/nftconf"
)

/* The uplink remembered (1.208.0): the operator's router came up from a
 * restart before dhcpcd's lease and shared out of nothing. Seen, it is
 * kept, on disk; without a route, the one kept; the tunnel never kept. */
func TestTheUplinkIsRemembered(t *testing.T) {
	dir := t.TempDir()
	cfg := FirewallConfig{StateDir: dir, TunnelIface: "wg0"}
	if got := cfg.rememberUplink(""); got != "" {
		t.Errorf("never seen: %q", got)
	}
	if got := cfg.rememberUplink("wan0"); got != "wan0" {
		t.Errorf("seen: %q", got)
	}
	if got := cfg.rememberUplink(""); got != "wan0" {
		t.Errorf("no route: %q", got)
	}
	if got := cfg.rememberUplink("wg0"); got != "wg0" {
		t.Errorf("the tunnel's default route, as it is: %q", got)
	}
	if got := cfg.rememberUplink(""); got != "wan0" {
		t.Errorf("the tunnel kept as the uplink: %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "uplink")); strings.TrimSpace(string(b)) != "wan0" {
		t.Errorf("on disk: %q", b)
	}
	// A broker started again: from the disk.
	dir2 := t.TempDir()
	os.WriteFile(filepath.Join(dir2, "uplink"), []byte("eth9\n"), 0o600)
	if got := (FirewallConfig{StateDir: dir2}).rememberUplink(""); got != "eth9" {
		t.Errorf("from the disk: %q", got)
	}
}

/* The kernel's NAT watched (1.208.0): a router sharing out of wan0 whose
 * nat table has no masquerade -- as the operator's had -- gets its file
 * loaded again, and says so; with the masquerade there, nothing. */
func TestAMissingMasqueradeIsPutBack(t *testing.T) {
	dir := t.TempDir()
	flag := filepath.Join(dir, "loaded")
	nft := filepath.Join(dir, "nft")
	os.WriteFile(nft, []byte("#!/bin/sh\n"+
		"case \"$1\" in\n"+
		"list) echo 'table inet nat {'; echo ' chain postrouting {'; [ -f "+flag+" ] && echo '  oifname \"wan0\" masquerade'; echo ' }'; echo '}' ;;\n"+
		"-f) touch "+flag+" ;;\n"+
		"esac\nexit 0\n"), 0o755)
	confPath := filepath.Join(dir, "nftables.conf")
	cfg := FirewallConfig{ConfPath: confPath, StateDir: dir, WanIface: "wan0", NftPath: nft, Logger: log.New(io.Discard, "", 0)}
	mgr, err := NewCommitManager(CommitConfig{Name: "fw", ConfPath: confPath, StateDir: dir, Logger: cfg.Logger,
		CheckCmd: []string{nft, "-c", "-f"}, ApplyCmd: []string{nft, "-f", confPath}})
	if err != nil {
		t.Fatal(err)
	}
	rs := nftconf.DayZero(443, 22, "lan1")
	b, _ := json.Marshal(rs)
	os.WriteFile(mgr.ModelPath(), b, 0o600)
	body, err := cfg.withLocal(rs).RenderFor(time.Now(), "wan0", "")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(confPath, []byte(body), 0o644)
	if installedMode(confPath) != "router" {
		t.Fatalf("not a router's file:\n%.300s", body)
	}
	if !strings.Contains(body, `oifname "wan0" masquerade`) {
		t.Fatalf("the file shares nothing:\n%s", body)
	}
	if got := checkSharing(mgr, cfg, nil, nft); !strings.Contains(got, "no NAT out of wan0") {
		t.Fatalf("not put back: %q", got)
	}
	if _, err := os.Stat(flag); err != nil {
		t.Fatal("the file was not loaded again")
	}
	if got := checkSharing(mgr, cfg, nil, nft); got != "" {
		t.Errorf("put back again, with the masquerade there: %q", got)
	}
}
