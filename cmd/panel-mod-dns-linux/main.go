// Command panel-mod-dns-linux is the DNS module: what this appliance's
// resolver is doing.
//
// # HOW IT READS DNSMASQ
//
// dnsmasq has no status socket. It writes a block of statistics to its log
// on SIGUSR1, and that is the entire interface -- so this daemon signals
// the process and then reads the log it just appended to.
//
// Two consequences worth knowing. It needs to find dnsmasq's pid, which is
// done through /proc rather than a pid file, because an init does not
// reliably leave one where a third party can find it. And it needs
// log-facility to name a file the panel can read; without it dnsmasq logs
// to syslog and the statistics land in /var/log/messages mixed with
// everything else.
//
// # WHY IT SIGNALS AT ALL, RATHER THAN JUST READING
//
// The log already holds whatever the last SIGUSR1 produced, which on a
// machine nobody has signalled is nothing. Signalling on request means the
// figures are current; the alternative is a page that shows statistics from
// whenever somebody last happened to send the signal by hand.
//
// Rate limited, because a signal per poll per open dashboard is a signal
// storm and dnsmasq does real work to produce that block.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	"panel/internal/cards"
	"panel/internal/dnslog"
	"panel/internal/dnsmasqleases"
	"panel/internal/dnsmasqstats"
	"panel/internal/homecards"
	"panel/internal/inherit"
	"panel/internal/rbac"
	"panel/internal/sandbox"
)

var version = "dev"

const permRead = "dns.access"

/* How often dnsmasq will be asked to produce statistics.
 *
 * Producing that block is real work for the daemon -- it walks its cache
 * and its server list -- and every open dashboard would otherwise trigger
 * one per poll. Five seconds is well under any sensible poll interval, so
 * a page refreshing every few seconds sees fresh figures while a dozen
 * pages refreshing at once do not multiply into a dozen signals.
 */
const signalEvery = 5 * time.Second

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "panel-mod-dns-linux:", err)
		os.Exit(1)
	}
}

func run() error {
	var socketPath, brokerSocket, logPath, unboundLog, leaseFile string
	flag.StringVar(&socketPath, "socket", "", "unix socket to listen on")
	flag.StringVar(&brokerSocket, "broker", "", "broker socket")
	flag.StringVar(&logPath, "dnsmasq-log", "/var/log/dnsmasq.log",
		"the file dnsmasq's log-facility names")
	flag.StringVar(&unboundLog, "unbound-log", "/var/log/unbound/panel-queries.log",
		"Unbound's lookups' log, when Unbound answers DNS (1.201.0)")
	flag.StringVar(&leaseFile, "leases", "/var/lib/misc/dnsmasq.leases",
		"dnsmasq's lease file")
	flag.Parse()
	if socketPath == "" {
		return errors.New("-socket is required")
	}

	/* Prefixed, like the broker's.
	 *
	 * Every daemon's stderr lands in one file, so an unprefixed line
	 * is a line nobody can attribute. It did not matter while modules
	 * only logged their own startup; it does now that six of them each
	 * report what their sandbox applied, and eight near-identical
	 * lines in a row say nothing about which daemon is which. */
	logger := log.New(os.Stderr, "dns: ", log.LstdFlags|log.Lmsgprefix)
	logger.Printf("timezone: %s", sandbox.PreloadTimezone())
	if !sandbox.Supported() {
		logger.Printf("WARNING: the sandbox (Landlock) is unavailable on this machine; running unsandboxed")
	}

	/* The master's listener, not one of this daemon's own. Creating its
	 * own would delete the socket the master had already chowned to the
	 * panel group, leaving panel-api unable to reach it -- 0.94.1. */
	var ln net.Listener
	if inherit.Supervised() {
		got, err := inherit.Listener("sock")
		if err != nil {
			return err
		}
		ln = got
	} else {
		if err := os.MkdirAll(filepath.Dir(socketPath), 0o750); err != nil {
			return err
		}
		if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
			return err
		}
		old := syscall.Umask(0o177)
		got, err := net.Listen("unix", socketPath)
		syscall.Umask(old)
		if err != nil {
			return fmt.Errorf("listen on %s: %w", socketPath, err)
		}
		defer os.Remove(socketPath)
		ln = got
	}

	/* After everything is open, so the socket exists before the sandbox
	 * denies the directory it lives in. */
	applySandbox(logger, socketPath, logPath)

	/* A broker client, for the configuration verbs.
	 *
	 * The statistics need no privilege -- signalling dnsmasq and reading
	 * /proc is all this did until 1.12.0. Changing the configuration
	 * does: it writes a file root owns and restarts a service, and it
	 * goes through commit-confirm because a bad configuration takes the
	 * network's DHCP with it.
	 *
	 * Optional, so the module still reports statistics when run by hand
	 * with no -broker; the settings page then says it cannot be reached.
	 */
	var brk *broker.Client
	if brokerSocket != "" {
		brk = broker.NewClient(brokerSocket, 30*time.Second)
		defer brk.Close()
	} else {
		logger.Printf("no -broker: the configuration cannot be read or changed")
	}

	srv := &http.Server{
		Handler:      routes(logger, logPath, unboundLog, leaseFile, brk),
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		ErrorLog:     logger,
	}
	logger.Printf("listening on %s", socketPath)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutCtx)
	}()

	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func allowed(r *http.Request, perm string) bool {
	for _, g := range strings.Fields(r.Header.Get("X-Panel-Grants")) {
		if rbac.Match(g, perm) {
			return true
		}
	}
	return false
}

