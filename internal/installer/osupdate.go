package installer

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

/* Debian's own updates (1.129.0; design/appliances.md, decisions 167 and
 * 168): what the machine's apt sources offer for the packages it has --
 * on Debian stable, security fixes and the point releases, never a new
 * version of anything -- installed by the panel each night unless the
 * person has switched that off, and whether a restart is needed after.
 * The panel never restarts the machine itself; it says so and asks.
 *
 * Here because it needs root and apt: the broker asks over the wire, as a
 * job of its own, so it never runs beside a module's install (one job at
 * a time, and l.mu).
 *
 * Not under policy-rc.d: a security fix to a service is meant to restart
 * it, which is what Debian's maintainer scripts do. A hold an interrupted
 * module install left is removed first, so it cannot keep them from it. */

// OSConfig is where the machine's kernel and processes are read.
type OSConfig struct {
	Proc string // /proc
	Boot string // /boot
}

func (c *OSConfig) defaults() {
	if c.Proc == "" {
		c.Proc = "/proc"
	}
	if c.Boot == "" {
		c.Boot = "/boot"
	}
}

// OSPackage is one package an update changed: From is "" for a new one
// (a new kernel's), To is "" for one taken away (an old kernel's).
type OSPackage struct {
	Name string `json:"name"`
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
}

// OSRestart is whether the machine needs a restart to run what is installed.
type OSRestart struct {
	Needed bool `json:"needed"`
	// Kernel is a newer kernel than the one running, which only a restart starts.
	Kernel  string `json:"kernel,omitempty"`
	Running string `json:"running,omitempty"`
	// Programs are still running an old copy of a library an update replaced.
	Programs []string `json:"programs,omitempty"`
}

// OSResult is what an OS job did and found.
type OSResult struct {
	Installed []OSPackage `json:"installed,omitempty"`
	Removed   []OSPackage `json:"removed,omitempty"`
	Restart   OSRestart   `json:"restart"`
}

// OSOps are the OS jobs: install the updates, or only look at whether a restart is needed.
var OSOps = []string{"install", "check"}

func checkOSOp(op string) error {
	for _, o := range OSOps {
		if o == op {
			return nil
		}
	}
	return fmt.Errorf("the installer does not %q Debian's updates", op)
}

/* upgradeArgs is the one upgrade there is: what the sources offer for the
 * packages installed, with new packages an update needs (a new kernel's,
 * whose name carries its version) and nothing removed by it; the
 * machine's own changes to configuration files kept. */
func upgradeArgs(simulate bool) []string {
	first := "-y"
	if simulate {
		first = "-s"
	}
	return []string{first, "upgrade", "--with-new-pkgs",
		"-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold"}
}

