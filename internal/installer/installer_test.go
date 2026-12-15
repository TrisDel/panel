package installer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/pkgbundle"
)

/* What the installer will do is fixed, and a caller cannot reach apt's
 * options through it: apt's options include APT::Update::Pre-Invoke, a
 * shell command run as root. */
func TestNothingACallerSendsBecomesAnAptOption(t *testing.T) {
	bad := []AptRequest{
		{Kind: "install", Packages: []string{"-oAPT::Update::Pre-Invoke::=touch /x"}},
		{Kind: "install", Packages: []string{"--allow-unauthenticated"}},
		{Kind: "install", Packages: []string{"wireguard", "-s"}},
		{Kind: "install", Packages: []string{"Wireguard"}},
		{Kind: "install", Packages: []string{"a b"}},
		{Kind: "install"},
		{Kind: "update", Packages: []string{"x1"}},
		{Kind: "source", Packages: []string{"x1"}},
		{Kind: "remove", Source: "bundle", Packages: []string{"x1"}},
		{Kind: "install", Source: "file:/tmp", Packages: []string{"x1"}},
		{Kind: "", Packages: []string{"x1"}},
	}
	for _, r := range bad {
		if err := r.Check(); err == nil {
			t.Errorf("accepted %+v", r)
		}
	}
	good := []AptRequest{
		{Kind: "update"},
		{Kind: "update", Source: "bundle"},
		{Kind: "install", Source: "internet", Packages: []string{"wireguard-tools", "libc6", "g++"}},
		{Kind: "install", Simulate: true, Packages: []string{"dnsmasq-base"}},
		{Kind: "purge", Packages: []string{"jellyfin"}},
	}
	for _, r := range good {
		if err := r.Check(); err != nil {
			t.Errorf("refused %+v: %v", r, err)
		}
	}
}

// The command lines are the ones the broker ran before 1.104.0.
func TestTheCommandLinesAreTheBrokersOld(t *testing.T) {
	cases := []struct {
		r    AptRequest
		want string
	}{
		{AptRequest{Kind: "update"}, "update"},
		{AptRequest{Kind: "install", Packages: []string{"a1", "b2"}},
			"install -y --no-install-recommends --no-remove -o Dpkg::Options::=--force-confdef " +
				"-o Dpkg::Options::=--force-confold -- a1 b2"},
		{AptRequest{Kind: "install", Simulate: true, Packages: []string{"a1"}},
			"-s install -y --no-install-recommends --no-remove -o Dpkg::Options::=--force-confdef " +
				"-o Dpkg::Options::=--force-confold -- a1"},
		{AptRequest{Kind: "remove", Simulate: true, Packages: []string{"a1"}}, "-s remove -- a1"},
		{AptRequest{Kind: "purge", Packages: []string{"a1"}}, "-y purge -- a1"},
	}
	for _, c := range cases {
		if got := strings.Join(c.r.args(), " "); got != c.want {
			t.Errorf("%+v:\n got %s\nwant %s", c.r, got, c.want)
		}
	}
}

/* --- the line ----------------------------------------------------------- */

type fakeOps struct {
	mu     sync.Mutex
	calls  []string
	block  chan struct{}
	cancel chan struct{}
}

func (f *fakeOps) note(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *fakeOps) Configure(ctx context.Context) (string, error) {
	f.note("configure")
	return "dpkg: nothing to do", nil
}
func (f *fakeOps) OpenBundle(ctx context.Context, m string, p []string) (pkgbundle.Meta, string) {
	f.note("open " + m)
	return pkgbundle.Meta{Module: m, Arch: "amd64"}, ""
}
func (f *fakeOps) CheckBundle() string { f.note("check"); return "too old" }
func (f *fakeOps) CleanBundle()        { f.note("clean") }
func (f *fakeOps) Apt(ctx context.Context, r AptRequest, progress func(string)) (string, error) {
	f.note("apt " + strings.Join(r.args(), " "))
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			close(f.cancel)
			return "", ctx.Err()
		}
	}
	if progress != nil {
		progress("Downloading, 50%")
		progress("Installing a1")
	}
	if r.Kind == "remove" {
		return "E: no", errors.New("exit status 100")
	}
	return "done", nil
}
func (f *fakeOps) App(ctx context.Context, r AppRequest, progress func(string)) (string, error) {
	f.note("app " + r.Op + " " + r.App + " " + r.Folders["media"])
	if progress != nil {
		progress("Downloading Jellyfin 12.1")
	}
	return "set up", nil
}
func (f *fakeOps) Disk(ctx context.Context, r DiskRequest, progress func(string)) (string, error) {
	f.note("disk " + r.Op + " " + r.Disk + r.Part + " " + r.Name)
	return "done", nil
}
func (f *fakeOps) OS(ctx context.Context, op string, progress func(string)) (OSResult, string, error) {
	f.note("os " + op)
	if progress != nil {
		progress("Reading Debian's lists")
	}
	return OSResult{Installed: []OSPackage{{Name: "libc6", From: "2.41-12", To: "2.41-12+deb13u1"}},
		Restart: OSRestart{Needed: true, Programs: []string{"sshd"}}}, "1 update installed; a restart is needed", nil
}
func (f *fakeOps) Machine(ctx context.Context, r MachineRequest, progress func(string)) (string, error) {
	f.note("machine " + r.Op + " " + r.Disk)
	if progress != nil {
		progress("copying the system -- this is the slow part, several minutes")
	}
	return "Installed onto /dev/" + r.Disk + ".", nil
}
func (f *fakeOps) DoH(ctx context.Context) (string, error) {
	f.note("doh")
	return "set up", nil
}
func (f *fakeOps) Upgrade(ctx context.Context, op, by string, args json.RawMessage) (map[string]any, error) {
	f.note("upgrade " + op + " by " + by + " " + string(args))
	return map[string]any{"ok": true, "version": "9.9.9"}, nil
}