/* findDnsmasq returns the pid of the dnsmasq that owns the statistics.
 *
 * Through /proc rather than a pid file: an init does not reliably leave
 * one somewhere a third party can read (Alpine's did not), and a pid file the
 * panel cannot find is worse than no pid file because the failure is
 * silent.
 *
 * dnsmasq runs more than one process -- it forks a helper for DHCP script
 * execution and for TCP requests -- and only the parent maintains the
 * statistics. Signalling a child gets nothing, with no error. So this
 * picks the one whose own parent is not also dnsmasq, which is the parent
 * by definition and does not depend on pid ordering (a wrapped or
 * restarted daemon can have a child with a lower pid than its parent).
 */
func findDnsmasq() (int, error) { return findDnsmasqIn("/proc") }

/* networksDnsmasq says a dnsmasq is the Isolated and Guest networks' own
 * (1.198.0): its unit, panel-networks-dns, or its configuration file. It
 * keeps no statistics of the home's and logs elsewhere, so it is never the
 * one asked (1.199.2: with both running, either was picked at random, and
 * the DNS page said "nothing was appended" half the time). */
func networksDnsmasq(proc string, pid int) bool {
	dir := proc + "/" + strconv.Itoa(pid)
	if b, err := os.ReadFile(dir + "/cgroup"); err == nil && strings.Contains(string(b), "panel-networks-dns") {
		return true
	}
	if b, err := os.ReadFile(dir + "/cmdline"); err == nil && strings.Contains(string(b), "networks-dnsmasq.conf") {
		return true
	}
	return false
}

func findDnsmasqIn(proc string) (int, error) {
	entries, err := os.ReadDir(proc)
	if err != nil {
		return 0, err
	}

	pids := map[int]bool{}
	ppids := map[int]int{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		comm, err := os.ReadFile(proc + "/" + e.Name() + "/comm")
		if err != nil || strings.TrimSpace(string(comm)) != "dnsmasq" {
			continue
		}
		pids[pid] = true
		ppids[pid] = parentOfIn(proc, pid)
	}
	if len(pids) == 0 {
		return 0, errors.New("dnsmasq is not running")
	}
	/* The parents, the networks' resolver left out; in order, so the same
	 * one is found every time. */
	var parents []int
	others := 0
	for pid := range pids {
		if pids[ppids[pid]] {
			continue
		}
		if networksDnsmasq(proc, pid) {
			others++
			continue
		}
		parents = append(parents, pid)
	}
	sort.Ints(parents)
	switch {
	case len(parents) == 1:
		return parents[0], nil
	case len(parents) > 1:
		/* More than one home resolver should not happen. Rather than guess,
		 * say so: a wrong pid means a signal that quietly does nothing. */
		return 0, fmt.Errorf("%d dnsmasq processes are running besides the networks' own, and it cannot tell which is the home's resolver", len(parents))
	case others > 0:
		return 0, errors.New("only the Isolated and Guest networks' dnsmasq is running, not the home's resolver")
	}
	/* Every candidate's parent is also dnsmasq, which should not happen.
	 * Rather than guess, say so: a wrong pid means a signal that quietly
	 * does nothing and a page showing stale figures for ever. */
	return 0, errors.New("could not tell which dnsmasq process is the parent")
}

