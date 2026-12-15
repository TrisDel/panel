package server

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/broker/proto"
)

/* The tunnel at start (1.134.0, decision 182): brought up when the broker
 * starts -- the VPN on, a configuration there -- tried again while it
 * fails (each failure's half-made interface cleared), and left down when
 * somebody took it down on the VPN page, until a change is applied. */
func TestTheTunnelComesUpAtStart(t *testing.T) {
	type machine struct {
		cfg   WireguardConfig
		up    string
		fails string
		reg   *Registry
		log   *lockedBuf
	}
	newMachine := func(t *testing.T, failFirst int) *machine {
		dir := t.TempDir()
		m := &machine{up: filepath.Join(dir, "up"), fails: filepath.Join(dir, "fails"), log: &lockedBuf{}}
		os.WriteFile(m.fails, []byte(strings.Repeat("x", failFirst)), 0o600)
		wg := filepath.Join(dir, "wg")
		wgQuick := filepath.Join(dir, "wg-quick")
		os.WriteFile(wg, []byte("#!/bin/sh\n[ -e '"+m.up+"' ]\n"), 0o755)
		/* An up that fails leaves the interface behind, as wg-quick does;
		 * it fails as many times as "fails" has characters. */
		os.WriteFile(wgQuick, []byte("#!/bin/sh\ncase \"$1\" in\n"+
			"up) [ -e '"+m.up+"' ] && { echo 'wg-quick: already exists' >&2; exit 1; }; touch '"+m.up+"'\n"+
			"   n=$(cat '"+m.fails+"'); if [ -n \"$n\" ]; then printf %s \"${n#x}\" > '"+m.fails+"'; "+
			"echo 'Name or service not known: vpn.example.net' >&2; exit 1; fi ;;\n"+
			"down) rm -f '"+m.up+"' ;;\nesac\n"), 0o755)
		fx := newGateFixture(t, standardModules())
		m.cfg = WireguardConfig{Dir: filepath.Join(dir, "wireguard"), Interface: "wgtest",
			StateDir: filepath.Join(dir, "state"), WgQuickPath: wgQuick, WgPath: wg,
			Gate: fx.gate, Logger: log.New(m.log, "", 0), UpAtStart: true, UpRetry: 20 * time.Millisecond}
		os.MkdirAll(m.cfg.Dir, 0o700)
		os.MkdirAll(m.cfg.StateDir, 0o700)
		os.WriteFile(filepath.Join(m.cfg.Dir, "wgtest.conf"), []byte("[Interface]\n"), 0o600)
		return m
	}
	start := func(t *testing.T, m *machine) {
		m.reg = NewRegistry()
		if err := RegisterWireguardVerbs(m.reg, m.cfg); err != nil {
			t.Fatal(err)
		}
	}
	isUp := func(m *machine) bool { _, err := os.Stat(m.up); return err == nil }
	/* Up, by the module's own word: the start's goroutine says so when it
	 * is done -- the file alone can be there between a failed up and the
	 * clearing after it. Each start is counted. */
	ups := map[*machine]int{}
	upWithin := func(m *machine) bool {
		want := ups[m] + 1
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if strings.Count(m.log.String(), "brought up at start") >= want && isUp(m) {
				ups[m] = want
				return true
			}
		}
		return false
	}
	set := func(t *testing.T, m *machine, up bool) {
		v, _ := m.reg.Lookup("vpn.tunnel.set")
		raw, _ := json.Marshal(map[string]any{"up": up})
		got, err := v.Run(context.Background(), proto.Request{Args: raw, Actor: proto.Actor{User: "robin", RemoteAddr: "192.168.10.147:5000"}})
		if err != nil || got.(map[string]any)["ok"] != true {
			t.Fatalf("tunnel.set %v: %v %v", up, got, err)
		}
	}

	// A restart: up by itself.
	m := newMachine(t, 0)
	start(t, m)
	if !upWithin(m) {
		t.Fatal("not brought up at start")
	}

	// The server's name not there yet at boot: tried again until it is.
	m = newMachine(t, 3)
	start(t, m)
	if !upWithin(m) {
		b, _ := os.ReadFile(m.fails)
		t.Fatalf("not brought up after failing three times (%d failures left)", len(b))
	}

	// Taken down on the VPN page: down at the next start.
	set(t, m, false)
	start(t, m)
	time.Sleep(150 * time.Millisecond)
	if isUp(m) {
		t.Error("brought up at start after being taken down on the VPN page")
	}
	// Brought up on the page: up again at the next start.
	set(t, m, true)
	set(t, m, false)
	set(t, m, true)
	os.Remove(m.up)
	start(t, m)
	if !upWithin(m) {
		t.Error("not up at start after being brought up on the page")
	}
	// Down, then a change applied (the file newer than the down): up at start.
	set(t, m, false)
	later := time.Now().Add(2 * time.Second)
	os.Chtimes(filepath.Join(m.cfg.Dir, "wgtest.conf"), later, later)
	start(t, m)
	if !upWithin(m) {
		t.Error("taken down, a change applied since, and not up at start")
	}

	// Not while the VPN is off, nor without UpAtStart.
	m = newMachine(t, 0)
	m.cfg.UpAtStart = false
	start(t, m)
	time.Sleep(100 * time.Millisecond)
	if isUp(m) {
		t.Error("brought up with UpAtStart off")
	}
}

// lockedBuf is a log the start's goroutine writes while the test reads it.
type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
