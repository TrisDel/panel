package server

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/broker/proto"
)

/* Counting for the daily allowance (1.141.0): the table loaded for the
 * devices asked about, loaded again only when they change, read back by
 * hardware address; taken away with no devices, or where the machine
 * routes nobody; bad addresses refused before nft is run. A fake nft
 * writes down what it was asked and answers with counters from a file. */
func TestUsageCountsTheDevicesAskedAbout(t *testing.T) {
	dir := t.TempDir()
	nft := filepath.Join(dir, "nft")
	log1 := filepath.Join(dir, "calls")
	counters := filepath.Join(dir, "counters.json")
	os.WriteFile(nft, []byte("#!/bin/sh\necho \"$*\" >> "+log1+"\nif [ \"$1\" = -f ]; then cat >> "+log1+".prog; fi\n"+
		"if [ \"$1\" = -j ]; then cat "+counters+"; fi\n"), 0o755)
	os.WriteFile(counters, []byte(`{"nftables":[{"counter":{"name":"u_aabbcc000001","table":"panel_usage","packets":300,"bytes":40000}}]}`), 0o644)
	routes := true
	clock := time.Date(2026, 10, 7, 18, 0, 0, 0, time.UTC)
	u := NewUsage(UsageConfig{NftPath: nft, Available: func() bool { return routes }, Lan: func() string { return "br-lan" },
		Now: func() time.Time { return clock }, Logger: log.New(io.Discard, "", 0)})
	reg := NewRegistry()
	RegisterUsageVerbs(reg, u)
	v, _ := reg.Lookup("core.usage.read")
	call := func(args string) (UsageReading, error) {
		t.Helper()
		if err := v.Validate(json.RawMessage(args)); err != nil {
			return UsageReading{}, err
		}
		got, err := v.Run(context.Background(), proto.Request{Args: json.RawMessage(args), Actor: proto.Actor{User: "(schedule)"}})
		if err != nil {
			return UsageReading{}, err
		}
		return got.(UsageReading), nil
	}
	calls := func() []string {
		b, _ := os.ReadFile(log1)
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}

	r, err := call(`{"macs":["AA:BB:CC:00:00:01","aa:bb:cc:00:00:02"]}`)
	if err != nil || !r.Available || !r.Since.Equal(clock) || r.Devices["aa:bb:cc:00:00:01"].Packets != 300 {
		t.Fatalf("first reading: %+v %v", r, err)
	}
	if _, ok := r.Devices["aa:bb:cc:00:00:02"]; ok {
		t.Errorf("a counter nft did not report: %+v", r.Devices)
	}
	prog, _ := os.ReadFile(log1 + ".prog")
	if !strings.Contains(string(prog), `iifname "br-lan" ether saddr aa:bb:cc:00:00:02 counter name "u_aabbcc000002"`) {
		t.Errorf("the program loaded:\n%s", prog)
	}
	// The same devices, a minute on: read, not loaded again.
	clock = clock.Add(time.Minute)
	if r, _ = call(`{"macs":["aa:bb:cc:00:00:02","aa:bb:cc:00:00:01"]}`); !r.Since.Equal(clock.Add(-time.Minute)) {
		t.Errorf("loaded again for the same devices: since %v", r.Since)
	}
	if c := calls(); len(c) != 3 || c[0] != "-f -" || c[2] != "-j list counters table inet panel_usage" {
		t.Errorf("nft asked: %q", c)
	}
	// Another device: loaded again, from now.
	if r, _ = call(`{"macs":["aa:bb:cc:00:00:03"]}`); !r.Since.Equal(clock) || len(calls()) != 5 {
		t.Errorf("a new set not loaded: %+v %q", r, calls())
	}
	// None: the table taken away, once.
	call(`{"macs":[]}`)
	call(`{"macs":[]}`)
	if c := calls(); len(c) != 6 || c[5] != "delete table inet panel_usage" {
		t.Errorf("not taken away once: %q", c)
	}
	// Not a router: nothing counted, nothing loaded.
	routes = false
	if r, _ = call(`{"macs":["aa:bb:cc:00:00:01"]}`); r.Available || len(calls()) != 6 {
		t.Errorf("counted on a machine that routes nobody: %+v %q", r, calls())
	}
	routes = true
	// Refused before nft is run.
	for _, bad := range []string{`{"macs":["aa:bb:cc:00:00:0z"]}`, `{"macs":["aa:bb:cc:00:00:01\"; flush ruleset"]}`, `{"other":1}`} {
		if _, err := call(bad); err == nil {
			t.Errorf("%s taken", bad)
		}
	}
	// nft failing to load: an error, and loaded again at the next ask, even for the set before.
	call(`{"macs":["aa:bb:cc:00:00:01"]}`)
	os.WriteFile(nft, []byte("#!/bin/sh\necho \"$*\" >> "+log1+"\nexit 1\n"), 0o755)
	if _, err := call(`{"macs":["aa:bb:cc:00:00:05"]}`); err == nil {
		t.Error("a table that would not load said counted")
	}
	os.WriteFile(nft, []byte("#!/bin/sh\necho \"$*\" >> "+log1+"\nif [ \"$1\" = -j ]; then cat "+counters+"; fi\n"), 0o755)
	before := len(calls())
	call(`{"macs":["aa:bb:cc:00:00:01"]}`)
	if c := calls(); len(c) != before+2 || c[before] != "-f -" {
		t.Errorf("not loaded again after failing: %q", c[before:])
	}
}