// parentOfIn reads a process's ppid from <proc>/<pid>/stat.
//
// The fourth field, and it has to be found by searching backwards from the
// closing parenthesis: the second field is the executable name in brackets
// and may itself contain spaces or brackets, so splitting the line on
// spaces gives the wrong field for any process with an awkward name.
func parentOfIn(proc string, pid int) int {
	b, err := os.ReadFile(proc + "/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0
	}
	s := string(b)
	close := strings.LastIndex(s, ")")
	if close < 0 || close+2 >= len(s) {
		return 0
	}
	fields := strings.Fields(s[close+2:])
	// fields[0] is state, fields[1] is ppid.
	if len(fields) < 2 {
		return 0
	}
	n, _ := strconv.Atoi(fields[1])
	return n
}

// statsReader signals dnsmasq and reads back what it wrote.
type statsReader struct {
	logPath string
	logger  *log.Logger

	mu       sync.Mutex
	lastSig  time.Time
	lastRead dnsmasqstats.Stats
	lastErr  string
	haveRead bool
}

/* read returns the current statistics, signalling at most once per
 * signalEvery.
 *
 * The cached reading is returned between signals rather than re-reading the
 * log, because the log has not changed: nothing appends to it except
 * dnsmasq, and dnsmasq only appends statistics when signalled.
 */
func (s *statsReader) read() (dnsmasqstats.Stats, string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.haveRead && time.Since(s.lastSig) < signalEvery {
		return s.lastRead, s.lastErr
	}

	pid, err := findDnsmasq()
	if err != nil {
		s.lastErr = err.Error()
		s.lastSig = time.Now()
		s.haveRead = true
		return dnsmasqstats.Stats{Servers: []dnsmasqstats.Server{}}, s.lastErr
	}

	/* Where the log ends before the signal, so only what dnsmasq writes
	 * next is parsed.
	 *
	 * Parsing the whole file would work -- the parser takes the last block
	 * -- but the file grows all day and re-reading it every five seconds
	 * to find the last twenty lines is waste that grows without bound.
	 */
	var from int64
	if fi, err := os.Stat(s.logPath); err == nil {
		from = fi.Size()
	}

	if err := syscall.Kill(pid, syscall.SIGUSR1); err != nil {
		s.lastErr = "could not signal dnsmasq: " + err.Error()
		s.lastSig = time.Now()
		s.haveRead = true
		return dnsmasqstats.Stats{Servers: []dnsmasqstats.Server{}}, s.lastErr
	}

	/* dnsmasq writes the block asynchronously, so there is nothing to read
	 * the instant the signal returns. Polled rather than slept blindly:
	 * the block is short and usually arrives within a few milliseconds,
	 * and waiting a fixed 200ms on every read would make the endpoint
	 * slower than it needs to be for no benefit.
	 */
	var appended string
	var readErr error
	waited := time.Duration(0)
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		appended, readErr = readFrom(s.logPath, from)
		if readErr != nil {
			break
		}
		if strings.Contains(appended, "queries forwarded") {
			break
		}
	}
	waited = time.Since(s.lastSig)

	s.lastSig = time.Now()
	s.haveRead = true
	if !strings.Contains(appended, "queries forwarded") {
		/* What was OBSERVED, not what it is probably caused by.
		 *
		 * This used to assert a single cause: log-facility not naming
		 * this file. It is the commonest one and it was correct on the
		 * machine that prompted this -- and it still cost most of an
		 * afternoon, twice, because a message that says WHY sends the
		 * reader to verify that one thing and stop. On the machine in
		 * question log-facility was absent from the rendered file while
		 * the stored model had it, which no amount of checking the model
		 * would have revealed.
		 *
		 * So: the pid signalled, the file, how long it waited, and
		 * whether the file could be read at all. Somebody holding those
		 * four facts can tell "nothing was written" from "I could not
		 * open it" from "I signalled the wrong process", which is three
		 * different repairs. The likely cause is still offered, at the
		 * end and as a suggestion.
		 */
		if errors.Is(readErr, os.ErrNotExist) {
			/* NOT THERE AT ALL is a different repair from cannot read it.
			 *
			 * A file that does not exist has never been written, which
			 * means dnsmasq was never told to log here -- not that it
			 * logged and the panel was refused. On Debian that is the
			 * ordinary state: the distribution's dnsmasq runs with its own
			 * configuration and no log-facility, so the panel's figures
			 * have nowhere to come from until DNS is configured through
			 * the panel.
			 *
			 * Reported as a thing to turn on rather than as a fault,
			 * because that is what it is.
			 */
			s.lastErr = fmt.Sprintf(
				"%s does not exist, so dnsmasq has never logged here. It is "+
					"not configured to: set log-facility (and log-queries "+
					"for per-name figures) through the panel's DNS page, "+
					"which writes them and restarts the resolver.",
				s.logPath)
		} else if readErr != nil {
			s.lastErr = fmt.Sprintf(
				"signalled dnsmasq (pid %d) but could not read %s: %v",
				pid, s.logPath, readErr)
		} else {
			s.lastErr = fmt.Sprintf(
				"signalled dnsmasq (pid %d) and nothing was appended to %s "+
					"in %dms. Most often log-facility does not name this "+
					"file, so dnsmasq is logging elsewhere.",
				pid, s.logPath, waited.Milliseconds())
		}
		s.lastRead = dnsmasqstats.Stats{Servers: []dnsmasqstats.Server{}}
		return s.lastRead, s.lastErr
	}

	s.lastRead = dnsmasqstats.Parse(appended)
	s.lastErr = ""
	return s.lastRead, ""
}

