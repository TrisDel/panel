package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"panel/internal/broker/proto"
)

// lose makes a package not installed, as an update that adds it leaves it.
func (f *installFixture) lose(t *testing.T, pkg string) {
	t.Helper()
	st, _ := os.ReadFile(filepath.Join(f.root, "status"))
	os.WriteFile(filepath.Join(f.root, "status"), []byte(strings.Replace(string(st),
		"Package: "+pkg+"\nStatus: install ok installed", "Package: "+pkg+"\nStatus: deinstall ok config-files", 1)), 0o644)
}

/* An update gives a module that is on a package it lacks: the broker
 * installs it by itself, once for the version, as the update (1.118.0). */
func TestAnUpdateInstallsWhatAModuleThatIsOnLacks(t *testing.T) {
	f := newInstallFixture(t)
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	f.wait(t)
	// Other is off: it is not the update's to install.
	f.gate.set(context.Background(), proto.Actor{User: "x"}, "other", false)
	f.lose(t, "wireguard-tools")
	f.lose(t, "libfake-dep")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	got := f.in.CatchUp(ctx, CatchUpConfig{Version: "1.118.0", Every: 10 * time.Millisecond})
	if len(got) != 1 || got[0] != "vpn" {
		t.Fatalf("started for %v", got)
	}
	j := f.in.Current()
	if j.State != "done" || j.By != "the 1.118.0 update" || len(f.gate.Missing("vpn")) != 0 {
		t.Fatalf("the job: %+v; missing %v", j, f.gate.Missing("vpn"))
	}
	// Once for the version: lost again, it is not installed again.
	f.lose(t, "wireguard-tools")
	if again := f.in.CatchUp(ctx, CatchUpConfig{Version: "1.118.0", Every: 10 * time.Millisecond}); len(again) != 0 {
		t.Errorf("caught up twice with one version: %v", again)
	}
	// A newer version looks again.
	if next := f.in.CatchUp(ctx, CatchUpConfig{Version: "1.118.1", Every: 10 * time.Millisecond}); len(next) != 1 {
		t.Errorf("a newer version did not look: %v", next)
	}
}

/* Not while an update waits to be confirmed: it may be rolled back. */
func TestCatchingUpWaitsForTheUpdateToBeConfirmed(t *testing.T) {
	f := newInstallFixture(t)
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	f.wait(t)
	f.lose(t, "wireguard-tools")
	var pending atomic.Bool
	pending.Store(true)
	done := make(chan []string, 1)
	go func() {
		done <- f.in.CatchUp(context.Background(), CatchUpConfig{Version: "1.118.0", Every: 10 * time.Millisecond,
			Pending: pending.Load})
	}()
	time.Sleep(150 * time.Millisecond)
	if len(f.gate.Missing("vpn")) == 0 {
		t.Fatal("installed while the update waited to be confirmed")
	}
	pending.Store(false)
	select {
	case got := <-done:
		if len(got) != 1 || len(f.gate.Missing("vpn")) != 0 {
			t.Errorf("after the confirmation: %v, missing %v", got, f.gate.Missing("vpn"))
		}
	case <-time.After(15 * time.Second):
		t.Fatal("never caught up")
	}
}

/* A failure is recorded as caught up all the same, and left on the
 * Modules page: a machine with no internet does not run apt at every start. */
func TestAFailedCatchUpIsNotRetriedAtEveryStart(t *testing.T) {
	f := newInstallFixture(t)
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	f.wait(t)
	f.lose(t, "wireguard-tools")
	// No internet: the package lists cannot be updated.
	os.WriteFile(filepath.Join(f.root, "fail-update"), nil, 0o644)
	ctx := context.Background()
	f.in.CatchUp(ctx, CatchUpConfig{Version: "1.118.0", Every: 10 * time.Millisecond})
	if j := f.in.Current(); j.State != "failed" {
		t.Fatalf("the job did not fail: %+v", j)
	}
	if got := f.in.CatchUp(ctx, CatchUpConfig{Version: "1.118.0", Every: 10 * time.Millisecond}); len(got) != 0 {
		t.Errorf("tried again at the next start: %v", got)
	}
	// A build without a version never installs anything.
	if got := f.in.CatchUp(ctx, CatchUpConfig{Version: "dev"}); got != nil {
		t.Errorf("dev: %v", got)
	}
}
