package installer

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"panel/internal/pkgbundle"
	"panel/internal/upgrade"
)

/* Local does the installer's jobs in this process. Moved here from the
 * broker's install and upgrade verbs at 1.104.0, unchanged in what it runs;
 * the reasoning about trust -- what apt checks, what is pinned, what the
 * spool is -- is where it was, in internal/broker/server/install_verbs.go
 * and upgrade_verbs.go, beside the jobs that use it. */

// Config is where the installer works. Tool paths are replaced in tests.
type Config struct {
	/* WorkDir is where a bundle is unpacked and apt's lists for it kept:
	 * /var/cache/panel/modules. Readable by all along its path, because apt
	 * fetches from a file: source as its own unprivileged user (_apt). */
	WorkDir     string
	SystemLists string // /var/lib/apt/lists: how new the machine's own lists are
	BundleSpool string // the bundle upload: <upgrade_dir>/spool/bundle.tar.gz
	UploadUID   int    // who writes uploads (panel_user); 0 or less skips the owner check
	Keyring     string // /usr/share/keyrings/debian-archive-keyring.gpg
	OSRelease   string // /etc/os-release
	PolicyRcd   string // /usr/sbin/policy-rc.d
	AptGet      string
	Dpkg        string

	// The panel's own upgrade: where it is installed and staged.
	Upgrade upgrade.Config
	// Version is the running panel's, to say what an upgrade is from.
	Version string

	// Apps is where the applications in containers go (1.108.0).
	Apps AppConfig
	// Disks is where the NAS module's disks are read and mounted (1.115.0).
	Disks DiskConfig
	// DoH is where encrypted DNS is set up (1.127.0).
	DoH DoHConfig
	// OS is where the kernel and processes are read for Debian's updates (1.129.0).
	OS OSConfig
	// Machine is where panelctl is, for an install onto a disk (1.139.0).
	Machine MachineConfig

	Logger *log.Logger
}

func (c *Config) defaults() {
	def := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
	}
	def(&c.WorkDir, "/var/cache/panel/modules")
	def(&c.SystemLists, "/var/lib/apt/lists")
	def(&c.BundleSpool, "/var/db/panel/upgrade/spool/bundle.tar.gz")
	def(&c.Keyring, "/usr/share/keyrings/debian-archive-keyring.gpg")
	def(&c.OSRelease, "/etc/os-release")
	def(&c.PolicyRcd, "/usr/sbin/policy-rc.d")
	def(&c.AptGet, "apt-get")
	def(&c.Dpkg, "dpkg")
	def(&c.Upgrade.WorkDir, "/var/db/panel/upgrade")
	c.Apps.defaults()
	c.Disks.defaults()
	c.DoH.defaults()
	c.OS.defaults()
	c.Machine.defaults()
	if c.Logger == nil {
		c.Logger = log.Default()
	}
}

// PolicyMarker identifies the policy-rc.d this panel wrote.
const PolicyMarker = "# written by the panel while installing a module's packages"

// Local runs the jobs in this process.
type Local struct {
	cfg Config
	// One job at a time: the broker runs one, and a second could only be
	// somebody else asking.
	mu sync.Mutex
	// When each disk nearly full last let go of a snapshot (snapshots.go): one an hour.
	snapDropped map[string]time.Time
}

// NewLocal makes a Local.
func NewLocal(cfg Config) *Local {
	cfg.defaults()
	return &Local{cfg: cfg}
}

func (l *Local) bundleDir() string { return filepath.Join(l.cfg.WorkDir, "bundle") }
func (l *Local) aptDir() string    { return filepath.Join(l.cfg.WorkDir, "apt") }

// CleanBundle removes an unpacked bundle and its apt state.
func (l *Local) CleanBundle() {
	os.RemoveAll(l.bundleDir())
	os.RemoveAll(l.aptDir())
}

// Configure is dpkg --configure -a.
func (l *Local) Configure(ctx context.Context) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.dpkg(ctx, "--configure", "-a")
}

/* --- the bundle -------------------------------------------------------- */

// OpenBundle unpacks the upload and writes apt's configuration for it.
func (l *Local) OpenBundle(ctx context.Context, module string, pkgs []string) (pkgbundle.Meta, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !moduleRE.MatchString(module) {
		return pkgbundle.Meta{}, "that is not a module"
	}
	if err := CheckPackages(pkgs); err != nil {
		return pkgbundle.Meta{}, err.Error()
	}
	meta, dir, problem := l.openBundle(ctx, module, pkgs)
	if problem != "" {
		return meta, problem
	}
	if err := l.bundleAptConfig(dir, meta); err != nil {
		return meta, "could not point apt at the bundle: " + err.Error()
	}
	return meta, ""
}

