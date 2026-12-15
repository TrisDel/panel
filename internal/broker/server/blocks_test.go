package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/nftconf"
)

/* Devices kept from a far end (1.157.0): kept, rendered first in the
 * router's forward chain, a name's new addresses added, let through again;
 * each change re-rendering the firewall, and nothing else doing so;
 * refused where nothing is routed. */
func TestADeviceIsKeptFromAFarEndAndLetThrough(t *testing.T) {
	// Not UTC: kept as UTC, as the page reads it.
	now := time.Date(2026, 10, 9, 22, 0, 0, 0, time.FixedZone("CEST", 2*3600))
	routes := true
	renders := 0
	path := filepath.Join(t.TempDir(), "blocked.json")
	p := NewBlocks(BlocksConfig{Path: path, Now: func() time.Time { return now },
		Available: func() bool { return routes }, Changed: func(context.Context, string, string) { renders++ }})
	reg := NewRegistry()
	RegisterBlockVerbs(reg, p)
	call := func(verb string, args any) map[string]any {
		t.Helper()
		v, _ := reg.Lookup(verb)
		raw, _ := json.Marshal(args)
		if err := v.Validate(raw); err != nil {
			t.Fatalf("%s %s: %v", verb, raw, err)
		}
		out, err := v.Run(context.Background(), proto.Request{Args: raw, Actor: proto.Actor{User: "robin"}})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(out)
		var m map[string]any
		json.Unmarshal(b, &m)
		return m
	}
	tv := "AA:BB:CC:00:11:22"
	if got := call("core.block.set", map[string]any{"mac": tv, "key": "name:WWW.YouTube.com", "addr": "142.250.74.110"}); got["ok"] != true {
		t.Fatalf("block: %v", got)
	}
	if got := call("core.block.set", map[string]any{"mac": "aa:bb:cc:00:11:33", "key": "addr:1.1.1.1", "addr": "1.1.1.1"}); got["ok"] != true {
		t.Fatalf("block an address: %v", got)
	}
	if renders != 2 {
		t.Errorf("renders %d", renders)
	}
	st := call("core.block.state", map[string]any{})
	list, _ := st["blocked"].([]any)
	if st["available"] != true || len(list) != 2 {
		t.Fatalf("state: %v", st)
	}
	first := list[0].(map[string]any)
	if first["mac"] != "aa:bb:cc:00:11:22" || first["key"] != "name:www.youtube.com" || first["by"] != "robin" ||
		fmt.Sprint(first["addrs"]) != "[142.250.74.110]" || first["at"] != "2026-10-09T20:00:00Z" {
		t.Errorf("kept: %v", first)
	}
	// In the router's ruleset, first in the forward chain, ahead of the person's own.
	own := &nftconf.Ruleset{TableName: "filter", Rules: []nftconf.Rule{{ID: "mine", Action: "accept", Chain: "forward"}}}
	cfg := FirewallConfig{LanIface: "eth1", Blocked: p.Rules}
	if r := cfg.withLocal(own).Rules; len(r) != 3 || r[0].MAC != "aa:bb:cc:00:11:22" || r[0].To != "142.250.74.110" ||
		r[0].Label != "blocked for aa:bb:cc:00:11:22: www.youtube.com" || r[1].To != "1.1.1.1" || r[2].ID != "mine" {
		t.Errorf("the router's rules: %+v", r)
	}
	// The name's other addresses: added, once; the firewall rendered for new ones only.
	if got := call("core.block.learn", map[string]any{"key": "name:www.youtube.com", "addrs": []string{"142.250.74.110", "2a00:1450:400e:80c::200e", "::ffff:142.250.74.111"}}); got["added"] != float64(2) || renders != 3 {
		t.Errorf("learn: %v, renders %d", got, renders)
	}
	if got := call("core.block.learn", map[string]any{"key": "name:www.youtube.com", "addrs": []string{"2a00:1450:400e:80c::200e"}}); got["added"] != float64(0) || renders != 3 {
		t.Errorf("learn again: %v, renders %d", got, renders)
	}
	if got := call("core.block.learn", map[string]any{"key": "name:example.com", "addrs": []string{"93.184.216.34"}}); got["added"] != float64(0) || renders != 3 {
		t.Errorf("learn for no block: %v, renders %d", got, renders)
	}
	if a := p.List()[0].Addrs; strings.Join(a, " ") != "142.250.74.110 2a00:1450:400e:80c::200e 142.250.74.111" {
		t.Errorf("addresses: %v", a)
	}
	// Blocking the same again adds its address to the one block.
	call("core.block.set", map[string]any{"mac": tv, "key": "name:www.youtube.com", "addr": "142.250.74.112"})
	if l := p.List(); len(l) != 2 || len(l[0].Addrs) != 4 || renders != 4 {
		t.Errorf("again: %+v, renders %d", l, renders)
	}
	// The same name for another device: a block of its own, learning for both.
	call("core.block.set", map[string]any{"mac": "aa:bb:cc:00:11:44", "key": "name:www.youtube.com", "addr": "142.250.74.110"})
	if got := call("core.block.learn", map[string]any{"key": "name:www.youtube.com", "addrs": []string{"142.250.74.113"}}); got["added"] != float64(2) || renders != 6 {
		t.Errorf("learn for two: %v, renders %d", got, renders)
	}
	// Let through: this device only.
	if got := call("core.block.clear", map[string]any{"mac": tv, "key": "name:www.youtube.com"}); got["was_blocked"] != true || len(p.List()) != 2 || renders != 7 {
		t.Errorf("let through: %v, renders %d", got, renders)
	}
	if l := p.List(); l[1].MAC != "aa:bb:cc:00:11:44" || l[1].Key != "name:www.youtube.com" {
		t.Errorf("the other device's block of the same name: %+v", l)
	}
	call("core.block.clear", map[string]any{"mac": "aa:bb:cc:00:11:44", "key": "name:www.youtube.com"})
	if got := call("core.block.clear", map[string]any{"mac": tv, "key": "name:www.youtube.com"}); got["was_blocked"] != false || renders != 8 {
		t.Errorf("letting through one not blocked: %v, renders %d", got, renders)
	}
	// The other device's block is untouched by letting this one through.
	if l := p.List(); len(l) != 1 || l[0].MAC != "aa:bb:cc:00:11:33" {
		t.Errorf("left: %+v", l)
	}
	// Not a router: refused, said.
	routes = false
	if got := call("core.block.set", map[string]any{"mac": tv, "key": "addr:1.1.1.1", "addr": "1.1.1.1"}); got["ok"] != false || !strings.Contains(got["problem"].(string), "router") {
		t.Errorf("not a router: %v", got)
	}
	if st := call("core.block.state", map[string]any{}); st["available"] != false {
		t.Errorf("available: %v", st)
	}
	routes = true
	// An address key whose address is another.
	if got := call("core.block.set", map[string]any{"mac": tv, "key": "addr:1.1.1.1", "addr": "1.0.0.1"}); got["ok"] != false {
		t.Errorf("another address: %v", got)
	}
	// What the verbs refuse outright.
	for verb, bad := range map[string][]string{
		"core.block.set": {
			`{"mac":"aa:bb:cc:00:11:2","key":"addr:1.1.1.1","addr":"1.1.1.1"}`,
			`{"mac":"aa:bb:cc:00:11:22","key":"1.1.1.1","addr":"1.1.1.1"}`,
			`{"mac":"aa:bb:cc:00:11:22","key":"addr:1.1.1","addr":"1.1.1.1"}`,
			`{"mac":"aa:bb:cc:00:11:22","key":"addr:::ffff:1.1.1.1","addr":"1.1.1.1"}`,
			`{"mac":"aa:bb:cc:00:11:22","key":"name:localhost","addr":"1.1.1.1"}`,
			`{"mac":"aa:bb:cc:00:11:22","key":"name:a b.com","addr":"1.1.1.1"}`,
			`{"mac":"aa:bb:cc:00:11:22","key":"name:","addr":"1.1.1.1"}`,
			`{"mac":"aa:bb:cc:00:11:22","key":"host:x.com","addr":"1.1.1.1"}`,
			`{"mac":"aa:bb:cc:00:11:22","key":"name:x.com","addr":"nope"}`,
			`{"mac":"aa:bb:cc:00:11:22","key":"name:x.com","addr":"fe80::1%eth0"}`,
			`{"mac":"aa:bb:cc:00:11:22","key":"name:x.com","addr":"1.1.1.1","x":1}`,
		},
		"core.block.clear": {
			`{"mac":"aa:bb:cc:00:11:22","key":"name:x.com","addr":"1.1.1.1"}`,
			`{"mac":"aa:bb:cc:00:11:2","key":"name:x.com"}`,
		},
		"core.block.learn": {
			`{"key":"addr:1.1.1.1","addrs":["1.1.1.1"]}`,
			`{"key":"name:x.com","addrs":[]}`,
			`{"key":"name:x.com","addrs":["nope"]}`,
			`{"key":"name:x.com","addrs":["1.1.1.1"],"mac":"aa:bb:cc:00:11:22"}`,
		},
	} {
		v, _ := reg.Lookup(verb)
		for _, b := range bad {
			if v.Validate(json.RawMessage(b)) == nil {
				t.Errorf("%s took %s", verb, b)
			}
		}
	}
	v, _ := reg.Lookup("core.block.learn")
	many := make([]string, BlockAddrsMax+1)
	for i := range many {
		many[i] = fmt.Sprintf("10.0.%d.%d", i/250, i%250+1)
	}
	raw, _ := json.Marshal(map[string]any{"key": "name:x.com", "addrs": many})
	if v.Validate(raw) == nil {
		t.Errorf("learn took %d addresses", len(many))
	}
	for _, good := range []string{"name:ipv4-c001.1.oca.nflxvideo.net", "name:_dmarc.example.com", "name:example.com.", "addr:2a00:1450:400e:80c::200e"} {
		if _, ok := blockKey(good); !ok {
			t.Errorf("refused %s", good)
		}
	}
	for _, k := range []string{"name:" + strings.Repeat("a.", 127) + "aa", "name:-x.com", "name:x..com"} {
		if _, ok := blockKey(k); ok {
			t.Errorf("took %s", k)
		}
	}
	// Called directly, as the verbs would: the case does not matter, and an address is not learned for.
	if e, problem := p.Set(context.Background(), "AA:BB:CC:00:11:55", "NAME:Example.COM", "93.184.216.34", "x"); problem != "" || e.MAC != "aa:bb:cc:00:11:55" || e.Key != "name:example.com" {
		t.Errorf("upper case: %+v %s", e, problem)
	}
	if n, problem := p.Learn(context.Background(), "addr:1.1.1.1", []string{"1.0.0.1"}); problem == "" || n != 0 {
		t.Errorf("learned for an address: %d", n)
	}
	// Kept on disk, read back; a file with something wrong in it keeps the rest.
	os.WriteFile(path, []byte(`[{"mac":"aa:bb:cc:00:11:33","key":"addr:1.1.1.1","addrs":["1.1.1.1"]},{"mac":"x","key":"addr:1.1.1.1"},{"mac":"aa:bb:cc:00:11:44","key":"bad"}]`), 0o600)
	if l := NewBlocks(BlocksConfig{Path: path}).List(); len(l) != 1 || l[0].MAC != "aa:bb:cc:00:11:33" {
		t.Errorf("read back: %+v", l)
	}
}

