package supervise

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"panel/internal/inherit"
)

// The test binary doubles as the supervised child, so descriptor passing and
// privilege dropping are exercised through a real fork and exec.
func TestMain(m *testing.M) {
	switch os.Getenv("PANEL_SUPERVISE_CHILD") {
	case "serve":
		os.Exit(childServe())
	case "crash":
		os.Exit(3)
	case "pair":
		c, err := inherit.Conn("line")
		if err != nil {
			fmt.Fprintln(os.Stderr, "child:", err)
			os.Exit(1)
		}
		fmt.Fprintf(c, "pid=%d\n", os.Getpid())
		c.Close()
		os.Exit(0)
	case "capmaster":
		os.Exit(capMaster())
	case "linger":
		time.Sleep(time.Minute)
		os.Exit(0)
	case "ondemand":
		// One connection answered, then gone, as the installer when idle.
		ln, err := inherit.Listener("sock")
		if err != nil {
			os.Exit(1)
		}
		c, err := ln.Accept()
		if err != nil {
			os.Exit(1)
		}
		fmt.Fprintf(c, "pid=%d\n", os.Getpid())
		c.Close()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// childServe answers one connection with its own uid, then keeps running.
func childServe() int {
	ln, err := inherit.Listener("sock")
	if err != nil {
		fmt.Fprintln(os.Stderr, "child:", err)
		return 1
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			return 1
		}
		fmt.Fprintf(c, "uid=%d gid=%d pid=%d\n", os.Getuid(), os.Getgid(), os.Getpid())
		c.Close()
	}
}

func quietLogger() *log.Logger { return log.New(io.Discard, "", 0) }

// execCopy puts a copy of the test binary somewhere an unprivileged account
// can reach. go test builds into a directory only the owner can traverse, so
// a child that drops privilege cannot exec the original.
func execCopy(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "panel-sup-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Skipf("cannot read the test binary: %v", err)
	}
	dst := filepath.Join(dir, "child")
	if err := os.WriteFile(dst, src, 0o755); err != nil {
		t.Fatal(err)
	}
	return dst
}

func childCmd(mode string) (string, []string, []string) {
	return os.Args[0],
		[]string{"-test.run=TestNothingMatchesThis"},
		[]string{"PANEL_SUPERVISE_CHILD=" + mode}
}

// runGroup starts a group and guarantees it is shut down and reaped before the
// test returns. A child left running holds the test binary's stdout open, and
// go test waits for that even after the tests have passed.
func runGroup(t *testing.T, g *Group) func() {
	t.Helper()
	for _, c := range g.Children() {
		c.Stdout, c.Stderr = io.Discard, io.Discard
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { g.Run(ctx, 2*time.Second); close(done) }()

	var once bool
	stop := func() {
		if once {
			return
		}
		once = true
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("the group did not shut down")
		}
	}
	t.Cleanup(stop)
	return stop
}

func dialUntil(t *testing.T, path string, d time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		c, err := net.Dial("unix", path)
		if err != nil {
			time.Sleep(25 * time.Millisecond)
			continue
		}
		// Connecting succeeds against the kernel's backlog even when nothing
		// is accepting, so a read without a deadline waits for ever.
		c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		body, _ := io.ReadAll(c)
		c.Close()
		if s := strings.TrimSpace(string(body)); s != "" {
			return s
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("nothing answered on %s within %s", path, d)
	return ""
}

func TestChildServesOnAListenerItNeverCreated(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "child.sock")

	path, args, env := childCmd("serve")
	g := NewGroup(quietLogger())
	g.Add(&Child{
		Name: "server", Path: path, Args: args, Env: env,
		Listeners: []*Listener{{Name: "sock", Net: "unix", Addr: sock, Mode: 0o660}},
	})

	if err := g.Open(); err != nil {
		t.Fatal(err)
	}
	// The socket exists before any child has run, which is the whole point:
	// the child needs no write access to this directory.
	if _, err := os.Stat(sock); err != nil {
		t.Fatalf("the master should have created the socket: %v", err)
	}
	info, _ := os.Stat(sock)
	if perm := info.Mode().Perm(); perm != 0o660 {
		t.Errorf("socket mode is %o, want 660", perm)
	}

	stop := runGroup(t, g)

	reply := dialUntil(t, sock, 5*time.Second)
	if !strings.HasPrefix(reply, "uid=") {
		t.Fatalf("unexpected reply %q", reply)
	}

	stop()
	/* The socket path is deliberately left behind.
	 *
	 * This used to assert the opposite, and the opposite was the bug: "rcctl
	 * restart" starts the new master before the old has finished exiting, so
	 * removing the path on close meant a dying process unlinked the socket its
	 * replacement had just bound. Every process stayed up and listening with
	 * every path missing, which the panel reported as "broker unreachable: no
	 * such file or directory" about a broker that was running.
	 *
	 * Open() removes a stale socket before binding, so a leftover costs
	 * nothing -- see TestAStaleSocketDoesNotBlockTheNextStart.
	 */
	if _, err := os.Stat(sock); err != nil {
		t.Errorf("the socket path should survive the master closing it: %v", err)
	}
}

