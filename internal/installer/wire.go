package installer

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"sort"
	"sync"
	"time"

	"panel/internal/pkgbundle"
)

/* The line between the broker and the installer.
 *
 * One connection per job: a request line, then any number of progress
 * lines and one last line that is the answer. A job runs as long as its
 * connection is open -- the broker restarting, or giving up on a job,
 * closes it, and the job is stopped the way a timeout stops it (gently;
 * see gentle).
 */

type request struct {
	Op       string          `json:"op"` // configure, bundle.open, bundle.check, bundle.clean, apt, upgrade, app
	Apt      *AptRequest     `json:"apt,omitempty"`
	App      *AppRequest     `json:"app,omitempty"`
	Disk     *DiskRequest    `json:"disk,omitempty"`
	Module   string          `json:"module,omitempty"`
	Packages []string        `json:"packages,omitempty"`
	Upgrade  string          `json:"upgrade,omitempty"`
	By       string          `json:"by,omitempty"`
	Args     json.RawMessage `json:"args,omitempty"`
	OS       string          `json:"os,omitempty"`      // install, check (1.129.0)
	Machine  *MachineRequest `json:"machine,omitempty"` // an install onto a disk (1.139.0)
}

type reply struct {
	// Ready is the first line on a connection the installer will answer.
	Ready    bool            `json:"ready,omitempty"`
	Progress string          `json:"progress,omitempty"`
	Done     bool            `json:"done,omitempty"`
	Out      string          `json:"out,omitempty"`
	Error    string          `json:"error,omitempty"`
	Problem  string          `json:"problem,omitempty"`
	Meta     *pkgbundle.Meta `json:"meta,omitempty"`
	Result   map[string]any  `json:"result,omitempty"`
	OS       *OSResult       `json:"os,omitempty"`
}

// maxRequest bounds a request line: names and a few numbers.
const maxRequest = 64 << 10

/* Allow says whether the process on a connection may ask: the pid and uid
 * the kernel gives for it. The installer's is "the master says it is the
 * broker it started". */
type Allow func(pid int32, uid uint32) error

/* BrokerOnly is the installer's Allow: root, and the broker the master
 * started, as the master says (who). A connection can arrive a moment
 * before the master has noted a just-started broker's pid, as the broker's
 * own callers can (1.103.0), so an unknown pid is asked about again. */
func BrokerOnly(who func(pid int32) (string, error)) Allow {
	return func(pid int32, uid uint32) error {
		if uid != 0 {
			return errors.New("not root")
		}
		for i := 0; i < 5; i++ {
			name, err := who(pid)
			if err != nil {
				return err
			}
			if name == "brokerd" {
				return nil
			}
			if name != "" {
				return fmt.Errorf("the master says this is %s, not the broker", name)
			}
			time.Sleep(20 * time.Millisecond)
		}
		return errors.New("not a daemon the master started")
	}
}

// Serve answers on ln until it is closed. Each connection is one job.
func Serve(ln net.Listener, ops Ops, allow Allow, logger *log.Logger) error {
	return ServeUntilIdle(ln, ops, allow, logger, 0)
}

/* ServeUntilIdle is Serve, returning nil once no job has run for idle (0:
 * never). The master starts the installer only for a job (decision 54),
 * and this is how it goes again: a job still running keeps it, and a
 * connection arriving after it has gone starts it anew. */
func ServeUntilIdle(ln net.Listener, ops Ops, allow Allow, logger *log.Logger, idle time.Duration) error {
	var mu sync.Mutex
	active := 0
	ul, _ := ln.(*net.UnixListener)
	for {
		if idle > 0 && ul != nil {
			ul.SetDeadline(time.Now().Add(idle))
		}
		c, err := ln.Accept()
		if err != nil {
			var ne net.Error
			if idle > 0 && errors.As(err, &ne) && ne.Timeout() {
				mu.Lock()
				busy := active > 0
				mu.Unlock()
				if !busy {
					return nil
				}
				continue
			}
			return err
		}
		uc, ok := c.(*net.UnixConn)
		if !ok {
			c.Close()
			continue
		}
		mu.Lock()
		active++
		mu.Unlock()
		go func() {
			defer func() {
				mu.Lock()
				active--
				mu.Unlock()
			}()
			serveConn(uc, ops, allow, logger)
		}()
	}
}

