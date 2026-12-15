/* Package certify is `panelctl certify <app>` (1.109.0; design/appliances.md,
 * decision 73): it runs one app from the catalogue exactly as its unit
 * would -- the same podman arguments, package apps' RunArgs -- on this
 * machine, looks at what it does, and writes a report. The operator runs
 * it on the Pi (arm64) and the VM (amd64); a report that passed ships in
 * the release, and the app is offered on that architecture.
 *
 * What it looks at:
 *
 *   - its image is for this machine's architecture;
 *   - it starts and answers its health check;
 *   - nothing in it runs as root, or has a capability, or can gain one;
 *   - it listens on no port its recipe does not declare;
 *   - it starts again after being stopped, with what it wrote the first time.
 *
 * It runs as `nobody` in folders of its own under /srv, removed after:
 * nothing of an installed app is touched, and certify refuses to start
 * while one of the app's ports is in use. */
package certify

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"panel/internal/apps"
)

// Config is where and how it runs. Zero values are the real ones.
type Config struct {
	Podman  string        // podman
	Account string        // nobody
	Base    string        // /srv: its folders go in a directory made here
	Proc    string        // /proc
	Wait    time.Duration // for the health check: five minutes
	Settle  time.Duration // after it answers, before its ports are read: 20 seconds
	Stop    int           // seconds podman stop waits before killing: 30
	Panel   string        // the panel's version, for the report
	OS      string        // /etc/os-release, for the report
	Logf    func(format string, args ...any)
}

func (c *Config) defaults() {
	def := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
	}
	def(&c.Podman, "podman")
	def(&c.Account, "nobody")
	def(&c.Base, "/srv")
	def(&c.Proc, "/proc")
	def(&c.OS, "/etc/os-release")
	if c.Wait == 0 {
		c.Wait = 5 * time.Minute
	}
	if c.Settle == 0 {
		c.Settle = 20 * time.Second
	}
	if c.Stop == 0 {
		c.Stop = 30
	}
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
}

type run struct {
	cfg  Config
	a    apps.App
	name string
	args []string
	rep  apps.Report
}

func (r *run) podman(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, r.cfg.Podman, args...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (r *run) check(name string, ok bool, detail string) {
	r.rep.Checks = append(r.rep.Checks, apps.Check{Name: name, OK: ok, Detail: detail})
	mark := "ok  "
	if !ok {
		mark = "FAIL"
	}
	if detail != "" {
		r.cfg.Logf("%s %s: %s", mark, name, detail)
	} else {
		r.cfg.Logf("%s %s", mark, name)
	}
}

// portsFree says which of its ports something on this machine already has.
func portsFree(a apps.App) error {
	for _, p := range a.Ports {
		addr := ":" + strconv.Itoa(p.Port)
		if p.Proto == "udp" {
			c, err := net.ListenPacket("udp", addr)
			if err != nil {
				return fmt.Errorf("udp port %d is in use", p.Port)
			}
			c.Close()
			continue
		}
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("tcp port %d is in use", p.Port)
		}
		l.Close()
	}
	return nil
}

/* Run certifies one app. The error is for a run that could not be made at
 * all; an app that fails a check is a report with Passed false. */