func TestChildRunsAsAnotherAccount(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("dropping privilege needs root")
	}
	target, err := user.Lookup("nobody")
	if err != nil {
		t.Skip("no nobody account here")
	}
	wantUID, _ := strconv.Atoi(target.Uid)

	dir := t.TempDir()
	os.Chmod(dir, 0o755)
	sock := filepath.Join(dir, "child.sock")

	_, args, env := childCmd("serve")
	path := execCopy(t)
	g := NewGroup(quietLogger())
	g.Add(&Child{
		Name: "server", Path: path, Args: args, Env: env, User: "nobody",
		Listeners: []*Listener{{Name: "sock", Net: "unix", Addr: sock, Owner: "nobody", Mode: 0o660}},
	})
	if err := g.Open(); err != nil {
		t.Fatal(err)
	}

	runGroup(t, g)

	reply := dialUntil(t, sock, 5*time.Second)
	if !strings.Contains(reply, fmt.Sprintf("uid=%d", wantUID)) {
		t.Fatalf("child did not drop to nobody: %q", reply)
	}
}

func TestCrashingChildIsRestarted(t *testing.T) {
	path, args, env := childCmd("crash")
	c := &Child{Name: "crasher", Path: path, Args: args, Env: env}

	g := NewGroup(quietLogger())
	g.Add(c)

	runGroup(t, g)

	// MinBackoff is a second, so two and a half seconds should see at least
	// one restart without making the test slow.
	time.Sleep(2500 * time.Millisecond)
	if got := c.Status().Restarts; got < 1 {
		t.Fatalf("a child that exits immediately should be restarted; restarts=%d", got)
	}
}

func TestBackoffGrowsAndIsCapped(t *testing.T) {
	d := MinBackoff
	for i := 0; i < 20; i++ {
		d = nextBackoff(d)
	}
	if d != MaxBackoff {
		t.Errorf("backoff settled at %s, want the cap %s", d, MaxBackoff)
	}
	if nextBackoff(MinBackoff) <= MinBackoff {
		t.Error("backoff should grow")
	}
}

func TestShutdownStopsALingeringChild(t *testing.T) {
	path, args, env := childCmd("linger")
	c := &Child{Name: "linger", Path: path, Args: args, Env: env}
	g := NewGroup(quietLogger())
	g.Add(c)

	stop := runGroup(t, g)

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !c.Status().Running {
		time.Sleep(25 * time.Millisecond)
	}
	if !c.Status().Running {
		t.Fatal("the child never started")
	}
	stop()
	if c.Status().Running {
		t.Error("a child that ignores the context must still be stopped")
	}
}

func TestOpenReportsABadAccountBeforeStartingAnything(t *testing.T) {
	dir := t.TempDir()
	g := NewGroup(quietLogger())
	g.Add(&Child{
		Name: "server", Path: "/nonexistent",
		Listeners: []*Listener{{
			Name: "sock", Net: "unix",
			Addr: filepath.Join(dir, "s.sock"), Owner: "no-such-account-here",
		}},
	})
	if err := g.Open(); err == nil {
		t.Fatal("an unresolvable socket owner must fail at bind time, not at first use")
	}
	if _, err := os.Stat(filepath.Join(dir, "s.sock")); !os.IsNotExist(err) {
		t.Error("a failed Open should leave nothing behind")
	}
}

/* A child given a pair (1.103.0, the broker's line to the master) has one
 * end, and the master the other -- a new pair at every start. */
func TestAChildIsGivenALineOfItsOwnAtEachStart(t *testing.T) {
	path, args, env := childCmd("pair")
	got := make(chan string, 4)
	g := NewGroup(quietLogger())
	g.Add(&Child{Name: "paired", Path: path, Args: args, Env: env,
		Pairs: []*Pair{{Name: "line", Serve: func(c *net.UnixConn) {
			defer c.Close()
			b, _ := io.ReadAll(c)
			got <- strings.TrimSpace(string(b))
		}}}})
	if err := g.Open(); err != nil {
		t.Fatal(err)
	}
	runGroup(t, g)
	seen := map[string]bool{}
	deadline := time.After(10 * time.Second)
	for len(seen) < 2 {
		select {
		case m := <-got:
			if !strings.HasPrefix(m, "pid=") {
				t.Fatalf("%q", m)
			}
			seen[m] = true
		case <-deadline:
			t.Fatalf("heard %v", seen)
		}
	}
}