// The addresses one block keeps: each once, the newest, at most BlockAddrsMax.
func TestABlockKeepsItsNewestAddresses(t *testing.T) {
	var have []string
	for i := 0; i < BlockAddrsMax+5; i++ {
		var n int
		have, n = addAddrs(have, []string{fmt.Sprintf("10.0.0.%d", i+1)})
		if n != 1 {
			t.Fatalf("%d: new %d", i, n)
		}
	}
	if len(have) != BlockAddrsMax || have[0] != "10.0.0.6" || have[len(have)-1] != fmt.Sprintf("10.0.0.%d", BlockAddrsMax+5) {
		t.Errorf("kept: %d, %s..%s", len(have), have[0], have[len(have)-1])
	}
	// Seen again: the newest now, so the next new one pushes another out.
	have, n := addAddrs(have, []string{"10.0.0.6", "bad", "fe80::1%eth0"})
	if n != 0 || have[len(have)-1] != "10.0.0.6" || have[0] != "10.0.0.7" || len(have) != BlockAddrsMax {
		t.Errorf("seen again: %d, %s..%s", n, have[0], have[len(have)-1])
	}
	have, _ = addAddrs(have, []string{"10.1.0.1"})
	if have[0] != "10.0.0.8" {
		t.Errorf("pushed out: %s", have[0])
	}
	if got, _ := addAddrs([]string{"a", "b", "c"}, []string{"::ffff:1.2.3.4"}); strings.Join(got, " ") != "a b c 1.2.3.4" {
		t.Errorf("mapped: %v", got)
	}
}

// At most BlocksMax blocks.
func TestBlocksHaveALimit(t *testing.T) {
	p := NewBlocks(BlocksConfig{Path: filepath.Join(t.TempDir(), "blocked.json")})
	for i := 0; i < BlocksMax; i++ {
		if _, problem := p.Set(context.Background(), "aa:bb:cc:00:11:22", fmt.Sprintf("addr:10.0.%d.%d", i/250, i%250+1), fmt.Sprintf("10.0.%d.%d", i/250, i%250+1), "x"); problem != "" {
			t.Fatalf("%d: %s", i, problem)
		}
	}
	if _, problem := p.Set(context.Background(), "aa:bb:cc:00:11:22", "addr:10.9.9.9", "10.9.9.9", "x"); problem == "" {
		t.Error("one past the limit was taken")
	}
	// One already there is still added to.
	if _, problem := p.Set(context.Background(), "aa:bb:cc:00:11:22", "addr:10.0.0.1", "10.0.0.1", "x"); problem != "" {
		t.Errorf("one already there: %s", problem)
	}
}
