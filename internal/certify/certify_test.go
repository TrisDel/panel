package certify

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/apps"
)

/* A busybox image that serves a page on 18096 as whoever runs it; cmd is
 * the shell line it starts with. Rootful podman and root are needed, as
 * for package installer's tests. */
func testApp(t *testing.T, tag, cmd string) apps.App {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root: rootful podman")
	}
	bb, err := exec.LookPath("busybox")
	if err != nil {
		t.Skip("no busybox to make an image from")
	}
	if _, err := exec.LookPath("podman"); err != nil || exec.Command("podman", "info").Run() != nil {
		t.Skip("no working podman here")
	}
	if _, err := os.Stat("/srv"); err != nil {
		t.Skip("no /srv")
	}
	root := filepath.Join(t.TempDir(), "rootfs")
	os.MkdirAll(filepath.Join(root, "bin"), 0o755)
	b, _ := os.ReadFile(bb)
	os.WriteFile(filepath.Join(root, "bin", "busybox"), b, 0o755)
	for _, a := range []string{"sh", "sleep", "mkdir", "httpd", "nc", "echo", "cat"} {
		os.Symlink("busybox", filepath.Join(root, "bin", a))
	}
	ref := "localhost/panel-certify-test:" + tag
	c := exec.Command("sh", "-c", "tar -C "+root+` -c . | podman import --change 'CMD ["/bin/sh","-c",`+
		strconvQuote(cmd)+`]' - `+ref)
	if out, err := c.CombinedOutput(); err != nil {
		t.Skipf("could not make a test image: %v: %s", err, out)
	}
	t.Cleanup(func() { exec.Command("podman", "rmi", "-f", ref).Run() })
	return apps.App{ID: "certtest", Name: "Certify test", Version: "1", Category: "tools",
		Summary: "a test", About: "a test", Image: "localhost/panel-certify-test", Tag: tag,
		Dirs:    []apps.Dir{{Name: "config", At: "/config"}},
		Folders: []apps.Folder{{ID: "media", Label: "Media", Default: "/srv/media", At: "/media"}},
		Ports:   []apps.Port{{Name: "web", Proto: "tcp", Port: 18096, Scope: "local", Web: true}},
		Health:  apps.Health{Port: 18096, Path: "/"}}
}

func strconvQuote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"` }

const serve = "mkdir -p /config/www && cat /media/sample.txt > /config/www/index.html && exec httpd -f -p 18096 -h /config/www"

func cfg() Config {
	return Config{Wait: 30 * time.Second, Settle: time.Second, Stop: 2, Panel: "1.109.0"}
}

func checks(r apps.Report) map[string]apps.Check {
	out := map[string]apps.Check{}
	for _, c := range r.Checks {
		out[c.Name] = c
	}
	return out
}

func TestAWellBehavedAppPasses(t *testing.T) {
	a := testApp(t, "good", serve)
	r, err := Run(context.Background(), a, cfg())
	if err != nil {
		t.Fatal(err)
	}
	if !r.Passed || len(r.Checks) != 7 || r.Arch == "" || r.Podman == "" || r.Image == "" {
		t.Errorf("report: %+v", r)
	}
	if c := checks(r)["It listens only on the ports its recipe opens"]; !strings.Contains(c.Detail, "tcp/18096") {
		t.Errorf("ports: %+v", c)
	}
	if c := checks(r)["Nothing in it runs as root"]; !strings.Contains(c.Detail, "uid 65534") {
		t.Errorf("uid: %+v", c)
	}
	// Nothing is left behind: its container and folders are gone.
	if out, _ := exec.Command("podman", "ps", "-a", "--format", "{{.Names}}").Output(); strings.Contains(string(out), "panel-certify-") {
		t.Errorf("a container was left: %s", out)
	}
	if left, _ := filepath.Glob("/srv/panel-certify-*"); len(left) > 0 {
		t.Errorf("folders were left: %v", left)
	}
}

