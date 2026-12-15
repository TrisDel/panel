package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/broker/proto"
)

/* The household page's restarts (1.125.0): the uplink taken down and up,
 * the panel's WAN before the default route's; nothing to restart said as
 * such; a down that fails does not stop the up; an up that fails is said;
 * the machine restarted by a timer of systemd's, five seconds on. */
func TestHouseholdRestarts(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(root, "log")
	fake := func(name, body string) string {
		p := filepath.Join(root, name)
		os.WriteFile(p, []byte("#!/bin/sh\necho \""+name+" $*\" >> "+log+"\n"+body), 0o755)
		return p
	}
	ifdown := fake("ifdown", "exit 1\n") // never up: fine
	ifup := fake("ifup", "")
	run := fake("systemd-run", "")
	roles := NewNetRoles("lan0", "192.168.50.1", "wan0", filepath.Join(root, "panel.conf"))
	reg := NewRegistry()
	uplinkNow := "eth9"
	RegisterHouseholdVerbs(reg, HouseholdConfig{Ifdown: ifdown, Ifup: ifup, SystemdRun: run, Systemctl: "/bin/systemctl",
		Roles: roles, Uplink: func(context.Context) string { return uplinkNow }})
	call := func(name string) map[string]any {
		t.Helper()
		v, ok := reg.Lookup(name)
		if !ok {
			t.Fatalf("no verb %s", name)
		}
		if !v.CoreOnly || !v.Mutates {
			t.Errorf("%s is not the web tier's alone, or not marked as a change", name)
		}
		if err := v.Validate(json.RawMessage(`{"iface":"eth0"}`)); err == nil {
			t.Errorf("%s took an argument", name)
		}
		got, err := v.Run(context.Background(), proto.Request{})
		if err != nil {
			t.Fatal(err)
		}
		return got.(map[string]any)
	}
	readLog := func() string { b, _ := os.ReadFile(log); os.Remove(log); return string(b) }

	if got := call("core.uplink.restart"); got["ok"] != true || got["iface"] != "wan0" {
		t.Errorf("restart: %v", got)
	}
	if l := readLog(); l != "ifdown wan0\nifup wan0\n" {
		t.Errorf("ran:\n%s", l)
	}

	// No WAN in panel.conf: the default route's.
	roles2 := NewNetRoles("", "", "", filepath.Join(root, "panel2.conf"))
	reg2 := NewRegistry()
	RegisterHouseholdVerbs(reg2, HouseholdConfig{Ifdown: ifdown, Ifup: ifup, Roles: roles2,
		Uplink: func(context.Context) string { return uplinkNow }})
	v, _ := reg2.Lookup("core.uplink.restart")
	got, _ := v.Run(context.Background(), proto.Request{})
	if m := got.(map[string]any); m["iface"] != "eth9" {
		t.Errorf("the default route's uplink: %v", m)
	}
	readLog()
	uplinkNow = ""
	got, _ = v.Run(context.Background(), proto.Request{})
	if m := got.(map[string]any); m["ok"] != false || !strings.Contains(fmt.Sprint(m["problem"]), "no uplink") {
		t.Errorf("no uplink: %v", m)
	}
	uplinkNow = "eth9; reboot"
	got, _ = v.Run(context.Background(), proto.Request{})
	if m := got.(map[string]any); m["ok"] != false {
		t.Errorf("a name that is not an interface's was used: %v", m)
	}
	if l := readLog(); l != "" {
		t.Errorf("ran something for no uplink: %s", l)
	}

	// Up fails: said.
	os.WriteFile(ifup, []byte("#!/bin/sh\necho 'wan0: no carrier' >&2\nexit 1\n"), 0o755)
	if got := call("core.uplink.restart"); got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), "no carrier") {
		t.Errorf("a failed up: %v", got)
	}

	readLog()
	if got := call("core.system.reboot"); got["ok"] != true {
		t.Errorf("reboot: %v", got)
	}
	if l := readLog(); !strings.HasPrefix(l, "systemd-run --on-active=5 ") || !strings.HasSuffix(l, "/bin/systemctl reboot\n") {
		t.Errorf("the restart: %q", l)
	}
}
