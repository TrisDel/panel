package server

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

/* clampRig is a tunnel whose size is read from a directory standing in
 * for /sys/class/net, and an nft that writes down what it was given. */
func clampRig(t *testing.T, mtu string) (SplitConfig, string) {
	t.Helper()
	dir := t.TempDir()
	sys := filepath.Join(dir, "sys")
	if mtu != "" {
		os.MkdirAll(filepath.Join(sys, "wg0"), 0o755)
		os.WriteFile(filepath.Join(sys, "wg0", "mtu"), []byte(mtu+"\n"), 0o644)
	}
	got := filepath.Join(dir, "nft.got")
	nft := filepath.Join(dir, "nft")
	os.WriteFile(nft, []byte("#!/bin/sh\necho \"ARGS $*\" >> "+got+"\n"+
		"case \"$1\" in -f) cat >> "+got+";; list) exit 1;; esac\n"), 0o755)
	clampMu.Lock()
	clampHave = map[string]string{}
	clampMu.Unlock()
	return SplitConfig{
		StateDir:    dir,
		NftPath:     nft,
		IPPath:      "true",
		SysNet:      sys,
		TunnelIface: "wg0",
		Logger:      log.New(io.Discard, "", 0),
	}, got
}

func readGot(path string) string { b, _ := os.ReadFile(path); return string(b) }

/* "Always the first time is bad and need to reload for it to start loading
 * the page" (1.228.1): connections through the tunnel are fitted to its
 * size, read from the interface. */
func TestATunnelThatIsUpIsFittedToItsSize(t *testing.T) {
	cfg, got := clampRig(t, "1420")
	if err := applyClamp(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	g := readGot(got)
	for _, want := range []string{
		"ARGS -f -",
		"table inet panel_mss {",
		`oifname "wg0" tcp flags syn / syn,rst tcp option maxseg size set rt mtu`,
		"maxseg size > 1380 tcp option maxseg size set 1380",
		"maxseg size > 1360 tcp option maxseg size set 1360",
	} {
		if !strings.Contains(g, want) {
			t.Errorf("missing %q in\n%s", want, g)
		}
	}
}

// A tunnel that isn't up has no size to fit to, and nothing is loaded.
func TestATunnelThatIsDownIsLeftAlone(t *testing.T) {
	cfg, got := clampRig(t, "")
	if err := applyClamp(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if g := readGot(got); g != "" {
		t.Errorf("nft was run for a tunnel that is down:\n%s", g)
	}
}

// A size that can't be one is refused, not loaded.
func TestANonsenseSizeIsRefused(t *testing.T) {
	cfg, got := clampRig(t, "64")
	if err := applyClamp(context.Background(), cfg); err == nil {
		t.Error("a size of 64 was accepted")
	}
	if g := readGot(got); g != "" {
		t.Errorf("nft was run:\n%s", g)
	}
}

/* Coming up fits it, whether or not any device goes over it: the whole
 * home can go over a tunnel with nothing ticked, and panel's own
 * connections do. */
func TestComingUpFitsItWithNoDeviceTicked(t *testing.T) {
	cfg, got := clampRig(t, "1380")
	var resume func(context.Context) error
	cfg.ExportPause = func(_, r func(context.Context) error) { resume = r }
	if err := RegisterSplitVerbs(NewRegistry(), cfg); err != nil {
		t.Fatal(err)
	}
	os.Remove(got) // what registration at start loaded
	if err := resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	if g := readGot(got); !strings.Contains(g, "maxseg size set 1340") {
		t.Errorf("not fitted on coming up:\n%s", g)
	}
}

/* The thirty-second look loads it again when it's missing or the tunnel's
 * size changed, and otherwise leaves it. */
func TestTheLookPutsItBack(t *testing.T) {
	cfg, got := clampRig(t, "1420")
	ensureClamp(cfg) // the fake nft says the table isn't there
	if g := readGot(got); !strings.Contains(g, "maxseg size set 1380") {
		t.Fatalf("not put back:\n%s", g)
	}
	/* Now there, at the same size: one look, nothing loaded. */
	os.WriteFile(cfg.NftPath, []byte("#!/bin/sh\necho \"ARGS $*\" >> "+got+"\ncase \"$1\" in -f) cat >> "+got+";; esac\n"), 0o755)
	os.Remove(got)
	ensureClamp(cfg)
	if g := readGot(got); strings.Contains(g, "ARGS -f") {
		t.Errorf("loaded again though nothing changed:\n%s", g)
	}
	/* The tunnel came back smaller. */
	os.WriteFile(filepath.Join(cfg.SysNet, "wg0", "mtu"), []byte("1280\n"), 0o644)
	os.Remove(got)
	ensureClamp(cfg)
	if g := readGot(got); !strings.Contains(g, "maxseg size set 1240") {
		t.Errorf("not loaded for the new size:\n%s", g)
	}
}
