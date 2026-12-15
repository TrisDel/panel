package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"panel/internal/broker/proto"
)

// IdleTimeout is how long a connection may sit unused before the broker
// reaps it. It exists to clear up after a caller that died without closing.
//
// It has to be longer than the client keeps a connection in its pool, or every
// pooled connection would be dead by the time it was next reached for.
const IdleTimeout = 10 * time.Minute

// Caller maps a connecting uid to the module identity it may act as.
type Caller struct {
	UID    uint32
	Module string // "core" for panel-api itself
	/* Exec is the binary this caller must be running, when it is known.
	 *
	 * Empty means the uid alone decides, which is how this worked until
	 * 1.25.0 and is still the behaviour where a path was not declared --
	 * a machine whose /proc cannot be read, or a caller configured the
	 * old way, keeps working rather than losing access to the broker.
	 *
	 * Set, it is what actually distinguishes the modules: all six run as
	 * root, so without this one uid maps to every module id.
	 */
	Exec string
}

// Config configures the broker daemon.
type Config struct {
	SocketPath  string
	SocketMode  os.FileMode
	SocketGroup int // gid to own the socket; -1 to leave alone
	Callers     []Caller
	Registry    *Registry
	Auditor     *Auditor
	// CallTimeout bounds any single verb execution.
	CallTimeout time.Duration
	/* Enter says whether a module is switched on (1.92.0) and, when it
	 * is, counts the verb as running until done is called -- so a
	 * disable can wait for it. A verb of a module that is not is refused
	 * before it is validated or run. Nil means everything is on, which is
	 * what a test or a broker started without module state gets. */
	Enter func(module string) (ok bool, done func())
	/* WhoIs names the daemon a pid is, asked of the master (1.103.0,
	 * package whois): "api", "mod-net", or "" for a process the master
	 * did not start. Nil for a broker started by hand, which reads the
	 * caller's binary instead. An error is the master not answering,
	 * when the binary is read as a last resort. */
	WhoIs  func(pid int32) (string, error)
	Logger *log.Logger
}

type Server struct {
	cfg     Config
	ln      *net.UnixListener
	adopted bool // the socket belongs to the master, not to us
	// A uid to the modules it may act as. Normally one each: a module has its
	// own account, which is the whole point. Several is what an administrator
	// gets if they ask for it, and is warned about at startup.
	callers map[uint32][]string
	// byExec maps a declared binary to the modules it may act as. Empty
	// when no caller declared one, in which case the uid alone decides.
	byExec map[string][]string
	// noExecOnce keeps the "boundary not enforced" warning to one line per
	// broker rather than one per connection.
	noExecOnce sync.Once
	// byChild maps a daemon the master started ("mod-net") to the uid
	// it runs as and the modules it may act as.
	byChild map[string]childCaller
	wg      sync.WaitGroup
	quit    chan struct{}
	once    sync.Once
}

func New(cfg Config) (*Server, error) {
	if cfg.Registry == nil || cfg.Auditor == nil {
		return nil, errors.New("broker: registry and auditor are required")
	}
	if cfg.CallTimeout <= 0 {
		cfg.CallTimeout = 30 * time.Second
	}
	if cfg.SocketMode == 0 {
		cfg.SocketMode = 0o660
	}
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	if len(cfg.Callers) == 0 {
		return nil, errors.New("broker: no callers configured; nobody could talk to it")
	}

	callers := map[uint32][]string{}
	byExec := map[string][]string{}
	byChild := map[string]childCaller{}
	for _, c := range cfg.Callers {
		callers[c.UID] = append(callers[c.UID], c.Module)
		if c.Exec != "" {
			byExec[c.Exec] = append(byExec[c.Exec], c.Module)
		}
		cc := byChild[ChildName(c.Module)]
		cc.uid = c.UID
		cc.modules = append(cc.modules, c.Module)
		byChild[ChildName(c.Module)] = cc
	}
	return &Server{cfg: cfg, callers: callers, byExec: byExec, byChild: byChild, quit: make(chan struct{})}, nil
}