func (l *Local) openBundle(ctx context.Context, module string, pkgs []string) (pkgbundle.Meta, string, string) {
	dir := l.bundleDir()
	os.RemoveAll(dir)
	if err := os.MkdirAll(l.cfg.WorkDir, 0o755); err != nil {
		os.Remove(l.cfg.BundleSpool)
		return pkgbundle.Meta{}, "", "could not make a place to unpack the bundle: " + err.Error()
	}
	f, err := OpenSpool(l.cfg.BundleSpool, l.cfg.UploadUID)
	if err != nil {
		os.Remove(l.cfg.BundleSpool)
		if os.IsNotExist(err) {
			return pkgbundle.Meta{}, "", "the uploaded bundle is gone; upload it again"
		}
		return pkgbundle.Meta{}, "", err.Error()
	}
	meta, err := pkgbundle.Extract(f, dir)
	f.Close()
	// Read once, and gone: a second install needs a second upload.
	os.Remove(l.cfg.BundleSpool)
	if err != nil {
		os.RemoveAll(dir)
		return meta, "", err.Error()
	}
	arch, err := l.dpkg(ctx, "--print-architecture")
	if err != nil {
		return meta, "", "could not tell this machine's architecture"
	}
	suite := osCodename(l.cfg.OSRelease)
	if suite == "" {
		return meta, "", "could not tell which Debian release this machine runs"
	}
	if err := meta.For(module, pkgs, strings.TrimSpace(arch), suite); err != nil {
		os.RemoveAll(dir)
		return meta, "", err.Error()
	}
	if _, err := os.Stat(l.cfg.Keyring); err != nil {
		return meta, "", "the Debian archive keyring (" + l.cfg.Keyring + ") is not on this machine, " +
			"so a bundle cannot be checked"
	}
	return meta, dir, ""
}

/* bundleAptConfig points apt at the bundle and nothing else: its own
 * source list, lists directory and archive cache, so the machine's own
 * sources and lists are untouched and nothing is fetched from anywhere.
 *
 * AND ITS OWN CONFIGURATION (1.94.2). On the Pi the bundle was refused:
 * the machine's apt asks for English package descriptions
 * (i18n/Translation-en), Debian's signed index lists them, and a bundle
 * carries only what installing needs -- so `apt-get update` failed on a
 * file that does not matter. A desktop's appstream, or apt-file, adds more
 * such files. The real-apt test missed it because a container's apt asks
 * for no translations.
 *
 * So apt reads a configuration written here instead of the machine's:
 * APT_CONFIG is read before anything else, and it points the main file and
 * the apt.conf.d directory at nothing. What apt then wants from the bundle
 * is exactly the Packages index for the bundle's architecture (the source
 * line's arch=). It also means nothing in /etc/apt can loosen the trust
 * settings in bundleSource, rather than only those that were thought of.
 * (Those options are worked out from the fixed WorkDir, so an update and
 * the install after it agree.) */
func (l *Local) bundleAptConfig(dir string, meta pkgbundle.Meta) error {
	aptDir := l.aptDir()
	os.RemoveAll(aptDir)
	for _, d := range []string{"lists/partial", "archives/partial", "none.d"} {
		if err := os.MkdirAll(filepath.Join(aptDir, d), 0o755); err != nil {
			return err
		}
	}
	list := filepath.Join(aptDir, "sources.list")
	if err := os.WriteFile(list, []byte(pkgbundle.SourcesLine(dir, meta, l.cfg.Keyring)+"\n"), 0o644); err != nil {
		return err
	}
	body := fmt.Sprintf("// Written by the panel for installing from a bundle; see internal/installer.\n"+
		"Dir::Etc::Main \"/dev/null\";\nDir::Etc::Parts \"%s\";\n"+
		"Acquire::Languages { \"none\"; };\n", filepath.Join(aptDir, "none.d"))
	return os.WriteFile(filepath.Join(aptDir, "apt.conf"), []byte(body), 0o644)
}

// aptSource is where apt is pointed: the machine's own configuration
// (the zero value), or the bundle's.
type aptSource struct {
	conf string   // APT_CONFIG
	opts []string // -o options
}

