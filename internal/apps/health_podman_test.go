package apps

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

/* On a real podman (1.132.0, decision 177): an image with a HEALTHCHECK of
 * its own, run with the panel's arguments, has none. Plex's image checks
 * itself every five seconds otherwise, each run a systemd unit. */
func TestThePanelsArgumentsLeaveNoImageHealthCheck(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: rootful podman")
	}
	podman, err := exec.LookPath("podman")
	bb, err2 := exec.LookPath("busybox")
	if err != nil || err2 != nil || exec.Command(podman, "info").Run() != nil {
		t.Skip("no working podman, or no busybox to make an image from")
	}
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	os.MkdirAll(filepath.Join(root, "bin"), 0o755)
	b, _ := os.ReadFile(bb)
	os.WriteFile(filepath.Join(root, "bin", "busybox"), b, 0o755)
	for _, n := range []string{"sh", "sleep"} {
		os.Symlink("busybox", filepath.Join(root, "bin", n))
	}
	if out, err := exec.Command("sh", "-c", "tar -C "+root+" -c . | "+podman+" import - localhost/panel-hc-base").CombinedOutput(); err != nil {
		t.Skipf("could not make a base image: %v: %s", err, out)
	}
	t.Cleanup(func() {
		exec.Command(podman, "rmi", "-f", "localhost/panel-hc-test:1", "localhost/panel-hc-base").Run()
	})
	os.WriteFile(filepath.Join(dir, "Containerfile"), []byte("FROM localhost/panel-hc-base\n"+
		"HEALTHCHECK --interval=5s CMD [\"/bin/sh\",\"-c\",\"true\"]\nCMD [\"/bin/sleep\",\"300\"]\n"), 0o644)
	if out, err := exec.Command(podman, "build", "--format", "docker", "-q", "-t", "localhost/panel-hc-test:1", dir).CombinedOutput(); err != nil {
		t.Skipf("could not build an image with a health check: %v: %s", err, out)
	}
	a := App{ID: "hctest", Name: "Health test", Image: "localhost/panel-hc-test", Tag: "1"}
	args, err := a.RunArgs(UnitParams{DataRoot: dir, Folders: map[string]string{}, UID: 65534, GID: 65534}, "panel-hctest")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(podman, append([]string{"run"}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("podman run: %v: %s", err, out)
	}
	t.Cleanup(func() { exec.Command(podman, "rm", "-f", "-t", "0", "panel-hctest").Run() })
	out, err := exec.Command(podman, "inspect", "panel-hctest", "--format",
		"{{if .Config.Healthcheck}}{{.Config.Healthcheck.Test}}{{else}}none{{end}}").CombinedOutput()
	if err != nil {
		t.Fatalf("inspect: %v: %s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "[NONE]" && got != "none" {
		t.Errorf("the image's health check runs: %s", got)
	}
}