func serveConn(c *net.UnixConn, ops Ops, allow Allow, logger *log.Logger) {
	defer c.Close()
	pid, uid, err := peerCred(c)
	if err == nil {
		err = allow(pid, uid)
	}
	if err != nil {
		logger.Printf("refused a connection (pid %d, uid %d): %v", pid, uid, err)
		return
	}
	/* Said first (review, 1.104.0): the master holds the socket, so a
	 * connection always succeeds, even when this process could not start
	 * -- and the broker would wait on the backlog for the whole job's
	 * time. It waits for this line a short while instead. */
	var mu sync.Mutex
	writeReply(c, &mu, reply{Ready: true})
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	rd := bufio.NewReaderSize(c, 4096)
	line, err := readLine(rd, maxRequest)
	if err != nil {
		return
	}
	c.SetReadDeadline(time.Time{})
	var q request
	if err := json.Unmarshal(line, &q); err != nil {
		writeReply(c, &mu, reply{Done: true, Error: "the request could not be read"})
		return
	}

	/* The job lasts while the connection does: the broker closing it --
	 * restarting, or cancelling -- stops the job. */
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		var b [1]byte
		for {
			if _, err := c.Read(b[:]); err != nil {
				cancel()
				return
			}
		}
	}()

	progress := func(s string) { writeReply(c, &mu, reply{Progress: s}) }
	r := reply{Done: true}
	switch q.Op {
	case "configure":
		out, err := ops.Configure(ctx)
		r.Out, r.Error = out, errText(err)
	case "bundle.open":
		meta, problem := ops.OpenBundle(ctx, q.Module, q.Packages)
		r.Meta, r.Problem = &meta, problem
	case "bundle.check":
		r.Problem = ops.CheckBundle()
	case "bundle.clean":
		ops.CleanBundle()
	case "apt":
		if q.Apt == nil {
			r.Error = "no apt request"
			break
		}
		if err := q.Apt.Check(); err != nil {
			r.Error = err.Error()
			break
		}
		out, err := ops.Apt(ctx, *q.Apt, progress)
		r.Out, r.Error = out, errText(err)
	case "upgrade":
		res, err := ops.Upgrade(ctx, q.Upgrade, q.By, q.Args)
		r.Result, r.Error = res, errText(err)
	case "app":
		if q.App == nil {
			r.Error = "no application request"
			break
		}
		if err := q.App.Check(); err != nil {
			r.Error = err.Error()
			break
		}
		out, err := ops.App(ctx, *q.App, progress)
		r.Out, r.Error = out, errText(err)
	case "doh":
		out, err := ops.DoH(ctx)
		r.Out, r.Error = out, errText(err)
	case "os":
		if err := checkOSOp(q.OS); err != nil {
			r.Error = err.Error()
			break
		}
		res, out, err := ops.OS(ctx, q.OS, progress)
		r.OS, r.Out, r.Error = &res, out, errText(err)
	case "disk":
		if q.Disk == nil {
			r.Error = "no disk request"
			break
		}
		if err := q.Disk.Check(); err != nil {
			r.Error = err.Error()
			break
		}
		out, err := ops.Disk(ctx, *q.Disk, progress)
		r.Out, r.Error = out, errText(err)
	case "machine":
		if q.Machine == nil {
			r.Error = "no machine request"
			break
		}
		if err := q.Machine.Check(); err != nil {
			r.Error = err.Error()
			break
		}
		out, err := ops.Machine(ctx, *q.Machine, progress)
		r.Out, r.Error = out, errText(err)
	default:
		r.Error = fmt.Sprintf("the installer does not do %q", q.Op)
	}
	// Asked every minute, or only reading (1.191.0): said when it fails.
	quiet := q.Op == "bundle.check" || q.Op == "configure" ||
		q.Op == "disk" && q.Disk != nil && (q.Disk.Op == "snapshot" || q.Disk.Op == "snapls" || q.Disk.Op == "ls")
	if !quiet || r.Error != "" || r.Problem != "" {
		logger.Printf("%s: %s", describe(q), outcome(r))
	}
	writeReply(c, &mu, r)
}

