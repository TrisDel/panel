package inherit

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// The child half of the inheritance test. Descriptor passing is precisely the
// kind of thing that looks correct and is not, so this exercises a real fork
// and exec rather than simulating one in process.
func TestMain(m *testing.M) {
	if os.Getenv("PANEL_INHERIT_CHILD") == "1" {
		os.Exit(childMain())
	}
	os.Exit(m.Run())
}

func childMain() int {
	want := os.Getenv("PANEL_INHERIT_WANT")
	ln, err := Listener(want)
	if err != nil {
		fmt.Fprintln(os.Stderr, "child:", err)
		return 1
	}
	defer ln.Close()

	c, err := ln.Accept()
	if err != nil {
		fmt.Fprintln(os.Stderr, "child accept:", err)
		return 1
	}
	defer c.Close()
	fmt.Fprintf(c, "served %s by pid %d\n", want, os.Getpid())
	return 0
}

func TestChildAcceptsOnAnInheritedListener(t *testing.T) {
	dir := t.TempDir()
	sock := dir + "/inherited.sock"

	// The parent creates the socket. In production this is the master, running
	// as root, which is why the child never needs to be able to write here.
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ul := ln.(*net.UnixListener)
	// Go unlinks the path when a unix listener is closed. The master must turn
	// that off, or shutting down its own copy would delete the socket out from
	// under a child that is still serving on it.
	ul.SetUnlinkOnClose(false)
	defer ln.Close()

	file, err := ul.File()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	cmd := exec.Command(os.Args[0], "-test.run=TestChildAcceptsOnAnInheritedListener")
	cmd.Env = append(os.Environ(),
		"PANEL_INHERIT_CHILD=1",
		"PANEL_INHERIT_WANT=modsock",
		Env([]string{"modsock"}),
	)
	cmd.ExtraFiles = []*os.File{file}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()

	// The parent keeps its copy open, as the master does, so the same listener
	// can be handed to a replacement child after a crash. It never calls
	// Accept, so every connection goes to the child.

	var conn net.Conn
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if conn, err = net.Dial("unix", sock); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if conn == nil {
		t.Fatalf("could not reach the child through the inherited socket: %v", err)
	}
	defer conn.Close()

	body, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.TrimSpace(string(body))
	if !strings.HasPrefix(got, "served modsock by pid ") {
		t.Fatalf("unexpected reply %q", got)
	}
	if strings.HasSuffix(got, fmt.Sprint(os.Getpid())) {
		t.Error("the reply came from this process; the child never ran")
	}
}

func TestNamesOrderMapsToDescriptors(t *testing.T) {
	t.Setenv(EnvNames, "api-tcp, broker ,mod-sys")
	got := Names()
	want := []string{"api-tcp", "broker", "mod-sys"}
	if len(got) != 3 {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("position %d: got %q, want %q", i, got[i], want[i])
		}
	}
	if !Has("broker") || Has("absent") {
		t.Error("Has disagrees with Names")
	}
	if !Supervised() {
		t.Error("a process with the variable set is supervised")
	}
}

func TestUnsupervisedProcessReportsSo(t *testing.T) {
	t.Setenv(EnvNames, "")
	if Supervised() || len(Names()) != 0 {
		t.Error("a process started by hand must not think it was supervised")
	}
	if _, err := Listener("anything"); err == nil {
		t.Error("asking for a descriptor that was never passed should fail")
	}
}

func TestNonListeningDescriptorIsRejected(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "plain")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := ListenerAt(int(f.Fd()), "bogus"); err == nil {
		t.Error("a regular file must not be adopted as a listener")
	}
}
