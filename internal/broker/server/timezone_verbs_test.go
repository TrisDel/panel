package server

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/broker/proto"
)

/* The script, against a machine of the test's: with timedatectl asked (a
 * zone it lists, one it does not), and without, /etc/localtime linked. */
func TestTheZoneIsSetOnlyWhenTheMachineKnowsIt(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	os.MkdirAll(bin, 0o755)
	asked := filepath.Join(root, "asked")
	os.WriteFile(filepath.Join(bin, "timedatectl"), []byte("#!/bin/sh\nif [ \"$1\" = list-timezones ]; then printf 'Europe/Amsterdam\\nUTC\\n'; exit 0; fi\necho \"$@\" > "+asked+"\n"), 0o755)
	run := func(script, zone string, path string) (string, error) {
		cmd := exec.Command("/bin/sh", "-c", script, "panel-timezone", zone)
		cmd.Env = []string{"PATH=" + path}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run(timezoneScript, "Europe/Amsterdam", bin+":/usr/bin:/bin"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if a, _ := os.ReadFile(asked); string(a) != "set-timezone Europe/Amsterdam\n" {
		t.Errorf("asked %q", a)
	}
	os.Remove(asked)
	if out, err := run(timezoneScript, "Mars/Olympus", bin+":/usr/bin:/bin"); err == nil || !strings.Contains(out, "not a time zone this machine knows") {
		t.Errorf("an unknown zone: %v %s", err, out)
	}
	if _, err := os.Stat(asked); err == nil {
		t.Error("an unknown zone was set")
	}
	// Without timedatectl: linked, and written to /etc/timezone.
	etc, zi := filepath.Join(root, "etc"), filepath.Join(root, "zoneinfo")
	os.MkdirAll(filepath.Join(zi, "Europe"), 0o755)
	os.MkdirAll(etc, 0o755)
	os.WriteFile(filepath.Join(zi, "Europe", "Amsterdam"), []byte("TZif"), 0o644)
	script := strings.NewReplacer("/usr/share/zoneinfo/", zi+"/", "/etc/", etc+"/").Replace(timezoneScript)
	empty := filepath.Join(root, "nobin")
	os.MkdirAll(empty, 0o755)
	for _, tool := range []string{"ln", "printf"} {
		if p, err := exec.LookPath(tool); err == nil {
			os.Symlink(p, filepath.Join(empty, tool))
		}
	}
	if out, err := run(script, "Europe/Amsterdam", empty); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if l, _ := os.Readlink(filepath.Join(etc, "localtime")); l != filepath.Join(zi, "Europe", "Amsterdam") {
		t.Errorf("linked to %q", l)
	}
	if b, _ := os.ReadFile(filepath.Join(etc, "timezone")); string(b) != "Europe/Amsterdam\n" {
		t.Errorf("/etc/timezone %q", b)
	}
}

func TestTheVerbSaysWhatBecameOfIt(t *testing.T) {
	reg := NewRegistry()
	zone := "UTC"
	dir := t.TempDir()
	sh := filepath.Join(dir, "sh")
	// A shell that sets the zone it is given, as the script would.
	os.WriteFile(sh, []byte("#!/bin/sh\necho \"$4\" > "+filepath.Join(dir, "set")+"\n"), 0o755)
	RegisterTimezoneVerbs(reg, TimezoneConfig{Shell: sh, Current: func() string {
		if b, err := os.ReadFile(filepath.Join(dir, "set")); err == nil {
			return strings.TrimSpace(string(b))
		}
		return zone
	}})
	v := find(t, reg, "core.timezone.set")
	call := func(z string) (map[string]any, error) {
		raw, _ := json.Marshal(map[string]string{"zone": z})
		if err := v.Validate(raw); err != nil {
			return nil, err
		}
		got, err := v.Run(context.Background(), proto.Request{Args: raw})
		if err != nil {
			return nil, err
		}
		return got.(map[string]any), nil
	}
	if _, err := call("../../etc/shadow"); err == nil {
		t.Error("a path taken as a zone")
	}
	if got, _ := call("Etc/UTC"); got["ok"] != false {
		t.Errorf("the same zone: %v", got)
	}
	if got, err := call("Europe/Amsterdam"); err != nil || got["ok"] != true || got["was"] != "UTC" {
		t.Errorf("set: %v %v", got, err)
	}
	if !v.CoreOnly || !v.Mutates {
		t.Error("the web tier's alone, and a change")
	}
}
