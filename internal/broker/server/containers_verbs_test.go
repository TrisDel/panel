package server

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/podman"
)

/* The Containers verbs against a real Podman, where this machine has one
 * (root, podman, and busybox to make an image from; nothing is pulled). */
func podmanService(t *testing.T) string {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	bb, err := exec.LookPath("busybox")
	if _, perr := exec.LookPath("podman"); perr != nil || err != nil {
		t.Skip("no podman or busybox here")
	}
	dir := t.TempDir()
	root := filepath.Join(dir, "rootfs", "bin")
	os.MkdirAll(root, 0o755)
	b, _ := os.ReadFile(bb)
	os.WriteFile(filepath.Join(root, "busybox"), b, 0o755)
	os.Symlink("busybox", filepath.Join(root, "sleep"))
	if out, err := exec.Command("sh", "-c", "tar -C "+filepath.Join(dir, "rootfs")+
		" -c . | podman import - localhost/panel-verbs-test:1").CombinedOutput(); err != nil {
		t.Skipf("no test image: %v: %s", err, out)
	}
	sock := filepath.Join(dir, "podman.sock")
	svc := exec.Command("podman", "system", "service", "--time=0", "unix://"+sock)
	if err := svc.Start(); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { svc.Process.Kill(); svc.Wait() })
	for i := 0; i < 50; i++ {
		if _, err := podman.New(sock).Version(context.Background()); err == nil {
			return sock
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Skip("podman's service did not come up")
	return ""
}

func TestThePanelActsOnlyOnItsOwnContainers(t *testing.T) {
	sock := podmanService(t)
	// Named as the unit says: panel-<name>.service runs container <name>.
	ours, theirs, unitless := "verbsours", "panel-verbs-theirs", "panel-verbs-unitless"
	for _, n := range []string{ours, theirs, unitless} {
		exec.Command("podman", "rm", "-f", "-t", "0", n).Run()
		t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t", "0", n).Run() })
	}
	t.Cleanup(func() { exec.Command("podman", "rmi", "-f", "localhost/panel-verbs-test:1").Run() })
	for _, args := range [][]string{
		{"run", "-d", "--name", theirs, "localhost/panel-verbs-test:1", "/bin/sleep", "600"},
		// The module's label but no unit: not something the panel runs.
		{"run", "-d", "--name", unitless, "--label", podman.LabelModule + "=media",
			"localhost/panel-verbs-test:1", "/bin/sleep", "600"},
		{"run", "-d", "--name", ours, "--label", podman.LabelModule + "=media",
			"--label", LabelUnit + "=panel-" + ours + ".service", "localhost/panel-verbs-test:1", "/bin/sleep", "600"},
	} {
		if out, err := exec.Command("podman", args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	/* systemctl, played by a script: what it was asked is written down,
	 * and the container the unit runs is acted on through Podman. */
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	sc := filepath.Join(dir, "systemctl")
	os.WriteFile(sc, []byte("#!/bin/sh\necho \"$*\" >> "+shQuote(calls)+"\n"+
		`unit=$3; name=${unit#panel-}; name=${name%.service}; t=; [ "$2" = stop ] && t="-t 1"; exec podman "$2" $t "$name" >/dev/null`+"\n"), 0o755)

	reg := NewRegistry()
	gate := NewModuleGate(ModulesConfig{StatePath: filepath.Join(t.TempDir(), "state.json"),
		Modules: []ModuleInfo{{ID: "containers", Name: "Containers"}}, Logger: log.New(io.Discard, "", 0)})
	ran := filepath.Join(dir, "ran")
	RegisterContainersVerbs(reg, ContainersConfig{Socket: sock, Gate: gate, Systemctl: []string{sc},
		OnCmds: [][]string{{"sh", "-c", "echo on >> " + ran}}, Logger: log.New(io.Discard, "", 0)})
	call := func(verb string, args any) map[string]any {
		t.Helper()
		v, _ := reg.Lookup(verb)
		raw, _ := json.Marshal(args)
		if v.Validate != nil {
			if err := v.Validate(raw); err != nil {
				return map[string]any{"invalid": err.Error()}
			}
		}
		got, err := v.Run(context.Background(), proto.Request{Verb: verb, Args: raw, Actor: proto.Actor{User: "robin"}})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(got)
		var m map[string]any
		json.Unmarshal(b, &m)
		return m
	}
	stateOf := func(name string) string {
		st := call("containers.state", map[string]any{})
		list, _ := st["containers"].([]any)
		for _, x := range list {
			if c, _ := x.(map[string]any); c["name"] == name {
				m, _ := c["module"].(string)
				return c["state"].(string) + "/" + m
			}
		}
		return "missing"
	}
	if s := stateOf(ours); s != "running/apps" { // labelled media by 1.108: Apps' now
		t.Errorf("ours: %s", s)
	}
	if s := stateOf(theirs); s != "running/" {
		t.Errorf("theirs: %s", s)
	}
	for _, n := range []string{theirs, unitless} {
		if got := call("containers.action", map[string]any{"name": n, "action": "stop"}); got["ok"] != false ||
			!strings.Contains(got["problem"].(string), "not made by the panel") {
			t.Errorf("%s was acted on: %v", n, got)
		}
	}
	if got := call("containers.action", map[string]any{"name": ours, "action": "remove"}); got["invalid"] == nil {
		t.Errorf("an action outside the three got through: %v", got)
	}
	if got := call("containers.action", map[string]any{"name": "-x", "action": "stop"}); got["invalid"] == nil {
		t.Errorf("a name Podman would not give got through: %v", got)
	}
	if got := call("containers.action", map[string]any{"name": ours, "action": "stop"}); got["ok"] != true {
		t.Errorf("stop: %v", got)
	}
	if s := stateOf(ours); !strings.HasPrefix(s, "exited") && !strings.HasPrefix(s, "stopped") {
		t.Errorf("after stop, ours is %s", s)
	}
	if got := call("containers.action", map[string]any{"name": ours, "action": "start"}); got["ok"] != true {
		t.Errorf("start: %v", got)
	}
	// Through the unit, and without waiting on it.
	if b, _ := os.ReadFile(calls); string(b) != "--no-block stop panel-"+ours+".service\n--no-block start panel-"+ours+".service\n" {
		t.Errorf("systemctl was asked %q", b)
	}
	if s := stateOf(theirs); s != "running/" {
		t.Errorf("theirs is %s", s)
	}

	// Switching on: systemd told to listen. Removing Podman: refused while it holds containers.
	h := gate.hooks["containers"]
	if p := h.Enable(context.Background()); p != "" {
		t.Errorf("enable: %s", p)
	}
	if b, _ := os.ReadFile(ran); string(b) != "on\n" {
		t.Errorf("the switch-on commands ran as %q", b)
	}
	if p := h.CanRemove(); !strings.Contains(p, theirs) || !strings.Contains(p, ours) {
		t.Errorf("removing Podman with containers: %q", p)
	}
	if h.Disable != nil {
		t.Error("switching Containers off stops containers; their modules own them")
	}
}

func TestContainersWithoutPodmanSaySo(t *testing.T) {
	reg := NewRegistry()
	gate := NewModuleGate(ModulesConfig{StatePath: filepath.Join(t.TempDir(), "state.json"),
		Modules: []ModuleInfo{{ID: "containers", Name: "Containers"}}, Logger: log.New(io.Discard, "", 0)})
	RegisterContainersVerbs(reg, ContainersConfig{Socket: filepath.Join(t.TempDir(), "none.sock"),
		Gate: gate, Logger: log.New(io.Discard, "", 0)})
	v, _ := reg.Lookup("containers.state")
	got, _ := v.Run(context.Background(), proto.Request{Verb: "containers.state", Args: []byte(`{}`)})
	if m := got.(map[string]any); !strings.Contains(m["unavailable"].(string), "not answering") {
		t.Errorf("got %v", m)
	}
	// Not knowing is not a yes: removing Podman is refused.
	if p := gate.hooks["containers"].CanRemove(); !strings.Contains(p, "not answering") {
		t.Errorf("remove: %q", p)
	}
}