/* bundleSource is the bundle's apt configuration, as bundleAptConfig wrote
 * it. Worked out from the fixed WorkDir rather than remembered, so an
 * update and the install after it agree without state in between. */
func (l *Local) bundleSource() (aptSource, error) {
	aptDir := l.aptDir()
	conf := filepath.Join(aptDir, "apt.conf")
	if _, err := os.Stat(conf); err != nil {
		return aptSource{}, errors.New("there is no opened bundle to install from")
	}
	none := filepath.Join(aptDir, "none.d")
	return aptSource{conf: conf, opts: []string{
		"-o", "Dir::Etc::SourceList=" + filepath.Join(aptDir, "sources.list"),
		"-o", "Dir::Etc::SourceParts=" + none,
		"-o", "Dir::State::Lists=" + filepath.Join(aptDir, "lists"),
		"-o", "Dir::Cache::Archives=" + filepath.Join(aptDir, "archives"),
		"-o", "Dir::Cache::pkgcache=", "-o", "Dir::Cache::srcpkgcache=",
		"-o", "APT::Get::List-Cleanup=0",
		"-o", "Acquire::Languages=none",
		/* Pinned (review, 1.94.0): no insecure or unauthenticated source,
		 * no preferences. */
		"-o", "Acquire::AllowInsecureRepositories=false",
		"-o", "Acquire::AllowDowngradeToInsecureRepositories=false",
		"-o", "APT::Get::AllowUnauthenticated=false",
		"-o", "Acquire::Check-Valid-Until=true",
		"-o", "Dir::Etc::Preferences=/dev/null",
		"-o", "Dir::Etc::PreferencesParts=" + none,
	}}, nil
}

/* CheckBundle reads the index apt accepted -- the copy in the
 * bundle's lists, which apt only puts there once the signature checks --
 * and requires it to be for this machine's release and no older than the
 * lists the machine already has from Debian (review, 1.94.0).
 *
 * The release: a genuine Debian index for bookworm is correctly signed, and
 * installing its packages on trixie is not what anybody meant. apt warns
 * ("Conflicting distribution") and carries on; this refuses.
 *
 * The age: a genuine but OLD index is correctly signed too, and would
 * install versions with holes since fixed. Debian's main suites carry no
 * expiry date, so apt cannot catch that; comparing with the newest index
 * the machine has already seen from the same origin and release can. */
func (l *Local) CheckBundle() string {
	suite := osCodename(l.cfg.OSRelease)
	lists, _ := filepath.Glob(filepath.Join(l.aptDir(), "lists", "*_dists_"+suite+"_InRelease"))
	if suite == "" || len(lists) != 1 {
		return "apt did not accept the bundle's signed index, so nothing in it was installed"
	}
	b, err := os.ReadFile(lists[0])
	if err != nil {
		return "the bundle's signed index could not be read: " + err.Error()
	}
	got := pkgbundle.ReleaseInfo(string(b))
	if got.Codename != suite {
		return fmt.Sprintf("the bundle's signed index is for Debian %s and this machine runs %s, "+
			"so nothing in it was installed", orUnknown(got.Codename), suite)
	}
	if got.Date.IsZero() {
		return "the bundle's signed index has no date, so nothing in it was installed"
	}
	mine, _ := filepath.Glob(filepath.Join(l.cfg.SystemLists, "*_dists_"+suite+"_InRelease"))
	for _, p := range mine {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		sys := pkgbundle.ReleaseInfo(string(b))
		if sys.Origin == got.Origin && sys.Codename == got.Codename && got.Date.Before(sys.Date) {
			return fmt.Sprintf("the bundle is older than the package lists this machine already has "+
				"(Debian published the bundle's on %s, and this machine's on %s); make a new bundle",
				got.Date.UTC().Format("2 Jan 2006"), sys.Date.UTC().Format("2 Jan 2006"))
		}
	}
	return ""
}

func orUnknown(s string) string {
	if s == "" {
		return "(no release named)"
	}
	return s
}

// OSCodename is VERSION_CODENAME from an os-release file.
func OSCodename(path string) string { return osCodename(path) }

func osCodename(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "VERSION_CODENAME="); ok {
			return strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	return ""
}

/* --- holding services -------------------------------------------------- */