// OS installs Debian's updates ("install") or only looks at whether a restart is needed ("check").
func (l *Local) OS(ctx context.Context, op string, progress func(string)) (OSResult, string, error) {
	if err := checkOSOp(op); err != nil {
		return OSResult{}, err.Error(), err
	}
	say := func(s string) {
		if progress != nil {
			progress(s)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var res OSResult
	if op == "install" {
		if l.ReleaseServices() {
			say("Removed the hold on services an interrupted module install left")
		}
		say("Reading Debian's lists")
		if out, err := l.apt(ctx, aptSource{}, progress, "update"); err != nil {
			return res, out, fmt.Errorf("Debian's lists could not be read: %s", lastLines(out, err))
		}
		plan, err := l.apt(ctx, aptSource{}, nil, upgradeArgs(true)...)
		if err != nil {
			return res, plan, fmt.Errorf("apt could not plan the updates: %s", lastLines(plan, err))
		}
		res.Installed = parseInst(plan)
		if len(res.Installed) > 0 {
			say(fmt.Sprintf("Installing %d updates", len(res.Installed)))
			if out, err := l.apt(ctx, aptSource{}, progress, upgradeArgs(false)...); err != nil {
				return res, out, fmt.Errorf("the updates did not all install: %s", lastLines(out, err))
			}
			/* Old kernels, and only those: apt's own rule keeps the one
			 * running and the newest two (apt-auto-removal); without this a
			 * small card fills with one more each month. Nothing else apt
			 * would call unneeded is touched. */
			if old := l.oldKernels(ctx); len(old) > 0 {
				names := make([]string, len(old))
				for i, p := range old {
					names[i] = p.Name
				}
				say("Removing old kernels")
				if out, err := l.apt(ctx, aptSource{}, progress, append([]string{"-y", "remove", "--purge", "--"}, names...)...); err != nil {
					say("Old kernels could not be removed: " + lastLines(out, err))
				} else {
					res.Removed = old
				}
			}
		}
	}
	res.Restart = l.restartNeeded()
	return res, summary(res), nil
}

// instRE is apt-get -s's line for a package it would install: name, [old], (new ...).
var instRE = regexp.MustCompile(`^Inst (\S+)(?: \[([^\]]+)\])? \((\S+)`)

func parseInst(out string) []OSPackage {
	var pkgs []OSPackage
	for _, line := range strings.Split(out, "\n") {
		if m := instRE.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			pkgs = append(pkgs, OSPackage{Name: m[1], From: m[2], To: m[3]})
		}
	}
	return pkgs
}

var remvRE = regexp.MustCompile(`^Remv (\S+)(?: \[([^\]]+)\])?`)

// kernelPkgRE is a versioned kernel package, the only kind removed here.
var kernelPkgRE = regexp.MustCompile(`^linux-(image|headers|modules)-[0-9]`)

/* oldKernels is the versioned kernel packages apt would remove as no
 * longer needed, and never the running one's. */
func (l *Local) oldKernels(ctx context.Context) []OSPackage {
	out, err := l.apt(ctx, aptSource{}, nil, "-s", "autoremove")
	if err != nil {
		return nil
	}
	running := l.runningKernel()
	var old []OSPackage
	for _, line := range strings.Split(out, "\n") {
		m := remvRE.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil || !kernelPkgRE.MatchString(m[1]) || (running != "" && strings.Contains(m[1], running)) {
			continue
		}
		old = append(old, OSPackage{Name: m[1], From: m[2]})
	}
	return old
}

func (l *Local) runningKernel() string {
	b, err := os.ReadFile(filepath.Join(l.cfg.OS.Proc, "sys", "kernel", "osrelease"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

/* restartNeeded: a kernel newer than the running one installed in /boot,
 * or programs still running a library file an update replaced (a mapping
 * whose file was deleted). Read, never acted on. */
func (l *Local) restartNeeded() OSRestart {
	r := OSRestart{Running: l.runningKernel()}
	if newest := newestKernel(l.cfg.OS.Boot, r.Running); newest != "" && r.Running != "" && compareKernel(newest, r.Running) > 0 {
		r.Kernel = newest
	}
	r.Programs = programsOnOldLibraries(l.cfg.OS.Proc)
	r.Needed = r.Kernel != "" || len(r.Programs) > 0
	return r
}

/* newestKernel is the newest release in boot's vmlinuz-<release> files of
 * the running kernel's flavour (1.141.1): Raspberry Pi OS installs the
 * Pi 4's (-rpi-v8) and the Pi 5's (-rpi-2712) side by side, and only the
 * one the machine boots is the one a restart would start. With no running
 * kernel known, every one. */
func newestKernel(boot, running string) string {
	files, _ := filepath.Glob(filepath.Join(boot, "vmlinuz-*"))
	_, want := splitKernel(running)
	newest := ""
	for _, f := range files {
		rel := strings.TrimPrefix(filepath.Base(f), "vmlinuz-")
		if _, fl := splitKernel(rel); running != "" && fl != want {
			continue
		}
		if newest == "" || compareKernel(rel, newest) > 0 {
			newest = rel
		}
	}
	return newest
}

/* compareKernel orders kernel releases by their numbers, in turn:
 * 6.12.57+deb13-amd64 after 6.12.48+deb13-amd64, 6.12.9 before 6.12.10;
 * the flavour's own digits ("2712", "v8") are not part of it. */
func compareKernel(a, b string) int {
	va, _ := splitKernel(a)
	vb, _ := splitKernel(b)
	na, nb := numbers(va), numbers(vb)
	for i := 0; i < len(na) && i < len(nb); i++ {
		if na[i] != nb[i] {
			if na[i] > nb[i] {
				return 1
			}
			return -1
		}
	}
	switch {
	case len(na) > len(nb):
		return 1
	case len(na) < len(nb):
		return -1
	}
	return strings.Compare(a, b)
}

/* splitKernel is a release's version and its flavour: the first "-part"
 * and any all-digit ones after it (Debian's older ABI number, "6.1.0-18")
 * are the version, the rest the flavour -- "amd64", "rt-amd64",
 * "rpi-v8", "rpi-2712". (Was: the last part when it had a letter, which
 * read "rpi-2712"'s 2712 as a version number, so the Pi 5's kernel was
 * always newer than a Pi 4's running one.) */
func splitKernel(rel string) (version, flavour string) {
	parts := strings.Split(rel, "-")
	i := 1
	for i < len(parts) && parts[i] != "" && strings.Trim(parts[i], "0123456789") == "" {
		i++
	}
	return strings.Join(parts[:i], "-"), strings.Join(parts[i:], "-")
}

var digitsRE = regexp.MustCompile(`[0-9]+`)

func numbers(s string) []int {
	var out []int
	for _, d := range digitsRE.FindAllString(s, -1) {
		n, _ := strconv.Atoi(d)
		out = append(out, n)
	}
	return out
}

/* programsOnOldLibraries is the names of the processes with a shared
 * library mapped whose file has been replaced: "/usr/lib/.../libc.so.6
 * (deleted)" in their maps. Kernel threads have none. */
func programsOnOldLibraries(proc string) []string {
	pids, _ := filepath.Glob(filepath.Join(proc, "[0-9]*"))
	seen := map[string]bool{}
	for _, p := range pids {
		if onOldLibrary(filepath.Join(p, "maps")) {
			b, _ := os.ReadFile(filepath.Join(p, "comm"))
			if name := strings.TrimSpace(string(b)); name != "" {
				seen[name] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func onOldLibrary(maps string) bool {
	f, err := os.Open(maps)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasSuffix(line, " (deleted)") {
			continue
		}
		i := strings.Index(line, "/")
		if i < 0 {
			continue
		}
		path := strings.TrimSuffix(line[i:], " (deleted)")
		if strings.Contains(filepath.Base(path), ".so") && (strings.HasPrefix(path, "/usr/lib/") || strings.HasPrefix(path, "/lib/")) {
			return true
		}
	}
	return false
}

func summary(r OSResult) string {
	var parts []string
	switch n := len(r.Installed); n {
	case 0:
		parts = append(parts, "nothing to update")
	case 1:
		parts = append(parts, "1 update installed")
	default:
		parts = append(parts, fmt.Sprintf("%d updates installed", n))
	}
	if n := len(r.Removed); n > 0 {
		parts = append(parts, fmt.Sprintf("%d old kernel packages removed", n))
	}
	if r.Restart.Needed {
		parts = append(parts, "a restart is needed")
	}
	return strings.Join(parts, "; ")
}

// lastLines is the end of apt's output, for a problem's text.
func lastLines(out string, err error) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	s := strings.TrimSpace(strings.Join(lines, " "))
	if s == "" && err != nil {
		return err.Error()
	}
	return s
}
