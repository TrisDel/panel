package supervise

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"sync"
	"syscall"
	"time"
)

// Group supervises a set of children and the listeners they share.
type Group struct {
	logger   *log.Logger
	children []*Child
	running  bool
	mu       sync.Mutex

	/* What Start and Stop need once Run has begun (1.92.0): the group's
	 * context, so a child started later is shut down with the rest; the
	 * wait group Run waits on at shutdown; and, per child, how to stop it
	 * and how to know it has stopped. */
	ctx   context.Context
	wg    sync.WaitGroup
	stops map[*Child]childControl
	// stopping is set, under mu, before Run waits on wg -- so a Start that
	// loses the race is refused rather than calling wg.Add during Wait.
	stopping bool
}

type childControl struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func NewGroup(logger *log.Logger) *Group {
	if logger == nil {
		logger = log.Default()
	}
	return &Group{logger: logger}
}

func (g *Group) Add(c *Child) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.children = append(g.children, c)
}

func (g *Group) Children() []*Child {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]*Child, len(g.children))
	copy(out, g.children)
	return out
}

func (g *Group) Status() []Status {
	out := []Status{}
	for _, c := range g.Children() {
		out = append(out, c.Status())
	}
	return out
}

// Open binds every listener. It is separate from Run so that a failure to bind
// is reported before anything has been started, rather than leaving half the
// panel up.
func (g *Group) Open() error {
	for _, c := range g.Children() {
		for _, l := range c.Listeners {
			if err := l.Open(); err != nil {
				g.CloseListeners()
				return err
			}
			g.logger.Printf("listening on %s %s for %s", l.Net, l.Addr, c.Name)
		}
	}
	return nil
}

func (g *Group) CloseListeners() {
	for _, c := range g.Children() {
		for _, l := range c.Listeners {
			l.Close()
		}
	}
}

// Run starts every child and keeps them running until ctx is cancelled, then
// shuts them down and waits.
//
// Children are started in the order they were added, which is how the broker
// comes up before anything that talks to it.
func (g *Group) Run(ctx context.Context, shutdownGrace time.Duration) error {
	g.mu.Lock()
	if g.running {
		g.mu.Unlock()
		return errAlreadyRunning
	}
	g.running = true
	g.mu.Unlock()

	g.mu.Lock()
	g.ctx = ctx
	g.mu.Unlock()
	for _, c := range g.Children() {
		/* Stopped while this loop was pausing between children: it is no
		 * longer the group's, and launching it would leave a daemon
		 * nothing tracks. */
		if !g.holds(c) {
			continue
		}
		g.launch(ctx, c)
		// A short pause so the broker is listening before the tiers that call
		// it start up. They retry regardless, but the log reads better and a
		// first request does not have to fail.
		time.Sleep(50 * time.Millisecond)
	}

	<-ctx.Done()
	g.mu.Lock()
	g.stopping = true
	g.mu.Unlock()
	g.logger.Printf("shutting down")

	for _, c := range g.Children() {
		c.signal(syscall.SIGTERM)
	}

	done := make(chan struct{})
	go func() { g.wg.Wait(); close(done) }()

	select {
	case <-done:
	case <-time.After(shutdownGrace):
		g.logger.Printf("grace period elapsed; killing what is left")
		for _, c := range g.Children() {
			c.signal(os.Kill)
		}
		<-done
	}

	g.CloseListeners()
	return nil
}

// launch starts supervising one child under its own cancellable context.
func (g *Group) launch(ctx context.Context, c *Child) {
	g.wg.Add(1)
	g.launchCounted(ctx, c)
}

// launchCounted is launch for a caller that has already done wg.Add.
func (g *Group) launchCounted(ctx context.Context, c *Child) {
	cctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	g.mu.Lock()
	if g.stops == nil {
		g.stops = map[*Child]childControl{}
	}
	g.stops[c] = childControl{cancel: cancel, done: done}
	g.mu.Unlock()

	go func() {
		defer close(done)
		c.supervise(cctx, g.logger, &g.wg)
	}()
}

/* Start adds a child to a group that is already running: binds its
 * listeners and starts supervising it, exactly as if it had been there
 * from the beginning (1.92.0).
 *
 * For a module enabled at runtime. Refused before Run has begun -- use Add
 * then -- and after shutdown has begun, when a new child would be started
 * only to be killed.
 */
func (g *Group) Start(c *Child) error {
	g.mu.Lock()
	ctx := g.ctx
	for _, have := range g.children {
		if have.Name == c.Name {
			g.mu.Unlock()
			return fmt.Errorf("supervise: %s is already running", c.Name)
		}
	}
	g.mu.Unlock()
	if ctx == nil {
		return ErrNotRunning
	}
	if ctx.Err() != nil {
		return errShuttingDown
	}
	for _, l := range c.Listeners {
		if err := l.Open(); err != nil {
			for _, o := range c.Listeners {
				o.Close()
			}
			return err
		}
		g.logger.Printf("listening on %s %s for %s", l.Net, l.Addr, c.Name)
	}
	g.mu.Lock()
	if g.stopping {
		g.mu.Unlock()
		for _, l := range c.Listeners {
			l.Close()
		}
		return errShuttingDown
	}
	g.children = append(g.children, c)
	g.wg.Add(1)
	g.mu.Unlock()
	g.launchCounted(ctx, c)
	return nil
}

/* Stop stops one child and leaves the rest running (1.92.0).
 *
 * SIGTERM, then the grace period, then SIGKILL -- the same sequence a
 * shutdown gives every child. Its listeners are closed and, unlike at
 * shutdown, a unix socket's path is removed: nothing is about to rebind it,
 * and a socket file with nobody behind it reads as a daemon that is
 * running and not answering. (At shutdown the path is kept on purpose; see
 * TestChildServesOnAListenerItNeverCreated.)
 */
func (g *Group) Stop(name string, grace time.Duration) error {
	g.mu.Lock()
	var c *Child
	idx := -1
	for i, have := range g.children {
		if have.Name == name {
			c, idx = have, i
			break
		}
	}
	if c == nil {
		g.mu.Unlock()
		return fmt.Errorf("supervise: no child named %s", name)
	}
	ctl, launched := g.stops[c]
	g.mu.Unlock()

	if launched {
		// Cancelled first, so the supervisor does not restart what is
		// about to be signalled.
		ctl.cancel()
		c.signal(syscall.SIGTERM)
		select {
		case <-ctl.done:
		case <-time.After(grace):
			g.logger.Printf("%s did not stop within %s; killing it", name, grace)
			c.signal(os.Kill)
			<-ctl.done
		}
	}
	for _, l := range c.Listeners {
		l.Close()
		if l.Net == "unix" {
			os.Remove(l.Addr)
		}
	}
	g.mu.Lock()
	// Removed by identity: the index may have moved while it stopped.
	for i, have := range g.children {
		if have == c {
			idx = i
			break
		}
	}
	if idx >= 0 && idx < len(g.children) && g.children[idx] == c {
		g.children = append(g.children[:idx], g.children[idx+1:]...)
	}
	delete(g.stops, c)
	g.mu.Unlock()
	g.logger.Printf("stopped %s", name)
	return nil
}

// holds reports whether this exact child is still in the group.
func (g *Group) holds(c *Child) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, have := range g.children {
		if have == c {
			return true
		}
	}
	return false
}

// Has reports whether a child of that name is being supervised.
func (g *Group) Has(name string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, c := range g.children {
		if c.Name == name {
			return true
		}
	}
	return false
}

var (
	ErrNotRunning   = errors.New("supervise: the group is not running yet")
	errShuttingDown = errors.New("supervise: the group is shutting down")
)