// readFrom returns the part of a file after offset.
func readFrom(path string, offset int64) (string, error) {
	/* The error is RETURNED now, not swallowed.
	 *
	 * This returned "" for every failure, which made "dnsmasq wrote
	 * nothing" and "the panel could not open the file" the same answer --
	 * and the caller then reported the first, naming log-facility as the
	 * cause. On one machine that was right and on another it was not, and
	 * neither time did the message let anybody tell which.
	 */
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.Seek(offset, 0); err != nil {
		return "", err
	}
	// Capped: a block is a couple of dozen short lines, and an unbounded
	// read of a file something else might be writing is not worth the
	// risk of a surprise.
	buf := make([]byte, 64*1024)
	n, _ := f.Read(buf)
	return string(buf[:n]), nil
}

/* actorOf carries the caller's identity to the broker.
 *
 * RemoteAddr is the load-bearing field: the commit path predicts whether a
 * candidate configuration would still leave the caller able to reach the
 * panel, and an actor without an address makes that answer "cannot tell",
 * which is allowed through. TestEveryModuleSendsTheCallersAddress exists
 * because that shipped once.
 */
func actorOf(r *http.Request) proto.Actor {
	var id int64
	fmt.Sscanf(r.Header.Get("X-Panel-User-Id"), "%d", &id)
	return proto.Actor{
		User:       r.Header.Get("X-Panel-User"),
		UserID:     id,
		RemoteAddr: r.Header.Get("X-Panel-Remote"),
		RequestID:  r.Header.Get("X-Panel-Request-Id"),
	}
}

