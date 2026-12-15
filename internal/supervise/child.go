package supervise

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"sync"
	"syscall"
	"time"

	"panel/internal/inherit"
)

// Backoff bounds how fast a crashing child is restarted.
const (
	MinBackoff = time.Second
	MaxBackoff = 30 * time.Second
	// StableFor is how long a child must survive before its restart delay is
	// forgotten. Without it, a process that crashes once an hour would
	// eventually be treated as if it were crash-looping.
	StableFor = time.Minute
)

// Child is one supervised process.
type Child struct {
	Name string
	Path string
	Args []string
	// User is the account to run as. Empty means the master's own account,
	// which is root.
	User string
	/* Ambient are capabilities handed across to User (1.147.0, decision
	 * 226): a module's own account holds them from its first instruction,
	 * and so do the programs it runs -- the net module's nft. The master
	 * must hold each itself. Only when changing to User: a master that is
	 * not root runs its children as itself and has nothing to hand on. */
	Ambient []uintptr
	// Listeners are handed over as descriptors 3 upward, in this order.
	Listeners []*Listener
	/* Pairs are connected sockets made afresh at each start, after the
	 * listeners: the child gets one end, and Serve the other (1.103.0:
	 * the broker's line to the master). */
	Pairs []*Pair
	/* OnDemand starts the child only when somebody connects to its first
	 * listener, and lets it exit when it has nothing to do: a clean exit
	 * is not a crash, and the next connection starts it again (1.104.0:
	 * the installer, which the master starts only for a job). */
	OnDemand bool
	Env      []string
	// Stdout and Stderr default to the master's own, so a child's output
	// reaches whatever the master's output reaches -- syslog, under rc.d.
	Stdout io.Writer
	Stderr io.Writer

	mu      sync.Mutex
	cmd     *exec.Cmd
	running bool
	starts  int
	// finished counts an on-demand child's clean exits, which are not
	// restarts.
	finished int
	lastRun  time.Time
}

// Status is a snapshot for reporting.
type Status struct {
	Name     string    `json:"name"`
	PID      int       `json:"pid,omitempty"`
	Running  bool      `json:"running"`
	Restarts int       `json:"restarts"`
	Since    time.Time `json:"since,omitzero"`
}

func (c *Child) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := Status{Name: c.Name, Restarts: c.starts - 1 - c.finished, Since: c.lastRun}
	if s.Restarts < 0 {
		s.Restarts = 0
	}
	// exec.Cmd keeps Process set after the process has exited, so it says
	// nothing about whether the child is alive. Track that separately.
	if c.running && c.cmd != nil && c.cmd.Process != nil {
		s.PID, s.Running = c.cmd.Process.Pid, true
	}
	return s
}

// credential resolves the account a child runs as.
//
// Dropping privilege is the master's whole reason for existing, so failing to
// resolve an account is fatal rather than something to carry on without. The
// one exception is a development run where the master is not root and cannot
// change user at all; that is reported loudly and the child inherits the
// master's account.
func credential(username string, logger *log.Logger) (*syscall.Credential, error) {
	if username == "" {
		return nil, nil
	}
	if os.Geteuid() != 0 {
		logger.Printf("WARNING: not root, so %q will run as the current account instead of %q",
			username, username)
		return nil, nil
	}
	u, err := user.Lookup(username)
	if err != nil {
		return nil, fmt.Errorf("account %q: %w", username, err)
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return nil, err
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return nil, err
	}

	cred := &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
	if gids, err := u.GroupIds(); err == nil {
		for _, g := range gids {
			if n, err := strconv.Atoi(g); err == nil && n != gid {
				cred.Groups = append(cred.Groups, uint32(n))
			}
		}
	}
	return cred, nil
}

