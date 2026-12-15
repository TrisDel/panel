package server

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
)

/* Who is calling, from the master (1.103.0; decision 53): the daemon it
 * started as that pid, whatever binary is running there; refused if the
 * master did not start it, or if it runs as another uid than registered;
 * and the binary read only when the master cannot be asked. */
func TestTheMasterSaysWhoIsCalling(t *testing.T) {
	uid := uint32(os.Getuid())
	reg := NewRegistry()
	reg.Add(&Verb{Name: "net.thing", Module: "net", Run: okRun})
	reg.Add(&Verb{Name: "fw.thing", Module: "fw", Run: okRun})
	var answerV atomic.Value
	setAnswer := func(f func(int32) (string, error)) { answerV.Store(f) }
	setAnswer(func(int32) (string, error) { return "mod-net", nil })
	answer := func(pid int32) (string, error) { return answerV.Load().(func(int32) (string, error))(pid) }
	start := func(callers []Caller) string {
		a, _ := newTestAuditor(t)
		sock := filepath.Join(t.TempDir(), "b.sock")
		srv, err := New(Config{SocketPath: sock, Registry: reg, Auditor: a, Callers: callers,
			Logger: log.New(io.Discard, "", 0),
			WhoIs: func(pid int32) (string, error) {
				if pid != int32(os.Getpid()) {
					return "", nil
				}
				return answer(pid)
			}})
		if err != nil {
			t.Fatal(err)
		}
		if err := srv.Listen(); err != nil {
			t.Fatal(err)
		}
		go srv.Serve()
		t.Cleanup(func() { srv.Close() })
		return sock
	}
	call := func(sock, verb string) error {
		c := broker.NewClient(sock, 2*time.Second)
		defer c.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		return c.Call(ctx, verb, nil, proto.Actor{User: "t"}, nil)
	}
	both := []Caller{{UID: uid, Module: "net"}, {UID: uid, Module: "fw"}}
	sock := start(both)
	if err := call(sock, "net.thing"); err != nil {
		t.Errorf("the net module's own verb: %v", err)
	}
	// One uid, two modules: the master's word narrows it to the one.
	if err := call(sock, "fw.thing"); err == nil {
		t.Error("the net module reached a firewall verb")
	}
	// Not a daemon the master started.
	setAnswer(func(int32) (string, error) { return "", nil })
	if err := call(sock, "net.thing"); err == nil {
		t.Error("a process the master did not start was served")
	}
	// The master's word and the kernel's must agree on the uid.
	setAnswer(func(int32) (string, error) { return "mod-net", nil })
	other := start([]Caller{{UID: uid + 1, Module: "net"}})
	if err := call(other, "net.thing"); err == nil {
		t.Error("served as a module registered for another uid")
	}
	// The master not answering: refused, not guessed at (a confined
	// broker could not read the binary, and would hand out everything).
	setAnswer(func(int32) (string, error) { return "", errors.New("no master") })
	if err := call(sock, "net.thing"); err == nil {
		t.Error("served with no master to ask")
	}
}
