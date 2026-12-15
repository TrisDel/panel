package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/broker/proto"
)

func TestANameIsOneLabel(t *testing.T) {
	for name, ok := range map[string]bool{"pi": true, "nas-2": true, "a": true, strings.Repeat("a", 63): true,
		"": false, "Pi": false, "-pi": false, "pi-": false, "pi.local": false, "pi_2": false, "12345": false,
		strings.Repeat("a", 64): false, "localhost": false, "pi 2": false, "pi;reboot": false} {
		if got := HostnameProblem(name) == ""; got != ok {
			t.Errorf("%q: accepted %v", name, got)
		}
	}
}

/* The script itself, against an /etc of the test's: hostnamectl asked
 * where there is one, /etc/hostname written where there is not, and the
 * 127.0.1.1 line in /etc/hosts changed -- or added, when there is none. */
func TestTheNameReachesHostsAndHostname(t *testing.T) {
	for _, withCtl := range []bool{true, false} {
		root := t.TempDir()
		etc := filepath.Join(root, "etc")
		bin := filepath.Join(root, "bin")
		os.MkdirAll(etc, 0o755)
		os.MkdirAll(bin, 0o755)
		os.WriteFile(filepath.Join(etc, "hosts"), []byte("127.0.0.1\tlocalhost\n127.0.1.1\traspberrypi\n::1\tlocalhost\n"), 0o644)
		os.WriteFile(filepath.Join(etc, "hostname"), []byte("raspberrypi\n"), 0o644)
		asked := filepath.Join(root, "asked")
		if withCtl {
			os.WriteFile(filepath.Join(bin, "hostnamectl"), []byte("#!/bin/sh\necho \"$@\" > "+asked+"\n"), 0o755)
		}
		os.WriteFile(filepath.Join(bin, "hostname"), []byte("#!/bin/sh\necho \"hostname $@\" > "+asked+"\n"), 0o755)
		script := strings.ReplaceAll(hostnameScript, "/etc/", etc+"/")
		cmd := exec.Command("/bin/sh", "-c", script, "panel-hostname", "nas-2")
		cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		hosts, _ := os.ReadFile(filepath.Join(etc, "hosts"))
		if string(hosts) != "127.0.0.1\tlocalhost\n127.0.1.1\tnas-2\n::1\tlocalhost\n" {
			t.Errorf("hosts:\n%s", hosts)
		}
		a, _ := os.ReadFile(asked)
		hn, _ := os.ReadFile(filepath.Join(etc, "hostname"))
		if withCtl && (string(a) != "set-hostname nas-2\n" || string(hn) != "raspberrypi\n") {
			t.Errorf("with hostnamectl: asked %q, hostname file %q", a, hn)
		}
		if !withCtl && (string(a) != "hostname nas-2\n" || string(hn) != "nas-2\n") {
			t.Errorf("without: asked %q, hostname file %q", a, hn)
		}
	}
	// No line for 127.0.1.1: one is added.
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "hosts"), []byte("127.0.0.1\tlocalhost\n"), 0o644)
	os.WriteFile(filepath.Join(root, "hostname"), nil, 0o644)
	script := strings.ReplaceAll(hostnameScript, "/etc/", root+"/")
	cmd := exec.Command("/bin/sh", "-c", strings.ReplaceAll(script, "hostname \"$new\"", "true"), "x", "nas-2")
	cmd.Env = []string{"PATH=/nonexistent:/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if hosts, _ := os.ReadFile(filepath.Join(root, "hosts")); string(hosts) != "127.0.0.1\tlocalhost\n127.0.1.1\tnas-2\n" {
		t.Errorf("added:\n%s", hosts)
	}
}

func TestTheVerbSetsTheNameAndSaysWhatItWas(t *testing.T) {
	root := t.TempDir()
	cur := filepath.Join(root, "name")
	os.WriteFile(cur, []byte("raspberrypi"), 0o644)
	shell := filepath.Join(root, "sh")
	// The shell, as systemd would run the script: $4 is the name.
	os.WriteFile(shell, []byte("#!/bin/sh\nprintf %s \"$4\" > "+cur+"\n"), 0o755)
	sc := filepath.Join(root, "systemctl")
	os.WriteFile(sc, []byte("#!/bin/sh\necho \"$@\" >> "+root+"/sc.log\n"), 0o755)
	reg := NewRegistry()
	RegisterHostnameVerbs(reg, HostnameConfig{Shell: shell, Systemctl: sc,
		Current: func() string { b, _ := os.ReadFile(cur); return string(b) }})
	v, _ := reg.Lookup("core.hostname.set")
	if err := v.Validate(json.RawMessage(`{"name":"Bad Name"}`)); err == nil {
		t.Error("a bad name passed")
	}
	run := func(name string) map[string]any {
		got, err := v.Run(context.Background(), proto.Request{Args: json.RawMessage(`{"name":"` + name + `"}`)})
		if err != nil {
			t.Fatal(err)
		}
		return got.(map[string]any)
	}
	if got := run("raspberrypi"); got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), "already") {
		t.Errorf("the same name: %v", got)
	}
	if got := run("nas-2"); got["ok"] != true || got["was"] != "raspberrypi" {
		t.Errorf("renamed: %v", got)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "sc.log")); string(b) != "try-restart wsdd2.service\n" {
		t.Errorf("wsdd2: %q", b)
	}
	// Set, and the machine says otherwise: said.
	os.WriteFile(shell, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	if got := run("other"); got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), "still says") {
		t.Errorf("not taken: %v", got)
	}
	os.WriteFile(shell, []byte("#!/bin/sh\necho 'hostnamectl: access denied' >&2; exit 1\n"), 0o755)
	if got := run("other"); got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), "access denied") {
		t.Errorf("failed: %v", got)
	}
}