func serveFake(t *testing.T, ops Ops, allow Allow) *Client {
	t.Helper()
	path := filepath.Join(t.TempDir(), "i.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go Serve(ln, ops, allow, log.New(io.Discard, "", 0))
	return &Client{Path: path}
}

func anyone(int32, uint32) error { return nil }

func TestTheBrokerAsksAndTheInstallerAnswers(t *testing.T) {
	ops := &fakeOps{}
	cl := serveFake(t, ops, anyone)
	ctx := context.Background()

	if out, err := cl.Configure(ctx); err != nil || out != "dpkg: nothing to do" {
		t.Errorf("configure: %q %v", out, err)
	}
	if m, p := cl.OpenBundle(ctx, "vpn", []string{"wireguard-tools"}); p != "" || m.Module != "vpn" || m.Arch != "amd64" {
		t.Errorf("open: %+v %q", m, p)
	}
	if p := cl.CheckBundle(); p != "too old" {
		t.Errorf("check: %q", p)
	}
	var seen []string
	out, err := cl.Apt(ctx, AptRequest{Kind: "install", Packages: []string{"a1"}}, func(s string) { seen = append(seen, s) })
	if err != nil || out != "done" {
		t.Errorf("apt: %q %v", out, err)
	}
	if !reflect.DeepEqual(seen, []string{"Downloading, 50%", "Installing a1"}) {
		t.Errorf("progress: %v", seen)
	}
	// A failure keeps apt's output, which is what the job reports from.
	out, err = cl.Apt(ctx, AptRequest{Kind: "remove", Packages: []string{"a1"}}, nil)
	if err == nil || out != "E: no" {
		t.Errorf("a failed removal: %q %v", out, err)
	}
	res, err := cl.Upgrade(ctx, "apply", "robin", json.RawMessage(`{"version":"9.9.9"}`))
	if err != nil || res["ok"] != true || res["version"] != "9.9.9" {
		t.Errorf("upgrade: %v %v", res, err)
	}
	seen = nil
	out, err = cl.App(ctx, AppRequest{Op: "setup", App: "jellyfin", Folders: map[string]string{"media": "/srv/media"}}, func(s string) { seen = append(seen, s) })
	if err != nil || out != "set up" || !reflect.DeepEqual(seen, []string{"Downloading Jellyfin 12.1"}) {
		t.Errorf("app: %q %v %v", out, err, seen)
	}
	cl.CleanBundle()
}

// A request the installer does not do is refused before it reaches Ops.
func TestTheInstallerRefusesWhatItDoesNotDo(t *testing.T) {
	ops := &fakeOps{}
	cl := serveFake(t, ops, anyone)
	ctx := context.Background()
	if _, err := cl.Apt(ctx, AptRequest{Kind: "install", Packages: []string{"-oX=y"}}, nil); err == nil {
		t.Error("an option passed as a package name was run")
	}
	/* An application: only one of the panel's, only set up or removed,
	 * and never with a folder in the system's own places (1.108.0). */
	for _, a := range []AppRequest{
		{Op: "setup", App: "nginx", Folders: map[string]string{"media": "/srv/media"}},
		{Op: "setup", App: "jellyfin", Folders: map[string]string{"media": "/etc"}},
		{Op: "setup", App: "jellyfin", Folders: map[string]string{"media": "/srv/a:/etc"}},
		{Op: "setup", App: "jellyfin", Folders: map[string]string{"media": ""}},
		{Op: "exec", App: "jellyfin"},
	} {
		if _, err := cl.App(ctx, a, nil); err == nil {
			t.Errorf("%+v was done", a)
		}
	}
	r, err := cl.call(ctx, request{Op: "exec"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if r.Error == "" {
		t.Error("an unknown job was not refused")
	}
	ops.mu.Lock()
	defer ops.mu.Unlock()
	for _, c := range ops.calls {
		if strings.Contains(c, "-oX") || strings.HasPrefix(c, "app") {
			t.Errorf("reached apt: %s", c)
		}
	}
}

// Only the caller the master vouches for is answered.
func TestOnlyTheBrokerIsAnswered(t *testing.T) {
	ops := &fakeOps{}
	cl := serveFake(t, ops, func(pid int32, uid uint32) error {
		return errors.New("the master says this is mod-net, not the broker")
	})
	if _, err := cl.Configure(context.Background()); err == nil {
		t.Error("a caller the master did not vouch for was answered")
	}
	ops.mu.Lock()
	defer ops.mu.Unlock()
	if len(ops.calls) != 0 {
		t.Errorf("ran %v for it", ops.calls)
	}
}

// The job lasts while the broker's connection does.
func TestAJobStopsWhenTheBrokerGoesAway(t *testing.T) {
	ops := &fakeOps{block: make(chan struct{}), cancel: make(chan struct{})}
	cl := serveFake(t, ops, anyone)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := cl.Apt(ctx, AptRequest{Kind: "install", Packages: []string{"a1"}}, nil)
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case <-ops.cancel:
	case <-time.After(5 * time.Second):
		t.Fatal("the job went on after the broker went away")
	}
	if err := <-done; err == nil {
		t.Error("the broker was told a cancelled job succeeded")
	}
}

func TestAnInstallerThatIsNotThereSaysSo(t *testing.T) {
	cl := &Client{Path: filepath.Join(t.TempDir(), "absent.sock")}
	if _, err := cl.Configure(context.Background()); !errors.Is(err, ErrUnreachable) {
		t.Errorf("got %v", err)
	}
	if _, p := cl.OpenBundle(context.Background(), "vpn", []string{"x1"}); !strings.Contains(p, "cannot be reached") {
		t.Errorf("open: %q", p)
	}
}

func TestTheMasterMustSayItIsTheBroker(t *testing.T) {
	answers := map[int32]string{10: "brokerd", 11: "mod-net", 12: "api"}
	allow := BrokerOnly(func(pid int32) (string, error) {
		if pid == 13 {
			return "", errors.New("the master cannot be asked")
		}
		return answers[pid], nil
	})
	if err := allow(10, 0); err != nil {
		t.Errorf("the broker was refused: %v", err)
	}
	for _, pid := range []int32{11, 12, 13, 99} {
		if err := allow(pid, 0); err == nil {
			t.Errorf("pid %d (%q) was let in", pid, answers[pid])
		}
	}
	if err := allow(10, 1000); err == nil {
		t.Error("the broker's pid with another uid was let in")
	}
}

// Started only for a job, it goes when there is none -- not during one.
func TestTheInstallerGoesWhenIdleButNotMidJob(t *testing.T) {
	path := filepath.Join(t.TempDir(), "i.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ops := &fakeOps{block: make(chan struct{}), cancel: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- ServeUntilIdle(ln, ops, anyone, log.New(io.Discard, "", 0), 200*time.Millisecond) }()

	cl := &Client{Path: path}
	jobDone := make(chan error, 1)
	go func() {
		_, err := cl.Apt(context.Background(), AptRequest{Kind: "install", Packages: []string{"a1"}}, nil)
		jobDone <- err
	}()
	select {
	case <-done:
		t.Fatal("it went while a job was running")
	case <-time.After(800 * time.Millisecond):
	}
	close(ops.block)
	if err := <-jobDone; err != nil {
		t.Fatalf("the job: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("went with %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("it did not go once idle")
	}
}

/* The master holds the socket, so connecting always works -- even when the
 * installer could not start. The broker must hear that in seconds, not
 * after the whole job's time (review, 1.104.0). */
func TestASocketWithNobodyBehindItIsSaidQuickly(t *testing.T) {
	old := readyWait
	readyWait = 300 * time.Millisecond
	defer func() { readyWait = old }()
	path := filepath.Join(t.TempDir(), "held.sock")
	ln, err := net.Listen("unix", path) // held, never accepted: the master's
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	start := time.Now()
	_, err = (&Client{Path: path}).Configure(context.Background())
	if !errors.Is(err, ErrNotStarted) {
		t.Errorf("got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("took %s", time.Since(start))
	}
	/* And refused by the installer: said the same way, not as a hang --
	 * nor as nothing there when the refusal closes the connection before
	 * the request is written (seen failing under make check at 1.116.0). */
	cl := serveFake(t, &fakeOps{}, func(int32, uint32) error { return errors.New("no") })
	for i := 0; i < 50; i++ {
		if _, err := cl.Configure(context.Background()); !errors.Is(err, ErrNotStarted) {
			t.Fatalf("refused (%d): got %v", i, err)
		}
	}
}