type childCaller struct {
	uid     uint32
	modules []string
}

/* ChildName is what the master calls the daemon acting as a module: the
 * web tier ("core") is "api", a module is "mod-<id>". The master's names,
 * kept in one place for both sides. */
func ChildName(module string) string {
	if module == "core" {
		return "api"
	}
	return "mod-" + module
}

// Adopt takes a listener the master already created.
//
// When supervised, the socket is bound by a process that is root and can set
// its owner and mode exactly, so the broker never needs write access to the
// directory it lives in.
func (s *Server) Adopt(ln net.Listener) error {
	ul, ok := ln.(*net.UnixListener)
	if !ok {
		return fmt.Errorf("broker: expected a unix listener, got %T", ln)
	}
	// The master owns the path and removes it at shutdown.
	ul.SetUnlinkOnClose(false)
	s.ln = ul
	s.adopted = true
	return nil
}

// Listen creates the socket with restrictive permissions before anything can
// connect: mode is set on a path nobody else can reach yet, not afterwards.
func (s *Server) Listen() error {
	if err := os.Remove(s.cfg.SocketPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	// Create with a tight umask so there is no window where the socket is
	// world-writable between bind and chmod.
	old := syscallUmask(0o177)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: s.cfg.SocketPath, Net: "unix"})
	syscallUmask(old)
	if err != nil {
		return err
	}
	if s.cfg.SocketGroup >= 0 {
		if err := os.Chown(s.cfg.SocketPath, 0, s.cfg.SocketGroup); err != nil { // pledge-ok: before pledge, and only when unsupervised
			ln.Close()
			return err
		}
	}
	if err := os.Chmod(s.cfg.SocketPath, s.cfg.SocketMode); err != nil { // pledge-ok: New runs before pledge is applied
		ln.Close()
		return err
	}
	s.ln = ln
	return nil
}

func (s *Server) Addr() string { return s.cfg.SocketPath }

// Serve accepts connections until Close.
func (s *Server) Serve() error {
	for {
		c, err := s.ln.AcceptUnix()
		if err != nil {
			select {
			case <-s.quit:
				return nil
			default:
			}
			if ne, ok := err.(net.Error); ok && ne.Temporary() {
				time.Sleep(20 * time.Millisecond)
				continue
			}
			return err
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.handle(c)
		}()
	}
}

func (s *Server) Close() error {
	var err error
	s.once.Do(func() {
		close(s.quit)
		if s.ln != nil {
			err = s.ln.Close()
		}
		s.wg.Wait()
		if !s.adopted {
			os.Remove(s.cfg.SocketPath)
		}
	})
	return err
}

