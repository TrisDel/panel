package podman

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

/* Against a real Podman, when this machine has one (and root, and a
 * busybox to make an image from -- nothing is pulled from a registry). */
func realPodman(t *testing.T) *Client {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root for Podman's rootful service")
	}
	if _, err := exec.LookPath("podman"); err != nil {
		t.Skip("no podman here")
	}
	bb, err := exec.LookPath("busybox")
	if err != nil {
		t.Skip("no busybox to make a test image from")
	}
	dir := t.TempDir()
	root := filepath.Join(dir, "rootfs", "bin")
	os.MkdirAll(root, 0o755)
	b, _ := os.ReadFile(bb)
	os.WriteFile(filepath.Join(root, "busybox"), b, 0o755)
	for _, a := range []string{"sh", "sleep"} {
		os.Symlink("busybox", filepath.Join(root, a))
	}
	tar := exec.Command("sh", "-c", "tar -C "+filepath.Join(dir, "rootfs")+" -c . | podman import - localhost/panel-podman-test:1")
	if out, err := tar.CombinedOutput(); err != nil {
		t.Skipf("could not make a test image: %v: %s", err, out)
	}
	sock := filepath.Join(dir, "podman.sock")
	svc := exec.Command("podman", "system", "service", "--time=0", "unix://"+sock)
	if err := svc.Start(); err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { svc.Process.Kill(); svc.Wait() })
	t.Cleanup(func() { exec.Command("podman", "rmi", "-f", "localhost/panel-podman-test:1").Run() })
	c := New(sock)
	for i := 0; i < 50; i++ {
		if _, err := c.Version(context.Background()); err == nil {
			return c
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Skip("podman's service did not come up")
	return nil
}

func run(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("podman", args...).CombinedOutput(); err != nil {
		t.Fatalf("podman %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

func TestContainersAreListedThePanelsFirstAndActedOn(t *testing.T) {
	c := realPodman(t)
	ctx := context.Background()
	ours, theirs := "panel-test-ours", "panel-test-theirs"
	for _, n := range []string{ours, theirs} {
		exec.Command("podman", "rm", "-f", n).Run()
		t.Cleanup(func() { exec.Command("podman", "rm", "-f", "-t", "0", n).Run() })
	}
	run(t, "run", "-d", "--name", theirs, "localhost/panel-podman-test:1", "/bin/sleep", "600")
	run(t, "run", "-d", "--name", ours, "--label", LabelModule+"=media", "localhost/panel-podman-test:1", "/bin/sleep", "600")

	list, err := c.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ct := range list {
		if ct.Name == ours || ct.Name == theirs {
			got = append(got, ct.Name+"/"+ct.Module+"/"+ct.State)
		}
	}
	// Labelled by 1.108's Media, it is Apps' now (1.109.0).
	if strings.Join(got, " ") != ours+"/apps/running "+theirs+"//running" {
		t.Errorf("listed %v", got)
	}
	/* Asked again for up to three seconds (1.145.7): in two full runs of
	 * `go test ./...` of four, Podman's one-shot stats for a container
	 * started a moment before came back without its memory. Never alone,
	 * under load, or beside the other packages that run podman; the
	 * Containers page asks again on its own. A container whose memory
	 * never comes is still a failure, said with what Podman answered. */
	memOf := func() int64 {
		if err := c.Stats(ctx, list); err != nil {
			t.Errorf("stats: %v", err)
		}
		for _, ct := range list {
			if ct.Name == ours {
				return ct.MemBytes
			}
		}
		return 0
	}
	mem := memOf()
	for i := 0; mem <= 0 && i < 6; i++ {
		time.Sleep(500 * time.Millisecond)
		mem = memOf()
	}
	if mem <= 0 {
		raw, _ := exec.Command("podman", "stats", "--no-stream", "--format", "{{.Name}} {{.MemUsage}}").CombinedOutput()
		t.Errorf("no memory figure for a running container after 3 s; podman stats says:\n%s", raw)
	}

	if err := c.Act(ctx, ours, "stop"); err != nil {
		t.Fatal(err)
	}
	if err := c.Act(ctx, ours, "stop"); err != nil {
		t.Errorf("stopping a stopped container is not a failure: %v", err)
	}
	state := func() string {
		l, _ := c.List(ctx)
		for _, ct := range l {
			if ct.Name == ours {
				return ct.State
			}
		}
		return "gone"
	}
	if s := state(); s != "exited" && s != "stopped" {
		t.Errorf("after stop: %s", s)
	}
	if err := c.Act(ctx, ours, "start"); err != nil || state() != "running" {
		t.Errorf("start: %v, %s", err, state())
	}
	if err := c.Act(ctx, ours, "restart"); err != nil || state() != "running" {
		t.Errorf("restart: %v, %s", err, state())
	}
	if err := c.Act(ctx, ours, "rm"); err == nil {
		t.Error("an action outside the three was sent")
	}
	if err := c.Act(ctx, "no-such-container", "start"); err == nil || !strings.Contains(err.Error(), "podman:") {
		t.Errorf("a missing container: %v", err)
	}
}

func TestASocketWithNobodyBehindItSaysSo(t *testing.T) {
	c := New(filepath.Join(t.TempDir(), "absent.sock"))
	if _, err := c.Version(context.Background()); !errors.Is(err, ErrUnreachable) {
		t.Errorf("got %v", err)
	}
}
