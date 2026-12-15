// Package broker is the unprivileged side of the privileged-verb channel.
package broker

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/secret"
)

// Client dials panel-brokerd over its unix socket.
//
// Connections are pooled rather than shared, because the protocol is strictly
// request/response on a connection: multiplexing would need correlation logic
// in the root process, and the root process should stay boring.
// MaxIdle is how long a connection may sit in the pool before it is dropped.
//
// Shorter than the broker's own reaping timeout, so in the ordinary course a
// connection is discarded here before the far end closes it. The retry below
// covers the remaining race; this just stops it happening routinely.
const MaxIdle = 5 * time.Minute

type pooled struct {
	conn  *net.UnixConn
	since time.Time
}

type Client struct {
	path    string
	timeout time.Duration
	maxIdle time.Duration

	mu   sync.Mutex
	idle []pooled
	max  int
	// closed: a connection handed back after Close is closed, not pooled.
	closed bool
}

func NewClient(socketPath string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &Client{path: socketPath, timeout: timeout, maxIdle: MaxIdle, max: 4}
}

// SetMaxIdle adjusts how long a pooled connection is kept. Intended for tests.
func (c *Client) SetMaxIdle(d time.Duration) {
	c.mu.Lock()
	c.maxIdle = d
	c.mu.Unlock()
}

// get returns a connection and says whether it came from the pool.
//
// That distinction matters: a pooled connection may have been closed by the
// broker's idle timeout since it was last used, and a request that lands on one
// has not really failed. A freshly dialled connection failing is a real error.
func (c *Client) get() (conn *net.UnixConn, reused bool, err error) {
	c.mu.Lock()
	for n := len(c.idle); n > 0; n = len(c.idle) {
		p := c.idle[n-1]
		c.idle = c.idle[:n-1]
		if time.Since(p.since) < c.maxIdle {
			c.mu.Unlock()
			return p.conn, true, nil
		}
		// Old enough that the far end has probably closed it already.
		p.conn.Close()
	}
	c.mu.Unlock()

	dialed, err := net.DialTimeout("unix", c.path, 5*time.Second)
	if err != nil {
		return nil, false, proto.Errorf(proto.CodeUnavail, "broker unreachable: %v", err)
	}
	return dialed.(*net.UnixConn), false, nil
}

func (c *Client) put(conn *net.UnixConn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	/* A call that was in flight when the client was closed (1.95.0):
	 * pooled, nothing would ever close it, and a broker shutting down
	 * waits for every connection to end. */
	if c.closed || len(c.idle) >= c.max {
		conn.Close()
		return
	}
	c.idle = append(c.idle, pooled{conn: conn, since: time.Now()})
}

// Call invokes a verb and decodes the result into out (which may be nil).
func (c *Client) Call(ctx context.Context, verb string, args any, actor proto.Actor, out any) error {
	id, err := secret.Token(8)
	if err != nil {
		return err
	}
	req := proto.Request{ID: id, Verb: verb, Actor: actor}
	if args != nil {
		raw, err := marshalArgs(args)
		if err != nil {
			return err
		}
		req.Args = raw
	}

	timeout := c.timeout
	if d, ok := ctx.Value(longCall{}).(time.Duration); ok && d > timeout {
		timeout = d
	}
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}

	// One retry, and only for a connection that came out of the pool. The
	// broker closes a connection that has been idle for ten minutes, so a
	// pooled one can be dead through no fault of this request.
	var resp proto.Response
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		conn, pooled, err := c.get()
		if err != nil {
			return err
		}
		conn.SetDeadline(deadline)

		if err := proto.WriteFrame(conn, req); err != nil {
			conn.Close()
			lastErr = proto.Errorf(proto.CodeUnavail, "broker write failed: %v", err)
			if pooled && closedUnder(err) {
				c.dropIdle()
				continue
			}
			return lastErr
		}
		if err := proto.ReadFrame(conn, &resp); err != nil {
			conn.Close()
			lastErr = proto.Errorf(proto.CodeUnavail, "broker read failed: %v", err)
			if errors.Is(err, os.ErrDeadlineExceeded) {
				lastErr = proto.Errorf(proto.CodeUnavail, "the broker did not answer %s within %s; "+
					"it may still be doing it", verb, timeout.Round(time.Second))
			}
			if pooled && closedUnder(err) {
				c.dropIdle()
				continue
			}
			return lastErr
		}
		conn.SetDeadline(time.Time{})
		c.put(conn)
		lastErr = nil
		break
	}
	if lastErr != nil {
		return lastErr
	}

	if resp.ID != req.ID {
		return proto.Errorf(proto.CodeInternal, "broker response id mismatch")
	}
	if !resp.OK {
		if resp.Error != nil {
			return resp.Error
		}
		return proto.Errorf(proto.CodeFailed, "broker reported failure with no detail")
	}
	if out != nil && len(resp.Result) > 0 {
		return unmarshalResult(resp.Result, out)
	}
	return nil
}

/* closedUnder is whether a failure on a pooled connection means the broker
 * had closed it -- its idle reaping, or a restart -- so the request never
 * reached it and may be sent again on a fresh one.
 *
 * Not a timeout (1.109.1). An upgrade's apply took longer than the call's
 * 30 seconds on the Pi; the read timed out on a pooled connection, and
 * the request was sent AGAIN, with the deadline already past, so the
 * write failed at once and the page said "broker write failed: i/o
 * timeout" -- over an install that was still running and went through.
 * A timeout says the broker is busy with it, not that it never got it,
 * and sending a change twice is never right. */
func closedUnder(err error) bool {
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return false
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, net.ErrClosed)
}

// longCall carries a call's own time limit; see WithTimeout.
type longCall struct{}

/* WithTimeout lets one call wait longer than the client's usual limit:
 * installing a release copies every program and may take minutes on a
 * Pi's card (1.109.1). Only longer: a shorter limit is the context's own
 * deadline. */
func WithTimeout(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, longCall{}, d)
}

// Ping is a cheap liveness check used by the health endpoint.
func (c *Client) Ping(ctx context.Context, actor proto.Actor) (map[string]any, error) {
	var out map[string]any
	if err := c.Call(ctx, "core.ping", nil, actor, &out); err != nil {
		return nil, err
	}
	return out, nil
}

/* dropIdle closes every pooled connection (1.93.0).
 *
 * Called when a pooled one turns out dead. The idle timer kills one at a
 * time; a broker restart kills all of them, and retrying on the next pooled
 * connection only found the next dead one -- the first call after a restart
 * failed with "broken pipe". Once one is dead, the rest are suspect, and a
 * fresh dial costs nothing next to a failed request. */
func (c *Client) dropIdle() {
	c.mu.Lock()
	idle := c.idle
	c.idle = nil
	c.mu.Unlock()
	for _, p := range idle {
		p.conn.Close()
	}
}

// Close drops pooled connections.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	var err error
	for _, p := range c.idle {
		if e := p.conn.Close(); e != nil {
			err = e
		}
	}
	c.idle = nil
	return err
}

// IsUnavailable reports whether an error means the broker could not be reached,
// as opposed to refusing the request.
func IsUnavailable(err error) bool {
	var pe *proto.Error
	return errors.As(err, &pe) && pe.Code == proto.CodeUnavail
}
