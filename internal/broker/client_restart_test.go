package broker_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
)

/* A broker that restarts leaves every pooled connection dead (1.93.0).
 *
 * The client retried once on a pooled connection that failed -- enough for
 * the one the broker's idle timer reaped, not for a restart, which kills all
 * of them at once. With two in the pool the retry landed on the second dead
 * one and the call failed: smoke's first call after a broker restart
 * answered 503 "broken pipe". On a machine, the first thing somebody did
 * after the broker came back would have failed the same way. */

// fakeBroker answers every request with ok, and dies like a process does:
// every connection it holds closes with it.
type fakeBroker struct {
	ln    *net.UnixListener
	mu    sync.Mutex
	conns []net.Conn
}

func startFake(t *testing.T, sock string) *fakeBroker {
	os.Remove(sock)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeBroker{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.conns = append(f.conns, c)
			f.mu.Unlock()
			go func() {
				for {
					var req proto.Request
					if proto.ReadFrame(c, &req) != nil {
						return
					}
					time.Sleep(50 * time.Millisecond)
					proto.WriteFrame(c, proto.Response{ID: req.ID, OK: true, Result: []byte(`{"ok":true}`)})
				}
			}()
		}
	}()
	return f
}

func (f *fakeBroker) die() {
	f.ln.Close()
	f.mu.Lock()
	for _, c := range f.conns {
		c.Close()
	}
	f.mu.Unlock()
}

func TestTheFirstCallAfterABrokerRestartSucceeds(t *testing.T) {
	dir, _ := os.MkdirTemp("", "brk")
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "b.sock")
	f := startFake(t, sock)
	c := broker.NewClient(sock, 5*time.Second)
	defer c.Close()

	// Three at once, so three connections go back into the pool.
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := c.Call(context.Background(), "core.ping", nil, proto.Actor{}, nil); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()

	f.die()
	time.Sleep(50 * time.Millisecond)
	f2 := startFake(t, sock)
	defer f2.die()

	if err := c.Call(context.Background(), "core.ping", nil, proto.Actor{}, nil); err != nil {
		t.Fatalf("the first call after the broker restarted failed: %v", err)
	}
}