func (c *Child) start(logger *log.Logger) error {
	cred, err := credential(c.User, logger)
	if err != nil {
		return err
	}

	names := make([]string, 0, len(c.Listeners))
	files := make([]*os.File, 0, len(c.Listeners))
	for _, l := range c.Listeners {
		if l.File() == nil {
			return fmt.Errorf("listener %q was never opened", l.Name)
		}
		names = append(names, l.Name)
		files = append(files, l.File())
	}

	var mine []*os.File
	for _, p := range c.Pairs {
		fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
		if err != nil {
			return fmt.Errorf("pair %q: %w", p.Name, err)
		}
		names = append(names, p.Name)
		files = append(files, os.NewFile(uintptr(fds[1]), "pair:"+p.Name))
		mine = append(mine, os.NewFile(uintptr(fds[0]), "pair:"+p.Name))
	}
	// The child's ends are the child's: closed here once it has them.
	closePairs := func(started bool) {
		for i, p := range c.Pairs {
			files[len(c.Listeners)+i].Close()
			if !started {
				mine[i].Close()
				continue
			}
			conn, err := net.FileConn(mine[i])
			mine[i].Close()
			if err != nil {
				logger.Printf("%s: pair %q: %v", c.Name, p.Name, err)
				continue
			}
			go p.Serve(conn.(*net.UnixConn))
		}
	}

	cmd := exec.Command(c.Path, c.Args...)
	cmd.Env = append(os.Environ(), c.Env...)
	if len(names) > 0 {
		cmd.Env = append(cmd.Env, inherit.Env(names))
	}
	cmd.ExtraFiles = files
	cmd.Stdout, cmd.Stderr = c.Stdout, c.Stderr
	if cmd.Stdout == nil {
		cmd.Stdout = os.Stdout
	}
	if cmd.Stderr == nil {
		cmd.Stderr = os.Stderr
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred}
	if cred != nil && len(c.Ambient) > 0 {
		cmd.SysProcAttr.AmbientCaps = c.Ambient
	}

	if err := cmd.Start(); err != nil {
		closePairs(false)
		return err
	}

	c.mu.Lock()
	c.cmd = cmd
	c.running = true
	c.starts++
	c.lastRun = time.Now()
	c.mu.Unlock()
	closePairs(true)

	who := c.User
	if who == "" {
		who = "root"
	}
	logger.Printf("started %s as %s (pid %d)", c.Name, who, cmd.Process.Pid)
	return nil
}

func (c *Child) wait() error {
	c.mu.Lock()
	cmd := c.cmd
	c.mu.Unlock()
	if cmd == nil {
		return nil
	}
	err := cmd.Wait()

	c.mu.Lock()
	c.running = false
	c.mu.Unlock()
	return err
}

// signal passes a signal to the running process, if there is one.
func (c *Child) signal(sig os.Signal) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running && c.cmd != nil && c.cmd.Process != nil {
		c.cmd.Process.Signal(sig)
	}
}

// supervise keeps one child running until the context is cancelled.
func (c *Child) supervise(ctx context.Context, logger *log.Logger, wg *sync.WaitGroup) {
	defer wg.Done()

	backoff := MinBackoff
	for {
		if ctx.Err() != nil {
			return
		}
		if c.OnDemand {
			if len(c.Listeners) == 0 || c.Listeners[0].File() == nil {
				logger.Printf("%s: started on demand, but has no listener to wait on", c.Name)
				return
			}
			if !waitReadable(ctx, c.Listeners[0].File()) {
				if ctx.Err() != nil {
					return
				}
				/* Not silently gone for good (review, 1.104.0): a
				 * socket that cannot be waited on starts the child now,
				 * as any other child is started. */
				logger.Printf("%s: cannot wait on its socket; starting it now", c.Name)
			}
		}
		startedAt := time.Now()

		if err := c.start(logger); err != nil {
			logger.Printf("%s: cannot start: %v", c.Name, err)
			// A configuration error will not fix itself, so back off hard
			// rather than spinning on it.
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}

		/* Stopped between the check above and the start: the signal Stop
		 * sent found nothing to signal, so send it now rather than leave
		 * the child running until the grace period kills it. */
		if ctx.Err() != nil {
			c.signal(syscall.SIGTERM)
		}

		err := c.wait()
		if ctx.Err() != nil {
			return
		}

		lived := time.Since(startedAt)
		if c.OnDemand && err == nil {
			// Done, and gone until it is next wanted.
			logger.Printf("%s finished after %s; started again when next wanted", c.Name, lived.Round(time.Second))
			c.mu.Lock()
			c.finished++
			c.mu.Unlock()
			backoff = MinBackoff
			continue
		}
		switch {
		case err == nil:
			logger.Printf("%s exited cleanly after %s; restarting", c.Name, lived.Round(time.Second))
		default:
			logger.Printf("%s exited after %s: %v", c.Name, lived.Round(time.Second), err)
		}

		if lived > StableFor {
			backoff = MinBackoff
		}
		if !sleepCtx(ctx, backoff) {
			return
		}
		backoff = nextBackoff(backoff)
	}
}

func nextBackoff(d time.Duration) time.Duration {
	d *= 2
	if d > MaxBackoff {
		return MaxBackoff
	}
	return d
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

var errAlreadyRunning = errors.New("supervise: group is already running")

// Pair is a connected socket made for a child at each start.
type Pair struct {
	Name  string
	Serve func(*net.UnixConn)
}