func (s *Server) handle(c *net.UnixConn) {
	defer c.Close()

	uid, pid, exe, err := peerIdentity(c, s.cfg.WhoIs == nil)
	if err != nil {
		s.cfg.Logger.Printf("refusing connection: %v", err)
		return
	}

	/* Who is calling, from the master (1.103.0; decision 53): the daemon
	 * it started as that pid. Checked against the uid as well -- the
	 * master's word and the kernel's must agree. */
	if s.cfg.WhoIs != nil {
		child, werr := s.cfg.WhoIs(pid)
		/* A daemon just started can call before the master has noted
		 * its pid: asked again for a moment, here and not in the master,
		 * so one caller that is nobody holds up nobody else's question. */
		for i := 0; werr == nil && child == "" && i < 5; i++ {
			time.Sleep(20 * time.Millisecond)
			child, werr = s.cfg.WhoIs(pid)
		}
		switch {
		case werr != nil:
			/* The master not answering is refused, not guessed at: a
			 * broker that cannot read callers' binaries (confined) would
			 * otherwise hand every root module everything. The line only
			 * goes with the master, which takes the broker with it. */
			s.cfg.Auditor.Write(AuditRecord{PeerUID: uid, Result: "refused",
				Detail: "the master cannot be asked who is calling: " + werr.Error()})
			s.cfg.Logger.Printf("refusing connection from uid %d, pid %d: the master cannot be asked who it is: %v",
				uid, pid, werr)
			return
		case child == "":
			s.cfg.Auditor.Write(AuditRecord{PeerUID: uid, Result: "refused",
				Detail: "pid " + strconv.Itoa(int(pid)) + " is not a daemon the master started"})
			s.cfg.Logger.Printf("refusing connection from uid %d, pid %d: not a daemon the master started", uid, pid)
			return
		default:
			cc, known := s.byChild[child]
			if !known || cc.uid != uid {
				s.cfg.Auditor.Write(AuditRecord{PeerUID: uid, Result: "refused",
					Detail: child + " is not a registered caller as this uid"})
				s.cfg.Logger.Printf("refusing connection from %s (uid %d): not a registered caller as that uid", child, uid)
				return
			}
			s.serve(c, uid, cc.modules)
			return
		}
	}

	modules, ok := s.callers[uid]

	/* Narrow to the module whose binary is actually running, where one
	 * was declared.
	 *
	 * Without this a uid maps to every module that shares it, and all six
	 * modules are root -- so the firewall module could invoke a VPN verb
	 * and the audit log could only say "sys,net,fw".
	 *
	 * An undeclared binary is not refused: the caller keeps whatever the
	 * uid gives it, which is how this behaved before and is what a
	 * machine with no readable /proc still needs.
	 */
	if exe == "" && len(s.byExec) > 0 {
		/* Binaries were declared and this connection's could not be read.
		 *
		 * Said once per broker, loudly, rather than per connection --
		 * because the consequence is that the boundary is not applying at
		 * all, and a line buried in a poll every eight seconds is a line
		 * nobody reads.
		 *
		 * This is what shipped at 1.25.0: the broker's own sandbox did
		 * not grant /proc, so every readlink failed, every caller got its
		 * uid's whole set, and nothing said so. The audit log still read
		 * "sys,net,fw,dns,dhcp,vpn" and the feature looked done.
		 */
		s.noExecOnce.Do(func() {
			s.cfg.Logger.Printf("WARNING: cannot read /proc to identify callers, " +
				"so the module boundary is NOT being enforced -- every caller " +
				"gets everything its uid may act as")
		})
	}

	if exe != "" {
		if narrowed, found := s.byExec[exe]; found {
			modules = narrowed
			ok = true
		} else if len(s.byExec) > 0 {
			/* A binary nobody declared, on a uid that has declared ones.
			 * Refused rather than allowed with the uid's full set --
			 * otherwise declaring paths for five modules and forgetting
			 * the sixth would silently give the sixth everything. */
			s.cfg.Auditor.Write(AuditRecord{
				PeerUID: uid, Result: "refused",
				Detail: "binary " + exe + " is not a registered caller",
			})
			s.cfg.Logger.Printf("refusing connection from uid %d running %s: "+
				"not a registered caller", uid, exe)
			return
		}
	}

	if !ok || len(modules) == 0 {
		s.cfg.Auditor.Write(AuditRecord{
			PeerUID: uid, Result: "refused",
			Detail: "uid is not a registered caller",
		})
		s.cfg.Logger.Printf("refusing connection from uid %d: not a registered caller", uid)
		return
	}
	s.serve(c, uid, modules)
}

// serve answers one identified caller's requests until it goes.
func (s *Server) serve(c *net.UnixConn, uid uint32, modules []string) {
	for {
		c.SetReadDeadline(time.Now().Add(IdleTimeout))
		var req proto.Request
		if err := proto.ReadFrame(c, &req); err != nil {
			switch {
			case errors.Is(err, io.EOF), isClosed(err):
				// The caller finished with it.
			case errors.Is(err, os.ErrDeadlineExceeded):
				// Nobody has used this connection for IdleTimeout, so it is
				// being reaped. Ordinary operation, and not worth a line in a
				// log people scan for trouble. The client holds connections
				// for a shorter period than this and retries a stale one, so
				// nothing above notices.
			default:
				s.cfg.Logger.Printf("uid %d: read: %v", uid, err)
			}
			return
		}
		resp := s.dispatch(uid, modules, req)
		c.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if err := proto.WriteFrame(c, resp); err != nil {
			s.cfg.Logger.Printf("uid %d: write: %v", uid, err)
			return
		}
	}
}