func describe(q request) string {
	switch q.Op {
	case "apt":
		if q.Apt == nil {
			return "apt"
		}
		s := "apt-get " + q.Apt.Kind
		if q.Apt.Simulate {
			s += " (simulated)"
		}
		if q.Apt.Source == "bundle" {
			s += " from the bundle"
		}
		for _, p := range q.Apt.Packages {
			s += " " + p
		}
		return s
	case "upgrade":
		return "upgrade " + q.Upgrade
	case "doh":
		return "set up encrypted DNS"
	case "os":
		if q.OS == "check" {
			return "look at whether Debian's updates need a restart"
		}
		return "install Debian's updates"
	case "disk":
		if q.Disk == nil {
			return "disk"
		}
		if q.Disk.Op == "restore" {
			return "disk restore " + q.Disk.Name + ":" + q.Disk.Path + " from " + q.Disk.Snap
		}
		if q.Disk.Op == "folder" {
			return "disk folder " + q.Disk.Path + map[bool]string{true: " to write", false: ""}[q.Disk.Write]
		}
		return "disk " + q.Disk.Op + " " + q.Disk.Disk + q.Disk.Part + " as " + q.Disk.Name
	case "machine":
		if q.Machine == nil {
			return "machine"
		}
		return "install this machine onto /dev/" + q.Machine.Disk
	case "bundle.open":
		return "opening a bundle for " + q.Module
	case "app":
		if q.App == nil {
			return "app"
		}
		s := q.App.Op + " " + q.App.App
		ids := make([]string, 0, len(q.App.Folders))
		for id := range q.App.Folders {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			s += " " + id + "=" + q.App.Folders[id]
		}
		switch q.App.Op {
		case "move":
			what := "its data"
			if q.App.Folder != "" {
				what = q.App.Folder
			}
			s += " " + what + " to " + q.App.To
		case "drop":
			s += " " + q.App.Path
		}
		if q.App.Keep {
			s += " (keeping its folders)"
		}
		if q.App.Purge {
			s += ", and its data"
		}
		return s
	}
	return q.Op
}

func outcome(r reply) string {
	switch {
	case r.Error != "":
		return "failed: " + lastLine(r.Error)
	case r.Problem != "":
		return "refused: " + r.Problem
	case r.Result != nil && r.Result["ok"] == false:
		return fmt.Sprint("refused: ", r.Result["problem"])
	}
	return "done"
}

func lastLine(s string) string {
	for i := len(s) - 1; i > 0; i-- {
		if s[i] == '\n' && i < len(s)-1 {
			return s[i+1:]
		}
	}
	return s
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	if s := err.Error(); s != "" {
		return s
	}
	return "failed"
}

func writeReply(c *net.UnixConn, mu *sync.Mutex, r reply) {
	b, _ := json.Marshal(r)
	mu.Lock()
	defer mu.Unlock()
	c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	c.Write(append(b, '\n'))
}

// readLine reads one line of at most max bytes.
func readLine(rd *bufio.Reader, max int) ([]byte, error) {
	var out []byte
	for {
		chunk, isPrefix, err := rd.ReadLine()
		if err != nil {
			return nil, err
		}
		out = append(out, chunk...)
		if len(out) > max {
			return nil, errors.New("line too long")
		}
		if !isPrefix {
			return out, nil
		}
	}
}

/* --- the broker's side ------------------------------------------------- */

// Client asks the installer listening at Path.
type Client struct {
	Path string
}

// ErrUnreachable is the installer not answering.
var ErrUnreachable = errors.New("the installer (panel-installd) cannot be reached; is it installed?")

// ErrNotStarted is the installer's socket answering and nobody behind it.
var ErrNotStarted = errors.New("the installer (panel-installd) did not start, or refused this " +
	"process; the panel's log says which")

// readyWait is how long the broker waits for the installer's first line.
var readyWait = 30 * time.Second