func Run(ctx context.Context, a apps.App, cfg Config) (apps.Report, error) {
	cfg.defaults()
	r := &run{cfg: cfg, a: a, name: "panel-certify-" + a.ID}
	r.rep = apps.Report{App: a.ID, Version: a.Version, Digest: a.Digest, Arch: runtime.GOARCH,
		Panel: cfg.Panel, At: time.Now().UTC().Truncate(time.Second)}
	if err := a.Validate(); err != nil {
		return r.rep, err
	}
	if err := portsFree(a); err != nil {
		return r.rep, fmt.Errorf("%v: stop what uses it -- %s, if it is installed -- and certify again", err, a.Name)
	}
	v, err := r.podman(ctx, "version", "--format", "{{.Client.Version}}")
	if err != nil {
		return r.rep, fmt.Errorf("podman: %s", firstLine(v, err))
	}
	r.rep.Podman = v
	r.rep.OS = prettyName(cfg.OS)

	u, err := user.Lookup(cfg.Account)
	if err != nil {
		return r.rep, err
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)

	// The image: pulled by its digest, unless it is here.
	if _, err := r.podman(ctx, "image", "exists", a.Ref()); err != nil {
		cfg.Logf("downloading %s %s", a.Name, a.Version)
		if out, err := r.podman(ctx, "pull", "-q", a.Ref()); err != nil {
			return r.rep, fmt.Errorf("downloading %s: %s", a.Ref(), lastLine(out, err))
		}
	}
	info, err := r.podman(ctx, "image", "inspect", "--format", "{{.Architecture}} {{.Id}}", a.Ref())
	if err != nil {
		return r.rep, fmt.Errorf("podman image inspect: %s", firstLine(info, err))
	}
	arch, id, _ := strings.Cut(info, " ")
	r.rep.Image = id
	r.check("Its image is for this machine", arch == runtime.GOARCH,
		fmt.Sprintf("%s, image %s", arch, short(id)))

	// Its folders, under /srv as an installed app's would be; removed after.
	base, err := os.MkdirTemp(cfg.Base, "panel-certify-")
	if err != nil {
		return r.rep, err
	}
	defer os.RemoveAll(base)
	os.Chmod(base, 0o755)
	data := filepath.Join(base, "data")
	for _, d := range append([]string{""}, dirNames(a)...) {
		p := filepath.Join(data, a.ID, d)
		if err := os.MkdirAll(p, 0o750); err != nil {
			return r.rep, err
		}
		owner := uid
		if d == "" {
			owner = 0
		}
		os.Chown(p, owner, gid)
		os.Chmod(p, 0o750)
	}
	os.Chmod(data, 0o755)
	// Its first settings, as an install writes them (1.128.1).
	if _, err := a.WriteFirstFiles(filepath.Join(data, a.ID), uid, gid); err != nil {
		return r.rep, err
	}
	folders := map[string]string{}
	for _, f := range a.Folders {
		p := filepath.Join(base, f.ID)
		if err := os.MkdirAll(p, 0o755); err != nil {
			return r.rep, err
		}
		if f.Write {
			os.Chown(p, uid, gid)
		} else {
			os.WriteFile(filepath.Join(p, "sample.txt"), []byte("certify\n"), 0o644)
		}
		folders[f.ID] = p
	}
	/* With the graphics chip where the machine has one and the app takes
	 * it (1.126.0): run as its unit would run it. */
	var gpu *apps.GPUDevice
	if a.GPU {
		gpu = apps.FindGPU("/dev")
	}
	/* Under the profile its unit would name (1.192.1): certified as it runs. */
	profile, err := apps.EnsureAppArmor(ctx, "/sys", apps.AppArmorFile, "apparmor_parser")
	if err != nil {
		return r.rep, err
	}
	args, err := a.RunArgs(apps.UnitParams{DataRoot: data, Folders: folders, UID: uid, GID: gid, GPU: gpu, AppArmor: profile}, r.name)
	if err != nil {
		return r.rep, err
	}
	/* Without --rm (1.189.2): an app that dies at its start is gone with
	 * its log before the log is read, and the report said "no such
	 * container" where Plex had said "already running". Removed here at
	 * the end instead (below); --replace makes the next start's way. */
	r.args = []string{"run"}
	for _, x := range args {
		if x != "--rm" {
			r.args = append(r.args, x)
		}
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		r.podman(cctx, "rm", "-f", "--ignore", "-t", "10", r.name)
	}()

	// First start.
	cfg.Logf("starting %s as %s", a.Name, cfg.Account)
	started := r.start(ctx)
	r.check("It starts and answers its health check", started == "", started)
	if started == "" {
		settle(ctx, cfg.Settle)
	}
	pids := r.pids(ctx)
	procs := r.processes(pids)
	found := newPorts()
	r.listening(pids, found)

	appData := a.DataDir(apps.UnitParams{DataRoot: data})
	// Stopped and started again, with what it wrote the first time.
	cfg.Logf("stopping it and starting it again")
	running := false
	if out, err := r.podman(ctx, "stop", "-t", strconv.Itoa(cfg.Stop), r.name); err != nil {
		r.check("It starts again after being stopped", false, "podman stop: "+firstLine(out, err))
	} else {
		clearStale(a, appData, uid, gid)
		again := r.start(ctx)
		running = again == ""
		r.check("It starts again after being stopped", again == "", again)
		if again == "" {
			// Looked at again: what it runs and opens later may differ (review, 1.109.0).
			settle(ctx, cfg.Settle)
			pids := r.pids(ctx)
			procs = procs.and(r.processes(pids))
			r.listening(pids, found)
		}
	}
	/* Killed and started again (1.189.2): as a power cut leaves it, or a
	 * reboot that does not wait. Plex, stopped so, would not start again
	 * ("already running", its PID file left) and nothing had ever tried it.
	 * What the unit does before every start is done first, as it would be:
	 * its StaleFiles cleared. */
	if running {
		cfg.Logf("killing it and starting it again")
		if out, err := r.podman(ctx, "kill", "-s", "KILL", r.name); err != nil {
			r.check("It starts again after being killed", false, "podman kill: "+firstLine(out, err))
		} else {
			r.podman(ctx, "wait", r.name)
			clearStale(a, appData, uid, gid)
			again := r.start(ctx)
			r.check("It starts again after being killed", again == "", again)
		}
	}
	procs.record(r)
	found.record(r)
	if ctx.Err() != nil {
		return r.rep, errors.New("certify was stopped before it finished; no report was written")
	}

	r.rep.Passed = true
	for _, c := range r.rep.Checks {
		r.rep.Passed = r.rep.Passed && c.OK
	}
	return r.rep, nil
}