func (s *Server) dispatch(uid uint32, modules []string, req proto.Request) proto.Response {
	module := strings.Join(modules, ",")
	start := time.Now()
	rec := AuditRecord{
		PeerUID:  uid,
		Module:   module,
		Verb:     req.Verb,
		Actor:    req.Actor.User,
		ActorID:  req.Actor.UserID,
		ReqID:    req.Actor.RequestID,
		Remote:   req.Actor.RemoteAddr,
		ArgsHash: hashArgs(req.Args),
	}
	summarise := false
	finish := func(result, detail string) {
		rec.Result = result
		rec.Detail = detail
		rec.Elapsed = time.Since(start).Milliseconds()
		s.cfg.Auditor.Note(rec, summarise)
	}

	verb, ok := s.cfg.Registry.Lookup(req.Verb)
	if ok {
		summarise = verb.HighVolume
		if verb.Sensitive {
			rec.ArgsHash, rec.ArgsWithheld = "", true
		}
	}
	if !ok {
		finish("no-verb", "verb is not in the allowlist")
		return fail(req.ID, proto.CodeNoVerb, "no such verb: %s", req.Verb)
	}

	// A caller may invoke the verbs of a module it is registered as; "core"
	// verbs are open to every registered tier. Nothing else crosses module
	// boundaries.
	permitted := verb.Module == "core"
	for _, m := range modules {
		if m == verb.Module {
			permitted = true
			break
		}
		// A verb may name other modules it is available to. See
		// Verb.AlsoFor -- one declared exception rather than a looser rule.
		for _, also := range verb.AlsoFor {
			if m == also {
				permitted = true
				break
			}
		}
	}
	if !permitted {
		finish("denied", "caller module "+module+" may not invoke "+verb.Module+" verbs")
		return fail(req.ID, proto.CodeDenied, "verb %s is not available to module %s", req.Verb, module)
	}
	if verb.CoreOnly {
		isCore := false
		for _, m := range modules {
			if m == "core" {
				isCore = true
			}
			/* And the modules it names (1.96.0): core.firewall.open is
			 * the web tier's and the Network page's, no other daemon's. */
			for _, also := range verb.AlsoFor {
				if m == also {
					isCore = true
				}
			}
		}
		if !isCore {
			finish("denied", "caller module "+module+" may not invoke "+verb.Name+", which is the web tier's")
			return fail(req.ID, proto.CodeDenied, "verb %s is not available to module %s", req.Verb, module)
		}
	}

	/* A disabled module's verbs answer "not enabled" (1.92.0).
	 *
	 * After the permission check, so a caller who could never have called
	 * the verb is told that rather than something about module state; and
	 * before Validate, so nothing of a disabled module runs in this
	 * process at all. "core" is never gated: it is the panel itself. The
	 * verb table stays exactly as it was compiled -- see module_verbs.go.
	 */
	if verb.Module != "core" && s.cfg.Enter != nil {
		ok, done := s.cfg.Enter(verb.Module)
		defer done()
		if !ok {
			finish("not-enabled", "module "+verb.Module+" is not enabled")
			return fail(req.ID, proto.CodeNotEnabled, "%s is not enabled on this device", verb.Module)
		}
	}

	if verb.Validate != nil {
		if err := verb.Validate(req.Args); err != nil {
			finish("bad-args", err.Error())
			if pe, ok := err.(*proto.Error); ok {
				return proto.Response{ID: req.ID, Error: pe}
			}
			return fail(req.ID, proto.CodeBadArgs, "%s", err.Error())
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), s.cfg.CallTimeout)
	defer cancel()

	result, err := runGuarded(ctx, verb, req)
	if err != nil {
		finish("error", err.Error())
		if pe, ok := err.(*proto.Error); ok {
			return proto.Response{ID: req.ID, Error: pe}
		}
		return fail(req.ID, proto.CodeFailed, "%s", err.Error())
	}

	/* The verb's own account of what it just did.
	 *
	 * Guarded, because Detail runs on caller-supplied arguments in the
	 * root process and a panic here would take down a call that has
	 * already succeeded -- the work is done and the only thing left is
	 * describing it, which is not worth failing over.
	 */
	detail := ""
	if verb.Detail != nil {
		func() {
			defer func() {
				if r := recover(); r != nil {
					log.Printf("PANIC in Detail for verb %s: %v", verb.Name, r)
					detail = ""
				}
			}()
			detail = verb.Detail(req.Args)
		}()
	}
	/* A verb that DECLINED is not a verb that succeeded.
	 *
	 * Sixty-five places in this package refuse by returning
	 * `{"ok": false, "problem": ...}` with a NIL error -- the call worked,
	 * the answer is no. Every one of them used to be audited as
	 * `"result":"ok"` with the verb's Detail beside it, and Detail is
	 * computed from the ARGUMENTS alone, so it describes what was asked
	 * for rather than what happened. A refused restore was recorded as
	 *
	 *     "result":"ok","detail":"restored the configuration from a backup"
	 *
	 * which is not a true sentence about the machine. Found at 1.72.1 when
	 * exactly that line was read, by me, as evidence a restore had been
	 * applied.
	 *
	 * This matters beyond the reading. `Auditor.Note` never summarises a
	 * record whose Result is not "ok", with a comment saying why: a flood
	 * of denials is the most interesting thing the trail can contain. By
	 * labelling refusals "ok", the dispatcher was feeding them to the
	 * summariser -- so the policy was written, correct, and bypassed.
	 */
	outcome := "ok"
	if problem, was := declinedResult(result); was {
		outcome, detail = "declined", problem
	}
	finish(outcome, detail)
	raw, mErr := marshal(result)
	if mErr != nil {
		return fail(req.ID, proto.CodeInternal, "result could not be encoded")
	}
	return proto.Response{ID: req.ID, OK: true, Result: raw}
}