// holdServices writes a policy-rc.d that answers 101 to every start, if
// there is none. The returned function takes it away again.
func (l *Local) holdServices() (func(), error) {
	body := "#!/bin/sh\n" + PolicyMarker + "\nexit 101\n"
	/* Created only if absent, in one step (review, 1.94.0). */
	f, err := os.OpenFile(l.cfg.PolicyRcd, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if os.IsExist(err) {
		// Somebody's own: left alone, and honoured by the scripts anyway.
		return func() {}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("could not hold services while installing: %v", err)
	}
	_, err = f.WriteString(body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(l.cfg.PolicyRcd)
		return nil, fmt.Errorf("could not hold services while installing: %v", err)
	}
	return func() { l.ReleaseServices() }, nil
}

// ReleaseServices removes a policy-rc.d this panel wrote, and no other --
// at the end of an install, and at start, for one a crash left. It says
// whether there was one.
func (l *Local) ReleaseServices() bool {
	if b, err := os.ReadFile(l.cfg.PolicyRcd); err == nil && strings.Contains(string(b), PolicyMarker) {
		return os.Remove(l.cfg.PolicyRcd) == nil
	}
	return false
}

/* --- the tools --------------------------------------------------------- */

func (l *Local) dpkg(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, l.cfg.Dpkg, args...)
	cmd.Env = aptEnv()
	gentle(cmd)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

/* gentle stops apt or dpkg on a timeout with SIGTERM, which they handle by
 * finishing the package they are on, rather than SIGKILL, which can leave
 * dpkg's database mid-write (review, 1.94.0). */
func gentle(cmd *exec.Cmd) {
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = time.Minute
}

/* aptEnv: no questions. UCF_FORCE_CONFFOLD too (1.116.1): samba-common
 * writes smb.conf through ucf, not dpkg, which --force-confold does not
 * reach -- and on a panel whose NAS already wrote one, it is the panel's
 * to keep. */
func aptEnv() []string {
	return append(os.Environ(), "DEBIAN_FRONTEND=noninteractive", "LC_ALL=C.UTF-8",
		"APT_LISTCHANGES_FRONTEND=none", "UCF_FORCE_CONFFOLD=1")
}

// Apt runs apt-get as the request says.
func (l *Local) Apt(ctx context.Context, r AptRequest, progress func(string)) (string, error) {
	if err := r.Check(); err != nil {
		return err.Error(), err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var src aptSource
	if r.Source == "bundle" {
		var err error
		if src, err = l.bundleSource(); err != nil {
			return err.Error(), err
		}
	}
	if r.Kind == "install" && !r.Simulate {
		release, err := l.holdServices()
		if err != nil {
			return err.Error(), err
		}
		defer func() { release() }()
	}
	return l.apt(ctx, src, progress, r.args()...)
}

/* apt runs apt-get with a status pipe on fd 3 (APT::Status-Fd), turning
 * its machine-readable progress into one line for the step. */
func (l *Local) apt(ctx context.Context, src aptSource, progress func(string), args ...string) (string, error) {
	full := append([]string{"-q", "-o", "DPkg::Lock::Timeout=120"}, src.opts...)
	if progress != nil {
		full = append(full, "-o", "APT::Status-Fd=3")
	}
	full = append(full, args...)
	cmd := exec.CommandContext(ctx, l.cfg.AptGet, full...)
	cmd.Env = aptEnv()
	if src.conf != "" {
		cmd.Env = append(cmd.Env, "APT_CONFIG="+src.conf)
	}
	gentle(cmd)
	var pr, pw *os.File
	if progress != nil {
		var err error
		pr, pw, err = os.Pipe()
		if err != nil {
			return "", err
		}
		cmd.ExtraFiles = []*os.File{pw}
	}
	var buf strings.Builder
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Start(); err != nil {
		if pw != nil {
			pw.Close()
			pr.Close()
		}
		return "", err
	}
	var wg sync.WaitGroup
	if pw != nil {
		pw.Close()
		wg.Add(1)
		go func() {
			defer wg.Done()
			readStatus(pr, progress)
			pr.Close()
		}()
	}
	err := cmd.Wait()
	wg.Wait()
	return buf.String(), err
}

func readStatus(r io.Reader, progress func(string)) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.SplitN(sc.Text(), ":", 4)
		if len(f) < 4 {
			continue
		}
		pct, _ := strconv.ParseFloat(f[2], 64)
		switch f[0] {
		case "dlstatus":
			progress(fmt.Sprintf("Downloading, %d%%", int(pct)))
		case "pmstatus":
			progress(strings.TrimSuffix(f[3], "..."))
		}
	}
}