func routes(logger *log.Logger, logPath, unboundLog, leaseFile string, brk *broker.Client) http.Handler {
	mux := http.NewServeMux()
	// One reader of the query log for the overview and for today (1.188.0).
	dnsmasqLog := &dnslog.Reader{Path: logPath}
	stats := &statsReader{logPath: logPath, logger: logger}
	/* Unbound's, when it answers (1.201.0): its log and its figures. */
	ub := &unboundView{brk: brk}
	unboundReader := &dnslog.Reader{Path: unboundLog}
	queryLogNow := func() *dnslog.Reader {
		if ub.Active() {
			return unboundReader
		}
		return dnsmasqLog
	}
	sinceNow := func() time.Time {
		if ub.Active() {
			return ub.Since()
		}
		return resolverSince()
	}

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "version": version})
	})

	mux.HandleFunc("GET /overview", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": map[string]string{"code": "forbidden",
					"message": "Your account does not have permission for that.",
					"hint":    "Required permission: " + permRead}})
			return
		}

		got, problem := stats.read()
		ubBlocked := -2
		if ub.Active() {
			got, ubBlocked, problem = ub.Stats()
		}

		/* Leases alongside the statistics, because "how many devices am I
		 * answering for" is the other half of what somebody asks a DNS
		 * page. Read per request: the file is small and changes on every
		 * DHCP event.
		 */
		leaseCount := 0
		if b, err := os.ReadFile(leaseFile); err == nil {
			// ByMAC rather than the raw list: an IPv6-capable device holds
			// several leases and counting rows would report more devices
			// than exist.
			leaseCount = len(dnsmasqleases.ByMAC(dnsmasqleases.Parse(string(b))))
		}

		/* Blocked queries, counted from the query log if it is on.
		 *
		 * dnsmasq does not report this -- blocked answers land in
		 * "answered locally" with cache hits, measured -- so the only
		 * source is the query log, which is off by default because it
		 * writes a line per lookup.
		 *
		 * -1 means "not being counted", which is not the same as zero
		 * blocked and the page must not show them alike: a zero reads as
		 * "the blocklists are doing nothing".
		 */
		/* From the same Reader as /today (1.188.0), which reads only what
		 * the log gained since it last looked. This read the whole log and
		 * copied it on every request -- every ten seconds while the DNS page
		 * was open, and the log runs to 200 MB before it is begun again. The
		 * same test counts the same lines; "not being counted" is still a
		 * log with no question in it, or none. */
		blocked := -1
		if questions, b, err := queryLogNow().Counts(); err == nil && questions > 0 {
			blocked = b
		} else if ubBlocked >= 0 {
			// Unbound counts what it blocked, logged or not: since it started.
			blocked = ubBlocked
		}

		body := map[string]any{
			"blocked":           blocked,
			"queries":           got.Queries(),
			"answered_locally":  got.AnsweredLocally,
			"forwarded":         got.Forwarded,
			"cache_hit_rate":    got.CacheHitRate(),
			"cache_size":        got.CacheSize,
			"cache_insertions":  got.CacheInsertions,
			"evicted_unexpired": got.EvictedUnexpired,
			"servers":           got.Servers,
			"leases":            leaseCount,
			"resolver":          map[bool]string{true: "unbound", false: "dnsmasq"}[ubBlocked != -2],
		}
		if p := ub.Problem(); p != "" {
			body["resolver_problem"] = p
		}
		if problem != "" {
			body["unavailable"] = problem
		}
		writeJSON(w, http.StatusOK, body)
	})

	/* Home's card (1.99.0; internal/homecards): the hit rate, the queries
	 * and the cache, in the card's own shape. */
	mux.HandleFunc("GET /cards", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		out := cards.Reply{Cards: map[string]cards.Card{}}
		if homecards.Wants(r, "dns") {
			got, problem := stats.read()
			if ub.Active() {
				got, _, problem = ub.Stats()
			}
			out.Cards["dns"] = homecards.DNS(got.Queries(), got.CacheHitRate(), got.CacheSize, problem)
		}
		writeJSON(w, http.StatusOK, out)
	})

	/* The settings: read, and change through commit-confirm.
	 *
	 * Changing them needs a permission of its own. Somebody who should
	 * see what the resolver is answering is not necessarily somebody who
	 * should re-address the network, and a mistake here stops every
	 * client getting a lease.
	 */
	mux.HandleFunc("GET /settings", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		if brk == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"unavailable": "no broker connection"})
			return
		}
		actor := actorOf(r)
		var model, pending map[string]any
		if err := brk.Call(r.Context(), "dns.conf.model", map[string]any{}, actor, &model); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"unavailable": err.Error()})
			return
		}
		/* The default alongside, so a page with no stored model has
		 * something to show rather than an empty form -- and so "restore
		 * the defaults" needs no second request. */
		var def map[string]any
		brk.Call(r.Context(), "dns.conf.default", map[string]any{}, actor, &def)
		brk.Call(r.Context(), "dns.conf.pending", map[string]any{}, actor, &pending)
		writeJSON(w, http.StatusOK, map[string]any{
			"model":    model["model"],
			"defaults": def["model"],
			"pending":  pending["pending"],
			// Whether panel.conf names a LAN interface at all. Not a
			// property of the settings -- a property of the machine the
			// settings are for -- but this is the response the page that
			// needs to say so already reads.
			"no_lan": model["no_lan"],
		})
	})

	/* Starting the resolver, from the page that reports it stopped.
	 * Until 1.31.2 the page said "dnsmasq is not running" and offered
	 * nothing. */
	mux.HandleFunc("POST /service/restart", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "dns.service.restart")
	})

	/* Encrypted DNS (1.127.0): whether it is installed, on, and answering;
	 * and installing it, a job. Switching it on is the settings'. */
	mux.HandleFunc("GET /encrypted", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		forward(w, r, brk, logger, "dns.encrypted.status")
	})
	mux.HandleFunc("POST /encrypted/install", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "dns.encrypted.install")
	})

	/* Today (1.158.0; today.go): asked and blocked since the log began,
	 * by name and by device. */
	mux.HandleFunc("GET /today", func(w http.ResponseWriter, r *http.Request) {
		handleToday(queryLogNow(), leaseFile, sinceNow)(w, r)
	})

	/* Lookups logged for today only, from now on, or not (1.158.0,
	 * decision 255): the page's two choices and "Stop logging". For who
	 * may change the settings: a record of every name every device asks
	 * for is the panel's to keep only when somebody who may chose it. */
	mux.HandleFunc("POST /querylog", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "dns.querylog.set")
	})

	mux.HandleFunc("POST /settings/render", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "dns.conf.render")
	})

	mux.HandleFunc("POST /settings/apply", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		/* Check and commit in one call, so the page does not have to know
		 * that installing a configuration is two broker steps. The verbs
		 * do the work; this is a proxy, not a second implementation. */
		if brk == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"error": map[string]string{"code": "no_broker",
					"message": "The privileged helper is not running."}})
			return
		}
		var a struct {
			Body  string          `json:"body"`
			Model json.RawMessage `json:"model"`
			Note  string          `json:"note"`
		}
		if err := json.NewDecoder(r.Body).Decode(&a); err != nil || a.Body == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": map[string]string{"code": "bad_request",
					"message": "Expected a rendered configuration."}})
			return
		}
		actor := actorOf(r)

		var checked map[string]any
		/* The model as well as the body: the broker checks and installs
		 * what the MODEL renders to, never the text (1.92.1). */
		if err := brk.Call(r.Context(), "dns.conf.check",
			map[string]any{"body": a.Body, "model": a.Model}, actor, &checked); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
			return
		}
		if ok, _ := checked["ok"].(bool); !ok {
			out, _ := checked["output"].(string)
			writeJSON(w, http.StatusOK, map[string]any{
				"error": "dnsmasq rejected the configuration: " + out})
			return
		}

		var out map[string]any
		if err := brk.Call(r.Context(), "dns.conf.commit",
			map[string]any{"body": a.Body, "model": a.Model, "note": a.Note},
			actor, &out); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, out)
	})

	// The shell's confirm/rollback band polls this for every subject in
	// PENDING_SUBJECTS.
	mux.HandleFunc("GET /pending", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permRead) {
			deny(w, permRead)
			return
		}
		if brk == nil {
			writeJSON(w, http.StatusOK, map[string]any{"pending": nil})
			return
		}
		var out map[string]any
		if err := brk.Call(r.Context(), "dns.conf.pending", map[string]any{}, actorOf(r), &out); err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"pending": nil})
			return
		}
		writeJSON(w, http.StatusOK, out)
	})

	/* Confirm and roll back, which the band at the top of every page
	 * posts to.
	 *
	 * These were missing from this module and from two others, while
	 * /pending was present -- so the band appeared, counted down to a
	 * number it could not refresh, and neither button did anything. The
	 * commit had happened; the model is only written on confirm, so the
	 * page went on reporting nothing was configured while the change was
	 * live. Reported after a real VPN commit hung at 7.
	 *
	 * A subject in PENDING_SUBJECTS needs all three, and there is now a
	 * check that says so.
	 */
	mux.HandleFunc("POST /confirm", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "dns.conf.confirm")
	})

	/* Holding an unconfirmed change longer, for somebody still
	 * checking. The ceiling is enforced in the CommitManager and
	 * anchored to the commit, so this cannot be used to keep a bad
	 * change live indefinitely. */
	mux.HandleFunc("POST /extend", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "dns.conf.extend")
	})

	mux.HandleFunc("POST /rollback", func(w http.ResponseWriter, r *http.Request) {
		if !allowed(r, permWrite) {
			deny(w, permWrite)
			return
		}
		forward(w, r, brk, logger, "dns.conf.rollback")
	})

	return mux
}