/* declinedResult reads the refusal convention this package uses.
 *
 * Only a map carrying an explicit `ok` that is false counts. A verb whose
 * result has no `ok` at all has not declined -- most read verbs return a
 * payload with no such field, and treating a missing one as false would
 * turn every ordinary read into a refusal.
 */
func declinedResult(result any) (string, bool) {
	m, isMap := result.(map[string]any)
	if !isMap {
		return "", false
	}
	v, present := m["ok"]
	if !present {
		return "", false
	}
	b, isBool := v.(bool)
	if !isBool || b {
		return "", false
	}
	problem, _ := m["problem"].(string)
	if problem == "" {
		/* Said rather than left blank: a refusal with no reason is itself
		 * worth seeing in the trail. */
		problem = "declined without saying why"
	}
	return problem, true
}

// runGuarded stops a panicking verb from taking the root process down.
func runGuarded(ctx context.Context, v *Verb, req proto.Request) (result any, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = proto.Errorf(proto.CodeInternal, "verb panicked")
			log.Printf("PANIC in verb %s: %v", v.Name, r)
		}
	}()
	return v.Run(ctx, req)
}

func hashArgs(args []byte) string {
	if len(args) == 0 {
		return ""
	}
	sum := sha256.Sum256(args)
	return hex.EncodeToString(sum[:])
}

func fail(id, code, format string, a ...any) proto.Response {
	return proto.Response{ID: id, Error: proto.Errorf(code, format, a...)}
}

func isClosed(err error) bool {
	return err != nil && strings.Contains(err.Error(), "use of closed network connection")
}