func TestAnAppListeningBeyondItsRecipeFails(t *testing.T) {
	a := testApp(t, "extra", "nc -l -p 18097 & "+serve)
	r, err := Run(context.Background(), a, cfg())
	if err != nil {
		t.Fatal(err)
	}
	c := checks(r)["It listens only on the ports its recipe opens"]
	if r.Passed || c.OK || !strings.Contains(c.Detail, "tcp/18097") {
		t.Errorf("passed with a port of its own: %+v", c)
	}
}

func TestAnAppRunAsRootFails(t *testing.T) {
	a := testApp(t, "root", serve)
	c := cfg()
	c.Account = "root"
	r, err := Run(context.Background(), a, c)
	if err != nil {
		t.Fatal(err)
	}
	if r.Passed || checks(r)["Nothing in it runs as root"].OK {
		t.Errorf("passed as root: %+v", r.Checks)
	}
}

func TestAnAppThatDoesNotAnswerFails(t *testing.T) {
	a := testApp(t, "mute", "exec sleep 600")
	c := cfg()
	c.Wait = 3 * time.Second
	r, err := Run(context.Background(), a, c)
	if err != nil {
		t.Fatal(err)
	}
	if r.Passed || checks(r)["It starts and answers its health check"].OK {
		t.Errorf("passed without answering: %+v", r.Checks)
	}
}

func TestAPortInUseStopsItBeforeAnything(t *testing.T) {
	a := testApp(t, "busy", serve)
	l, err := netListen(":18096")
	if err != nil {
		t.Skip(err)
	}
	defer l.Close()
	if _, err := Run(context.Background(), a, cfg()); err == nil || !strings.Contains(err.Error(), "tcp port 18096 is in use") {
		t.Errorf("ran with its port taken: %v", err)
	}
}

func netListen(addr string) (interface{ Close() error }, error) { return net.Listen("tcp", addr) }

// Certify writes an app's first settings as an install does, so it is
// tried as it will run: here it answers only from its first file (1.128.1).
func TestItsFirstFilesAreThere(t *testing.T) {
	a := testApp(t, "first", "exec httpd -f -p 18096 -h /config/settings")
	a.Health.Path = "/first.html"
	a.FirstFiles = []apps.FirstFile{{Dir: "config", Path: "settings/first.html", Content: "first\n"}}
	r, err := Run(context.Background(), a, cfg())
	if err != nil {
		t.Fatal(err)
	}
	if !r.Passed {
		t.Errorf("report: %+v", r)
	}
}

/* Killed and started again (1.189.2). An app that keeps a PID file --
 * removed when it is stopped properly, left when it is killed -- and will
 * not start while one is there: as Plex. Without the file named in its
 * recipe's stale_files it fails the new check and nothing else; named, the
 * check clears it as the unit does, and it passes. */
func TestAnAppKilledStartsAgainOnlyWithItsLeftoversCleared(t *testing.T) {
	const pidApp = `if [ -e /config/app.pid ]; then echo "already running"; exit 1; fi; ` +
		`echo $$ > /config/app.pid; trap "rm -f /config/app.pid; exit 0" TERM; ` +
		`mkdir -p /config/www && cat /media/sample.txt > /config/www/index.html && httpd -f -p 18096 -h /config/www & wait`
	a := testApp(t, "pidfile", pidApp)
	r, err := Run(context.Background(), a, cfg())
	if err != nil {
		t.Fatal(err)
	}
	c := checks(r)
	if r.Passed || c["It starts again after being stopped"].OK != true || c["It starts again after being killed"].OK != false ||
		!strings.Contains(c["It starts again after being killed"].Detail, "already running") {
		t.Errorf("without its leftovers cleared: passed %v, %+v", r.Passed, r.Checks)
	}
	a.StaleFiles = []apps.StaleFile{{Dir: "config", Path: "app.pid"}}
	r, err = Run(context.Background(), a, cfg())
	if err != nil {
		t.Fatal(err)
	}
	if !r.Passed || !checks(r)["It starts again after being killed"].OK {
		t.Errorf("with them cleared: %+v", r.Checks)
	}
}