func (cl *Client) call(ctx context.Context, q request, progress func(string)) (reply, error) {
	var d net.Dialer
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	c, err := d.DialContext(dctx, "unix", cl.Path)
	cancel()
	if err != nil {
		return reply{}, ErrUnreachable
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	b, _ := json.Marshal(q)
	/* The socket answered: a write that fails is the other end gone
	 * already -- a refusal can close it before the request is written --
	 * and said as one, not as nothing there (1.116.0; a test saw it). */
	if _, err := c.Write(append(b, '\n')); err != nil {
		if ctx.Err() != nil {
			return reply{}, ctx.Err()
		}
		return reply{}, ErrNotStarted
	}
	rd := bufio.NewReaderSize(c, 64<<10)
	c.SetReadDeadline(time.Now().Add(readyWait))
	first, err := readLine(rd, 4096)
	var hello reply
	if err != nil || json.Unmarshal(first, &hello) != nil || !hello.Ready {
		if ctx.Err() != nil {
			return reply{}, ctx.Err()
		}
		return reply{}, ErrNotStarted
	}
	c.SetReadDeadline(time.Time{})
	for {
		line, err := readLine(rd, 16<<20)
		if err != nil {
			if ctx.Err() != nil {
				return reply{}, ctx.Err()
			}
			return reply{}, errors.New("the installer stopped answering before the job finished")
		}
		var r reply
		if json.Unmarshal(line, &r) != nil {
			return reply{}, errors.New("the installer's answer could not be read")
		}
		if !r.Done {
			if progress != nil && r.Progress != "" {
				progress(r.Progress)
			}
			continue
		}
		return r, nil
	}
}

func replyErr(r reply) error {
	if r.Error == "" {
		return nil
	}
	return errors.New(r.Error)
}

// App asks the installer to set up or remove an application.
func (cl *Client) App(ctx context.Context, a AppRequest, progress func(string)) (string, error) {
	r, err := cl.call(ctx, request{Op: "app", App: &a}, progress)
	if err != nil {
		return err.Error(), err
	}
	return r.Out, replyErr(r)
}

// Disk asks the installer to format, mount or eject a disk (1.115.0).
func (cl *Client) Disk(ctx context.Context, d DiskRequest, progress func(string)) (string, error) {
	r, err := cl.call(ctx, request{Op: "disk", Disk: &d}, progress)
	if err != nil {
		return err.Error(), err
	}
	return r.Out, replyErr(r)
}

// DoH asks the installer to set encrypted DNS up (1.127.0).
func (cl *Client) DoH(ctx context.Context) (string, error) {
	r, err := cl.call(ctx, request{Op: "doh"}, nil)
	if err != nil {
		return err.Error(), err
	}
	return r.Out, replyErr(r)
}

// OS asks the installer to install Debian's updates, or to look at whether a restart is needed (1.129.0).
func (cl *Client) OS(ctx context.Context, op string, progress func(string)) (OSResult, string, error) {
	r, err := cl.call(ctx, request{Op: "os", OS: op}, progress)
	if err != nil {
		return OSResult{}, err.Error(), err
	}
	var res OSResult
	if r.OS != nil {
		res = *r.OS
	}
	return res, r.Out, replyErr(r)
}

// Machine asks the installer to put this machine onto a disk (1.139.0).
func (cl *Client) Machine(ctx context.Context, m MachineRequest, progress func(string)) (string, error) {
	r, err := cl.call(ctx, request{Op: "machine", Machine: &m}, progress)
	if err != nil {
		return err.Error(), err
	}
	return r.Out, replyErr(r)
}

// Configure asks the installer to finish anything dpkg left half-done.
func (cl *Client) Configure(ctx context.Context) (string, error) {
	r, err := cl.call(ctx, request{Op: "configure"}, nil)
	if err != nil {
		return err.Error(), err
	}
	return r.Out, replyErr(r)
}

// OpenBundle asks the installer to open the uploaded bundle.
func (cl *Client) OpenBundle(ctx context.Context, module string, pkgs []string) (pkgbundle.Meta, string) {
	r, err := cl.call(ctx, request{Op: "bundle.open", Module: module, Packages: pkgs}, nil)
	if err != nil {
		return pkgbundle.Meta{}, err.Error()
	}
	if r.Error != "" {
		return pkgbundle.Meta{}, r.Error
	}
	var m pkgbundle.Meta
	if r.Meta != nil {
		m = *r.Meta
	}
	return m, r.Problem
}

// CheckBundle asks the installer whether the bundle's index is fit.
func (cl *Client) CheckBundle() string {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r, err := cl.call(ctx, request{Op: "bundle.check"}, nil)
	if err != nil {
		return err.Error()
	}
	if r.Error != "" {
		return r.Error
	}
	return r.Problem
}

// CleanBundle asks the installer to remove the unpacked bundle.
func (cl *Client) CleanBundle() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cl.call(ctx, request{Op: "bundle.clean"}, nil)
}

// Apt asks the installer to run apt-get.
func (cl *Client) Apt(ctx context.Context, a AptRequest, progress func(string)) (string, error) {
	r, err := cl.call(ctx, request{Op: "apt", Apt: &a}, progress)
	if err != nil {
		return err.Error(), err
	}
	return r.Out, replyErr(r)
}

// Upgrade asks the installer for an upgrade job.
func (cl *Client) Upgrade(ctx context.Context, op, by string, args json.RawMessage) (map[string]any, error) {
	r, err := cl.call(ctx, request{Op: "upgrade", Upgrade: op, By: by, Args: args}, nil)
	if err != nil {
		return nil, err
	}
	if r.Error != "" {
		return nil, errors.New(r.Error)
	}
	return r.Result, nil
}
