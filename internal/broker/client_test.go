package broker

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/broker/proto"
)

// fakeBroker answers one request per connection and then, optionally, closes
// it -- which is what the real broker does to a connection left idle.
func fakeBroker(t *testing.T, closeAfterEach bool) (*Client, *int) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "broker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	served := 0

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				for {
					var req proto.Request
					if err := proto.ReadFrame(c, &req); err != nil {
						return
					}
					served++
					proto.WriteFrame(c, proto.Response{
						ID: req.ID, OK: true, Result: []byte(`{"answered":true}`),
					})
					if closeAfterEach {
						return
					}
				}
			}(c)
		}
	}()
	t.Cleanup(func() { ln.Close(); os.Remove(sock) })

	return NewClient(sock, 5*time.Second), &served
}

func TestCallSucceeds(t *testing.T) {
	c, _ := fakeBroker(t, false)
	defer c.Close()

	var out map[string]bool
	if err := c.Call(context.Background(), "core.ping", nil, proto.Actor{}, &out); err != nil {
		t.Fatal(err)
	}
	if !out["answered"] {
		t.Errorf("got %v", out)
	}
}

// The broker closes a connection that has been idle for ten minutes. The next
// call to land on that pooled connection has not really failed, and reporting
// EOF to the person pressing the button is wrong.
func TestStalePooledConnectionIsRetried(t *testing.T) {
	c, served := fakeBroker(t, true)
	defer c.Close()

	ctx := context.Background()
	var out map[string]bool

	// First call: dials, succeeds, returns the connection to the pool. The
	// far end has already closed it.
	if err := c.Call(ctx, "core.ping", nil, proto.Actor{}, &out); err != nil {
		t.Fatal(err)
	}
	// Second call: picks up the dead connection, and must recover rather than
	// surfacing the failure.
	out = nil
	if err := c.Call(ctx, "core.ping", nil, proto.Actor{}, &out); err != nil {
		t.Fatalf("a stale pooled connection should be retried, got: %v", err)
	}
	if !out["answered"] {
		t.Errorf("the retry returned nothing useful: %v", out)
	}
	if *served < 2 {
		t.Errorf("the broker served %d requests, expected at least 2", *served)
	}
}

// A broker that is genuinely absent must be reported, not retried forever.
func TestUnreachableBrokerIsReported(t *testing.T) {
	c := NewClient(filepath.Join(t.TempDir(), "absent.sock"), time.Second)
	defer c.Close()

	err := c.Call(context.Background(), "core.ping", nil, proto.Actor{}, nil)
	if err == nil {
		t.Fatal("expected a failure")
	}
	if !IsUnavailable(err) {
		t.Errorf("should be reported as unavailable, got %v", err)
	}
}

// A connection the pool has held longer than the broker's own idle timeout is
// almost certainly dead. Dropping it first means the retry is a fallback for
// the race rather than the routine path.
func TestPoolDropsConnectionsItHasHeldTooLong(t *testing.T) {
	c, served := fakeBroker(t, false)
	defer c.Close()
	c.SetMaxIdle(50 * time.Millisecond)

	ctx := context.Background()
	if err := c.Call(ctx, "core.ping", nil, proto.Actor{}, nil); err != nil {
		t.Fatal(err)
	}
	before := *served

	time.Sleep(120 * time.Millisecond)

	if err := c.Call(ctx, "core.ping", nil, proto.Actor{}, nil); err != nil {
		t.Fatalf("a fresh connection should have been dialled: %v", err)
	}
	if *served <= before {
		t.Error("the second call never reached the broker")
	}
}

func TestFreshConnectionsAreReused(t *testing.T) {
	c, _ := fakeBroker(t, false)
	defer c.Close()

	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if err := c.Call(ctx, "core.ping", nil, proto.Actor{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	// All three should have gone down one connection; the pool holding more
	// than that would mean it is not being returned.
	c.mu.Lock()
	n := len(c.idle)
	c.mu.Unlock()
	if n != 1 {
		t.Errorf("pool holds %d connections after three sequential calls, want 1", n)
	}
}

/* A call in flight when the client is closed does not leave its
 * connection open (1.95.0). It used to go back into the pool after Close
 * had emptied it, and nothing ever closed it again: a broker shutting down
 * waits for every connection to end, and waited for ever -- how an api
 * test hung make check for seven minutes. */
func TestACallFinishingAfterCloseDoesNotKeepItsConnection(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "broker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ended := make(chan struct{})
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		var req proto.Request
		proto.ReadFrame(c, &req)
		time.Sleep(200 * time.Millisecond) // the client closes meanwhile
		proto.WriteFrame(c, proto.Response{ID: req.ID, OK: true, Result: []byte(`{}`)})
		// The far end of a connection the client let go reads EOF.
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		var next proto.Request
		if err := proto.ReadFrame(c, &next); err != nil && !isTimeout(err) {
			close(ended)
		}
		c.Close()
	}()
	client := NewClient(sock, 5*time.Second)
	done := make(chan error, 1)
	go func() { done <- client.Call(context.Background(), "x", nil, proto.Actor{}, nil) }()
	time.Sleep(50 * time.Millisecond)
	client.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("the connection was kept open after the client was closed")
	}
}

func isTimeout(err error) bool {
	ne, ok := err.(net.Error)
	return ok && ne.Timeout()
}

/* A call the broker is slow to answer is not sent again (1.109.1): on the
 * Pi an upgrade's apply outlived the call's limit on a pooled connection,
 * and the retry sent it a second time. And a call given a longer limit
 * waits for it. */
func TestASlowCallIsNotSentTwiceAndALongOneWaits(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "broker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var mu sync.Mutex
	slow := 0
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				for {
					var req proto.Request
					if err := proto.ReadFrame(c, &req); err != nil {
						return
					}
					if req.Verb == "core.upgrade.apply" {
						mu.Lock()
						slow++
						mu.Unlock()
						time.Sleep(600 * time.Millisecond)
					}
					proto.WriteFrame(c, proto.Response{ID: req.ID, OK: true, Result: []byte(`{}`)})
				}
			}(c)
		}
	}()
	c := NewClient(sock, 200*time.Millisecond)
	defer c.Close()
	ctx := context.Background()
	if err := c.Call(ctx, "core.ping", nil, proto.Actor{}, nil); err != nil {
		t.Fatal(err)
	}
	// On the pooled connection, and too slow.
	err = c.Call(ctx, "core.upgrade.apply", nil, proto.Actor{}, nil)
	if err == nil || !strings.Contains(err.Error(), "did not answer core.upgrade.apply") {
		t.Errorf("a slow call: %v", err)
	}
	time.Sleep(700 * time.Millisecond)
	mu.Lock()
	if slow != 1 {
		t.Errorf("the slow call was sent %d times", slow)
	}
	mu.Unlock()
	if err := c.Call(WithTimeout(ctx, 3*time.Second), "core.upgrade.apply", nil, proto.Actor{}, nil); err != nil {
		t.Errorf("a call given longer: %v", err)
	}
}