const permWrite = "dns.conf.write"

func deny(w http.ResponseWriter, perm string) {
	writeJSON(w, http.StatusForbidden, map[string]any{
		"error": map[string]string{
			"code":    "forbidden",
			"message": "Your account does not have permission for that.",
			"hint":    "Required permission: " + perm,
		},
	})
}

// forward passes the request body straight to a verb. The broker validates
// every verb's arguments; a second copy of those rules here would be a
// second thing to keep in step.
func forward(w http.ResponseWriter, r *http.Request, brk *broker.Client,
	logger *log.Logger, verb string) {
	if brk == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": map[string]string{"code": "no_broker",
				"message": "The privileged helper is not running."}})
		return
	}
	/* No body is no arguments (1.127.2): a GET has none, and the status
	 * of encrypted DNS was refused with "Expected a JSON object" every ten
	 * seconds on the operator's router -- so the settings never learned it
	 * was installed, and offered to install it again. */
	args := json.RawMessage("{}")
	if r.Method != http.MethodGet && r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&args); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": map[string]string{"code": "bad_request",
					"message": "Expected a JSON object."}})
			return
		}
	}
	var out map[string]any
	if err := brk.Call(r.Context(), verb, args, actorOf(r), &out); err != nil {
		logger.Printf("%s: %v", verb, err)
		writeJSON(w, http.StatusOK, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

/* applySandbox restricts this daemon to what it reads, and to one
 * capability.
 *
 * CAP_KILL, and only that. This daemon signals dnsmasq -- SIGUSR1 for the
 * statistics, SIGHUP to make it re-read the blocklists -- and dnsmasq is a
 * process it does not own, which is precisely what CAP_KILL is for.
 *
 * Everything else root could do is dropped: it cannot load a kernel
 * module, mount anything, or bypass file permissions. That last one
 * matters here because dnsmasq's settings (/etc/dnsmasq.d/panel.conf) are root-owned and this daemon has
 * no business reading it -- the broker owns that file and this one asks
 * the broker.
 */
func applySandbox(logger *log.Logger, socketPath, logPath string) {
	for _, p := range []struct{ path, perms string }{
		// The log dnsmasq writes its statistics into, and the directory,
		// because rotation replaces the file underneath.
		{filepath.Dir(logPath), "r"},
		// /proc, to find which dnsmasq process is the parent -- signalling
		// a child does nothing, silently.
		{"/proc", "r"},
		{"/var/lib/misc", "r"},
		{filepath.Dir(socketPath), "rwc"},
		{"/run/panel", "rwc"},
	} {
		if err := sandbox.Unveil(p.path, p.perms); err != nil {
			logger.Printf("WARNING: sandbox %s: %v", p.path, err)
		}
	}
	if err := sandbox.UnveilBlock(); err != nil {
		logger.Printf("WARNING: could not apply the sandbox: %v", err)
		return
	}
	if err := sandbox.DropTo(sandbox.CapKill); err != nil {
		logger.Printf("WARNING: could not drop capabilities: %v", err)
	}
	logger.Printf("sandbox: %s", sandbox.Applied())
}
