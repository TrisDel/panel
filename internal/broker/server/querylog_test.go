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
	"panel/internal/dnsmasqconf"
)

/* Lookups logged for today only, from now on, or not (1.158.0, decision
 * 255): written into the settings and dnsmasq's file, not through
 * commit-confirm; "for today only" switched off at midnight; neither while
 * a change waits to be confirmed, nor -- the switch -- while Router is off. */
func TestLookupsAreLoggedForTodayOrFromNowOn(t *testing.T) {
	stubStartup(t, nil)
	dir := t.TempDir()
	ctl := &DHCPControl{}
	gate := NewModuleGate(ModulesConfig{StatePath: filepath.Join(dir, "state.json"),
		Modules: []ModuleInfo{{ID: "dhcp", Name: "DHCP"}}, Logger: log.New(io.Discard, "", 0)})
	reg := NewRegistry()
	if err := RegisterDHCPVerbs(reg, DHCPConfig{BlocklistDir: filepath.Join(dir, "blocklists"),
		ConfPath: filepath.Join(dir, "dnsmasq.conf"), StateDir: filepath.Join(dir, "state"),
		LanIface: "eth1", LanAddr: "192.168.50.1", ServiceCmd: []string{"true"}, Gate: gate,
		BlocklistFile: filepath.Join(dir, ".panel-blocked.servers"), Control: ctl, Logger: log.New(io.Discard, "", 0)}); err != nil {
		t.Fatal(err)
	}
	stored := func() dnsmasqconf.Config {
		var m dnsmasqconf.Config
		b, _ := os.ReadFile(ctl.mgr.ModelPath())
		json.Unmarshal(b, &m)
		return m
	}
	conf := func() string {
		b, _ := os.ReadFile(filepath.Join(dir, "dnsmasq.conf"))
		return string(b)
	}
	v, _ := reg.Lookup("dns.querylog.set")
	call := func(mode string) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"mode": mode})
		if err := v.Validate(raw); err != nil {
			t.Fatal(err)
		}
		out, err := v.Run(context.Background(), proto.Request{Args: raw})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(out)
		var m map[string]any
		json.Unmarshal(b, &m)
		return m
	}
	if v.Module != "dns" || !v.Mutates {
		t.Errorf("the verb: %+v", v)
	}
	if got := call("today"); got["ok"] != true {
		t.Fatalf("today: %v", got)
	}
	if m := stored(); !m.LogQueries || !m.LogQueriesToday || !strings.Contains(conf(), "\nlog-queries\n") {
		t.Errorf("today: %+v\n%s", m, conf())
	}
	raw, _ := json.Marshal(map[string]any{"mode": "today"})
	if d := v.Detail(raw); d != "lookups logged for today only" {
		t.Errorf("detail: %q", d)
	}
	// Midnight: off.
	if did, err := ctl.MidnightLog(); !did || err != nil {
		t.Errorf("midnight: %v %v", did, err)
	}
	if m := stored(); m.LogQueries || m.LogQueriesToday || strings.Contains(conf(), "log-queries") {
		t.Errorf("after midnight: %+v", m)
	}
	if did, _ := ctl.MidnightLog(); did {
		t.Error("midnight with nothing for today")
	}
	// From now on: midnight leaves it.
	call("on")
	if did, _ := ctl.MidnightLog(); did || !stored().LogQueries || stored().LogQueriesToday {
		t.Errorf("from now on, at midnight: %+v", stored())
	}
	call("today")
	call("off")
	if m := stored(); m.LogQueries || m.LogQueriesToday || strings.Contains(conf(), "log-queries") {
		t.Errorf("off: %+v", m)
	}
	// Not while a change waits to be confirmed.
	call("today")
	ctl.mgr.mu.Lock()
	ctl.mgr.pending = &PendingCommit{Token: "t", Deadline: time.Now().Add(time.Minute)}
	ctl.mgr.mu.Unlock()
	if got := call("off"); got["ok"] != false || !strings.Contains(got["problem"].(string), "waiting to be confirmed") {
		t.Errorf("pending: %v", got)
	}
	if did, err := ctl.MidnightLog(); did || err == nil || !stored().LogQueries {
		t.Errorf("midnight while pending: %v %v", did, err)
	}
	ctl.mgr.mu.Lock()
	ctl.mgr.pending = nil
	ctl.mgr.mu.Unlock()
	// Router off: not switched; at midnight written for later, dnsmasq's file left.
	gate.mu.Lock()
	if gate.off == nil {
		gate.off = map[string]bool{}
	}
	gate.off["dhcp"] = true
	gate.mu.Unlock()
	if got := call("on"); got["ok"] != false || !strings.Contains(got["problem"].(string), "Router is off") {
		t.Errorf("router off: %v", got)
	}
	before := conf()
	if did, err := ctl.MidnightLog(); !did || err != nil || stored().LogQueries || conf() != before {
		t.Errorf("midnight, router off: %v %v %+v", did, err, stored())
	}
	// What the verb refuses.
	for _, bad := range []string{`{}`, `{"mode":"yes"}`, `{"mode":"on","x":1}`, `[]`} {
		if v.Validate(json.RawMessage(bad)) == nil {
			t.Errorf("took %s", bad)
		}
	}
	// No settings yet: from the defaults.
	os.Remove(ctl.mgr.ModelPath())
	gate.mu.Lock()
	gate.off["dhcp"] = false
	gate.mu.Unlock()
	if got := call("on"); got["ok"] != true || stored().Interface != "eth1" || !stored().LogQueries {
		t.Errorf("from nothing stored: %v %+v", got, stored())
	}
	// Nothing stored: the page's own defaults, for this LAN.
	os.Remove(ctl.mgr.ModelPath())
	if m, err := ctl.model(); err != nil || m.Interface != "eth1" || m.DNSServer != "192.168.50.1" {
		t.Errorf("the defaults: %+v %v", m, err)
	}
	// Without the broker's settings: said.
	var none *DHCPControl
	if err := none.SetQueryLog("on"); err == nil {
		t.Error("no control")
	}
	if did, err := none.MidnightLog(); did || err != nil {
		t.Errorf("no control at midnight: %v %v", did, err)
	}
	if err := ctl.SetQueryLog("sometimes"); err == nil {
		t.Error("a mode that is none")
	}
}