/* A child started on demand (1.104.0: the installer) is not running until
 * somebody connects, and its leaving when done is not a crash: the next
 * connection starts it again. */
func TestAChildOnDemandStartsForAConnectionAndNotBefore(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "od.sock")
	path, args, env := childCmd("ondemand")
	g := NewGroup(quietLogger())
	c := &Child{Name: "ondemand", Path: path, Args: args, Env: env, OnDemand: true,
		Listeners: []*Listener{{Name: "sock", Net: "unix", Addr: sock, Mode: 0o600}}}
	g.Add(c)
	if err := g.Open(); err != nil {
		t.Fatal(err)
	}
	runGroup(t, g)

	time.Sleep(500 * time.Millisecond)
	c.mu.Lock()
	early := c.starts
	c.mu.Unlock()
	if st := c.Status(); st.Running || early != 0 {
		t.Fatalf("started with nobody asking: %+v", st)
	}
	ask := func() string {
		conn, err := net.DialTimeout("unix", sock, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(10 * time.Second))
		b, _ := io.ReadAll(conn)
		return strings.TrimSpace(string(b))
	}
	first := ask()
	second := ask()
	if !strings.HasPrefix(first, "pid=") || !strings.HasPrefix(second, "pid=") || first == second {
		t.Fatalf("answers %q and %q: not one start per connection", first, second)
	}
	// Gone again, and not brought back by the supervisor on its own.
	time.Sleep(700 * time.Millisecond)
	c.mu.Lock()
	starts := c.starts
	c.mu.Unlock()
	if starts != 2 {
		t.Errorf("started %d times for two connections", starts)
	}
	// Two starts for two jobs are not restarts.
	if r := c.Status().Restarts; r != 0 {
		t.Errorf("reported %d restarts", r)
	}
}

/* A child changed to its own account holds the capability it is handed,
 * and only that one, and so does what it runs (1.147.0, decision 226: the
 * net module's account runs nft with CAP_NET_ADMIN).
 *
 * From a parent holding what the master holds once it has dropped the
 * rest -- six capabilities, none of them inheritable -- since that is
 * where the master starts its children from: setpriv's bounding set gives
 * this test's own process exactly that. As root only, and as "nobody",
 * which every system has, so the test makes no account. */
func TestAChildRunsAsItsAccountWithTheCapabilityHandedToIt(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("not root")
	}
	if _, err := user.Lookup("nobody"); err != nil {
		t.Skip("no nobody account")
	}
	setpriv, err := exec.LookPath("setpriv")
	if err != nil {
		t.Skip("no setpriv")
	}
	cmd := exec.Command(setpriv, "--inh-caps=-all",
		"--bounding-set=-all,+chown,+setuid,+setgid,+net_admin,+kill,+dac_read_search",
		os.Args[0], "-test.run=TestNothingMatchesThis")
	cmd.Env = append(os.Environ(), "PANEL_SUPERVISE_CHILD=capmaster")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	u, _ := user.Lookup("nobody")
	want := "master CapInh:\t0000000000000000\n" +
		u.Uid + "\nCapEff:\t0000000000001000\nCapAmb:\t0000000000001000\nCapEff:\t0000000000001000\n"
	if string(out) != want {
		t.Errorf("said\n%s\nwant\n%s", out, want)
	}
}

// capMaster starts a child as nobody with CAP_NET_ADMIN, and says what it had.
func capMaster() int {
	if b, err := os.ReadFile("/proc/self/status"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(l, "CapInh:") {
				fmt.Println("master " + l)
			}
		}
	}
	got := make(chan string, 1)
	g := NewGroup(log.New(io.Discard, "", 0))
	g.Add(&Child{Name: "capped", Path: "/bin/sh", User: "nobody", Ambient: []uintptr{12},
		Stdout: io.Discard, Stderr: os.Stderr,
		// The shell's own capabilities, then those of a program it runs.
		Args: []string{"-c", `{ id -u; grep -E '^Cap(Eff|Amb)' /proc/self/status; sh -c "grep ^CapEff /proc/self/status"; } >&3; exec 3>&-; exec sleep 30`},
		Pairs: []*Pair{{Name: "line", Serve: func(c *net.UnixConn) {
			defer c.Close()
			b, _ := io.ReadAll(c)
			got <- string(b)
		}}}})
	if err := g.Open(); err != nil {
		fmt.Println(err)
		return 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { g.Run(ctx, time.Second); close(done) }()
	select {
	case out := <-got:
		fmt.Print(out)
	case <-time.After(10 * time.Second):
		fmt.Println("the child said nothing")
	}
	cancel()
	<-done
	return 0
}