// settle waits, unless it is stopped.
func settle(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func dirNames(a apps.App) []string {
	var out []string
	for _, d := range a.Dirs {
		out = append(out, d.Name)
	}
	return out
}

func short(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

/* start runs it and waits for its health check: "" when it answers, or
 * what went wrong, with the last thing it said. */
func (r *run) start(ctx context.Context) string {
	if out, err := r.podman(ctx, r.args...); err != nil {
		return "podman run: " + lastLine(out, err)
	}
	url, client := apps.HealthClient(r.a)
	deadline := time.Now().Add(r.cfg.Wait)
	for time.Now().Before(deadline) {
		if resp, err := client.Get(url); err == nil {
			resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return ""
			}
		}
		if st, _ := r.podman(ctx, "inspect", "--format", "{{.State.Running}}", r.name); st != "true" {
			logs, _ := r.podman(ctx, "logs", "--tail", "5", r.name)
			return "it stopped: " + lastLine(logs, nil)
		}
		select {
		case <-ctx.Done():
			return ctx.Err().Error()
		case <-time.After(time.Second):
		}
	}
	logs, _ := r.podman(ctx, "logs", "--tail", "5", r.name)
	return fmt.Sprintf("%s did not answer in %s: %s", url, r.cfg.Wait, lastLine(logs, nil))
}

// pids are its processes, as the host numbers them.
func (r *run) pids(ctx context.Context) []int {
	var pids []int
	for _, name := range []string{r.name} {
		out, err := r.podman(ctx, "top", name, "hpid")
		if err != nil {
			return nil
		}
		for _, line := range strings.Split(out, "\n")[1:] {
			if n, err := strconv.Atoi(strings.TrimSpace(line)); err == nil {
				pids = append(pids, n)
			}
		}
	}
	return pids
}

// status is a process's /proc/<pid>/status, by field.
func (r *run) status(pid int) map[string]string {
	f, err := os.Open(filepath.Join(r.cfg.Proc, strconv.Itoa(pid), "status"))
	if err != nil {
		return nil
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), ":"); ok {
			out[k] = strings.TrimSpace(v)
		}
	}
	return out
}

// procs is what processes found, over both starts.
type procs struct {
	root, caps []string
	uids       map[string]bool
	n          int
	none       bool
}

func (p procs) and(q procs) procs {
	out := procs{root: append(p.root, q.root...), caps: append(p.caps, q.caps...),
		uids: map[string]bool{}, n: max(p.n, q.n), none: p.none || q.none}
	for k := range p.uids {
		out.uids[k] = true
	}
	for k := range q.uids {
		out.uids[k] = true
	}
	return out
}

func (p procs) record(r *run) {
	if p.none {
		r.check("Nothing in it runs as root", false, "its processes could not be found")
		r.check("It has no capabilities and cannot gain any", false, "its processes could not be found")
		return
	}
	var ids []string
	for id := range p.uids {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	detail := fmt.Sprintf("%d process(es), as uid %s", p.n, strings.Join(ids, ", "))
	if len(p.root) > 0 {
		detail = "as root: " + strings.Join(dedupe(p.root), ", ")
	}
	r.check("Nothing in it runs as root", len(p.root) == 0, detail)
	r.check("It has no capabilities and cannot gain any", len(p.caps) == 0, strings.Join(dedupe(p.caps), "; "))
}

/* processes looks at every process in it: no root, not in any of its
 * ids, and no capability, now or to be had. */
func (r *run) processes(pids []int) procs {
	p := procs{uids: map[string]bool{}, n: len(pids), none: len(pids) == 0}
	for _, pid := range pids {
		st := r.status(pid)
		if st == nil {
			continue // gone meanwhile
		}
		// Its supplementary groups too (review, 1.109.0): root's group is root enough.
		for _, k := range []string{"Uid", "Gid", "Groups"} {
			for _, id := range strings.Fields(st[k]) {
				if id == "0" {
					p.root = append(p.root, fmt.Sprintf("%d (%s)", pid, st["Name"]))
				}
			}
		}
		p.uids[strings.Fields(st["Uid"] + " ?")[0]] = true
		for _, k := range []string{"CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"} {
			if v := st[k]; v != "" && strings.Trim(v, "0") != "" {
				p.caps = append(p.caps, fmt.Sprintf("%s has %s %s", st["Name"], k, v))
			}
		}
		if st["NoNewPrivs"] != "1" {
			p.caps = append(p.caps, fmt.Sprintf("%s can gain privileges (NoNewPrivs %s)", st["Name"], st["NoNewPrivs"]))
		}
	}
	return p
}

func dedupe(xs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// sock is one socket it has bound.
type sock struct {
	proto    string
	port     int
	loopback bool
	// sending is an unconnected UDP socket on a port the kernel chose.
	sending bool
}

// ports is what listening found, over both starts.
type ports struct {
	extra, local, seen, sending, closed map[string]bool
	none                                bool
}

func newPorts() ports {
	return ports{extra: map[string]bool{}, local: map[string]bool{}, seen: map[string]bool{}, sending: map[string]bool{}, closed: map[string]bool{}}
}

func sorted(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (p ports) record(r *run) {
	if p.none {
		r.check("It listens only on the ports its recipe opens", false, "its processes could not be found")
		return
	}
	detail := "on " + strings.Join(sorted(p.seen), ", ")
	if len(p.seen) == 0 {
		detail = "on none of them"
	}
	if len(p.local) > 0 {
		detail += "; on this machine only (loopback): " + strings.Join(sorted(p.local), ", ")
	}
	if len(p.closed) > 0 {
		detail += "; closed to the network, as its recipe says: " + strings.Join(sorted(p.closed), ", ")
	}
	if len(p.sending) > 0 {
		detail += "; sending from ports the kernel chose: " + strings.Join(sorted(p.sending), ", ")
	}
	if len(p.extra) > 0 {
		detail = "also on " + strings.Join(sorted(p.extra), ", ") + ", which its recipe does not open; " + detail
	}
	r.check("It listens only on the ports its recipe opens", len(p.extra) == 0, detail)
}

/* listening reads the ports it listens on, against its recipe: a TCP
 * socket listening, or a UDP socket bound and not connected. One on a
 * loopback address cannot be reached from the network, and is only
 * noted; so is an unconnected UDP socket on a port the kernel chose
 * (review, 1.109.0) -- Syncthing's LAN announcements go out from one,
 * a new port each start, and nothing is sent to it that it did not ask
 * for. */
func (r *run) listening(pids []int, into ports) {
	inodes := map[string]bool{}
	for _, pid := range pids {
		fds, _ := os.ReadDir(filepath.Join(r.cfg.Proc, strconv.Itoa(pid), "fd"))
		for _, fd := range fds {
			l, err := os.Readlink(filepath.Join(r.cfg.Proc, strconv.Itoa(pid), "fd", fd.Name()))
			if err == nil && strings.HasPrefix(l, "socket:[") {
				inodes[strings.TrimSuffix(strings.TrimPrefix(l, "socket:["), "]")] = true
			}
		}
	}
	if len(pids) == 0 {
		into.none = true
		return
	}
	declared := map[string]bool{}
	for _, p := range r.a.Ports {
		declared[p.Proto+"/"+strconv.Itoa(p.Port)] = true
	}
	/* Ports its recipe says it listens on and the firewall keeps closed
	 * (1.128.3): a fixed one, or (port 0) a UDP one the kernel picked,
	 * on whatever address. */
	closed, closedAny := map[string]bool{}, false
	for _, c := range r.a.ClosedPorts {
		if c.Port == 0 {
			closedAny = true
			continue
		}
		closed[c.Proto+"/"+strconv.Itoa(c.Port)] = true
	}
	lo, hi := r.ephemeral()
	for _, s := range r.sockets(pids[0], inodes) {
		key := s.proto + "/" + strconv.Itoa(s.port)
		switch {
		case declared[key]:
			into.seen[key] = true
		case closed[key]:
			into.closed[key] = true
		case s.loopback:
			into.local[key] = true
		case s.sending:
			into.sending[key] = true
		case closedAny && s.proto == "udp" && s.port >= lo && s.port <= hi:
			into.closed[key] = true
		default:
			into.extra[key] = true
		}
	}
}

/* ephemeral is the ports the kernel hands out to a socket bound to port
 * 0: /proc/sys/net/ipv4/ip_local_port_range. */
func (r *run) ephemeral() (int, int) {
	b, err := os.ReadFile(filepath.Join(r.cfg.Proc, "sys", "net", "ipv4", "ip_local_port_range"))
	if err == nil {
		f := strings.Fields(string(b))
		if len(f) == 2 {
			lo, err1 := strconv.Atoi(f[0])
			hi, err2 := strconv.Atoi(f[1])
			if err1 == nil && err2 == nil {
				return lo, hi
			}
		}
	}
	return 32768, 60999 // Linux's own
}

// sockets reads the sockets with these inodes from pid's network's tables.
func (r *run) sockets(pid int, inodes map[string]bool) []sock {
	var out []sock
	lo, hi := r.ephemeral()
	for _, t := range []struct{ file, proto string }{
		{"tcp", "tcp"}, {"tcp6", "tcp"}, {"udp", "udp"}, {"udp6", "udp"},
	} {
		f, err := os.Open(filepath.Join(r.cfg.Proc, strconv.Itoa(pid), "net", t.file))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Scan() // the header
		for sc.Scan() {
			fs := strings.Fields(sc.Text())
			if len(fs) < 10 || !inodes[fs[9]] {
				continue
			}
			laddr, lport, _ := strings.Cut(fs[1], ":")
			_, rport, _ := strings.Cut(fs[2], ":")
			state := fs[3]
			port, err := strconv.ParseInt(lport, 16, 32)
			if err != nil || port == 0 {
				continue
			}
			if t.proto == "tcp" && state != "0A" { // LISTEN
				continue
			}
			if t.proto == "udp" && rport != "0000" { // connected: not listening
				continue
			}
			sending := t.proto == "udp" && int(port) >= lo && int(port) <= hi && unspecifiedHex(laddr)
			out = append(out, sock{proto: t.proto, port: int(port), loopback: loopbackHex(laddr), sending: sending})
		}
		f.Close()
	}
	return out
}

/* loopbackHex is whether /proc/net's address is a loopback one: 127.x.y.z
 * (little-endian: 0100007F is 127.0.0.1), ::1, or 127.x.y.z mapped into
 * IPv6 (::ffff:127.0.0.1). */
func loopbackHex(a string) bool {
	switch {
	case len(a) == 8:
		return strings.HasSuffix(a, "7F")
	case a == "00000000000000000000000001000000":
		return true
	case len(a) == 32 && strings.HasPrefix(a, "0000000000000000FFFF0000"):
		return strings.HasSuffix(a, "7F")
	}
	return false
}

// unspecifiedHex is whether /proc/net's address is 0.0.0.0 or ::.
func unspecifiedHex(a string) bool { return strings.Trim(a, "0") == "" }

func prettyName(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

func firstLine(out string, err error) string {
	if out = strings.TrimSpace(out); out != "" {
		return strings.SplitN(out, "\n", 2)[0]
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

func lastLine(out string, err error) string {
	if out = strings.TrimSpace(out); out != "" {
		return out[strings.LastIndexByte(out, '\n')+1:]
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

// ErrNotRoot is certify run by someone who cannot run rootful podman.
var ErrNotRoot = errors.New("certify runs the app as the panel would, with rootful podman: run it as root")

/* clearStale does what the unit does before every start (1.189.2): the
 * app's StaleFiles removed, with the unit's own line (apps.StaleClear). */
func clearStale(a apps.App, data string, uid, gid int) {
	for _, sf := range a.StaleFiles {
		full := filepath.Join(data, sf.Dir, sf.Path)
		exec.Command("/bin/sh", "-c", apps.StaleClear, "panel-stale", filepath.Dir(full), filepath.Base(full),
			strconv.Itoa(uid), strconv.Itoa(gid)).Run()
	}
}
