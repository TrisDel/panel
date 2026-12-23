/* Package apps is the applications the panel runs in containers (1.108.0,
 * made a catalogue at 1.109.0; design/appliances.md, decisions 59-75):
 * what each one is, down to the exact image, and the systemd unit that
 * runs it.
 *
 * # RECIPES, COMPILED IN
 *
 * Each application is a recipe (catalogue/*.json), built into the panel
 * (decision 69): its image pinned by digest, its own data directories, the
 * person's folders it may use and whether it may write them, its ports and
 * who may reach them, its settings, and a health check. The installer
 * (panel-installd, root, unconfined) pulls the image and writes the unit
 * from these fields and nothing else: the broker names an application and
 * the folders chosen for it, and every folder is checked here before it
 * goes anywhere near a unit file. A new application, or a new version of
 * one, is a new panel release.
 *
 * An application is offered only where it has been certified (decision
 * 70; certified.go): a report of `panelctl certify` for that exact image,
 * on this machine's processor type.
 *
 * # THE UNIT
 *
 * A plain systemd service that runs `podman run` (decision 65), so the same
 * file works with Debian 12's Podman 4.3 and Debian 13's 5.4. The container
 * shares the machine's network (decision 64), so the panel's firewall
 * decides who reaches it; runs as a system account of its own, never root,
 * with no capabilities and no_new_privs (decision 60, review at 1.108.0);
 * and carries the two labels that make it the panel's (io.panel.module,
 * io.panel.unit), which the Containers page acts on.
 */
package apps

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
)

// Module is the module the applications belong to (decision 72).
const Module = "apps"

// Port is one port an application listens on.
type Port struct {
	Name  string `json:"name"`
	Proto string `json:"proto"` // tcp, udp
	Port  int    `json:"port"`
	/* Scope is who may reach it: "local", the machine's own networks
	 * (decision 64). The only one a recipe may say for now: nothing is
	 * opened to the internet (decision 75 for Syncthing's). */
	Scope string `json:"scope"`
	// Web marks the port its own web page is on: the Apps page's Open.
	Web bool `json:"web,omitempty"`
}

// Dir is one of its own data directories, under the data directory.
type Dir struct {
	Name string `json:"name"` // config
	At   string `json:"at"`   // where the container sees it: /config
}

/* Folder is one of the person's folders it uses: chosen at install,
 * changed on the Apps page, never deleted by the panel. */
type Folder struct {
	ID      string `json:"id"`      // media
	Label   string `json:"label"`   // "Your films, series and music"
	Default string `json:"default"` // /srv/media
	At      string `json:"at"`      // /media
	// Write lets it change and delete what is there (Syncthing must).
	Write bool   `json:"write,omitempty"`
	Hint  string `json:"hint,omitempty"`
}

// Env is one setting, fixed in the recipe.
type Env struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Health is where it says it is up: a GET that answers 2xx.
type Health struct {
	Port int    `json:"port"`
	Path string `json:"path"`
}

// App is one application's recipe.
type App struct {
	ID       string `json:"id"` // "jellyfin": the unit is panel-<ID>.service
	Name     string `json:"name"`
	Version  string `json:"version"`  // what the panel calls this image: "12.1"
	Category string `json:"category"` // media, files, ...
	Summary  string `json:"summary"`  // one line
	About    string `json:"about"`    // a paragraph
	Homepage string `json:"homepage,omitempty"`
	Image    string `json:"image"` // the repository, "docker.io/jellyfin/jellyfin"
	/* Digest pins the image: the multi-architecture index, so the machine
	 * pulls its own architecture's image of exactly this release. Empty
	 * only in tests, where Tag names a locally made image instead. */
	Digest string `json:"digest,omitempty"`
	Tag    string `json:"tag,omitempty"`
	// Sizes is what pulling it downloads, by GOARCH.
	Sizes   map[string]int64 `json:"sizes"`
	Dirs    []Dir            `json:"dirs"`
	Folders []Folder         `json:"folders"`
	Ports   []Port           `json:"ports"`
	Env     []Env            `json:"env,omitempty"`
	Health  Health           `json:"health"`
	/* Addon names the panel's own code for it, beyond the generic: its
	 * first account made in the panel, what it shows on Home. "" for none. */
	Addon string `json:"addon,omitempty"`
	/* FirstRun keeps its ports shut until the add-on says it has its
	 * first account (decisions 68, 74): until then its own setup page
	 * would be anybody's on the network. */
	FirstRun bool `json:"first_run,omitempty"`
	// MemoryHigh is systemd's: throttled above this share of memory.
	MemoryHigh string `json:"memory_high,omitempty"`
	/* Workdir and Command replace the image's own command (1.121.0,
	 * TREK): an image whose command starts as root to switch to its own
	 * user (gosu) cannot run as the panel runs apps -- as an account of
	 * its own, with no capabilities -- so its program is started directly. */
	Workdir string   `json:"workdir,omitempty"`
	Command []string `json:"command,omitempty"`
	/* Entrypoint replaces the image's own (1.128.0, Plex): one whose
	 * entrypoint is an init that must start as root (s6) is started at its
	 * program instead. A path; spaces allowed (Plex's is "Plex Media
	 * Server"), quoted in the unit. */
	Entrypoint string `json:"entrypoint,omitempty"`
	// WebPath is where its web page is under its web port (1.128.0: Plex's /web).
	WebPath string `json:"web_path,omitempty"`
	/* FirstFiles are files it starts with, written into its own
	 * directories before its first start and never again (1.128.1, Plex's
	 * settings: no network discovery, no DLNA, no reports home). One there
	 * already is left as it is: from then on it is the app's. */
	FirstFiles []FirstFile `json:"first_files,omitempty"`
	/* StaleFiles are files the app leaves behind when it is stopped
	 * without warning -- a power cut, a reboot that does not wait -- and
	 * that stop its next start (1.189.1). Removed before every start, as
	 * its own account. Plex's PID file: found at its start, it reads
	 * "already running" -- in a new container its own process has the
	 * number the file holds -- and exits, every five seconds, for good.
	 * The image's own start scripts remove it; the panel starts Plex
	 * without them. A new container is new processes, so a PID file there
	 * before the start is always a leftover. */
	StaleFiles []StaleFile `json:"stale_files,omitempty"`
	/* FirstEnv are settings the app reads at its first start only -- its
	 * first administrator (TREK's ADMIN_EMAIL, ADMIN_PASSWORD): passed
	 * through from a root-only file its add-on writes before that start
	 * and removes after, never written into the unit (1.121.0). */
	FirstEnv []string `json:"first_env,omitempty"`
	/* GPU: the app is given the machine's graphics chip when it has one
	 * (1.126.0, the operator's answer: "when it exists it should use
	 * it") -- its render node, and the node's group added to the app's
	 * account. Jellyfin's transcoding. */
	GPU bool `json:"gpu,omitempty"`
	/* ClosedPorts are ports it listens on that are never opened to the
	 * network (1.128.3, decision 166): the firewall drops what comes to
	 * them, and certify takes them as the recipe's. Plex's UPnP search,
	 * which it cannot be told to stop. For certify only; nothing is
	 * opened or closed by them. */
	ClosedPorts []ClosedPort `json:"closed_ports,omitempty"`
	/* NoMulticast keeps its account off the network's multicast and
	 * broadcast (1.128.3, decision 165): what it sends there is dropped by
	 * the firewall before it leaves the machine, so it cannot search the
	 * network. For as long as it is installed, on or off. */
	NoMulticast bool `json:"no_multicast,omitempty"`
}

/* ClosedPort is one of ClosedPorts. Port 0 is any port the kernel picks
 * (UDP only): a search sent from a new port each start. */
type ClosedPort struct {
	Name  string `json:"name"`
	Proto string `json:"proto"`
	Port  int    `json:"port"`
}

// StaleFile is one of StaleFiles: in its directory Dir, at Path.
type StaleFile struct {
	Dir  string `json:"dir"`
	Path string `json:"path"`
}

// FirstFile is one of FirstFiles: in its directory Dir, at Path, holding Content.
type FirstFile struct {
	Dir     string `json:"dir"`
	Path    string `json:"path"`
	Content string `json:"content"`
}

// firstPathRE is a relative path whose names may hold single spaces.
var firstPathRE = regexp.MustCompile(`^[A-Za-z0-9._-]+( [A-Za-z0-9._-]+)*(/[A-Za-z0-9._-]+( [A-Za-z0-9._-]+)*)*$`)

/* WriteFirstFiles writes those of a's first files not there yet into
 * data/<dir>, its account's (uid, gid): the directories on the way 0750,
 * the files 0600. Each name is opened from the directory before it with
 * O_NOFOLLOW (openat), since the account owns these directories and could
 * have put a link in: a link is never followed out of them. (Not os.Root,
 * which is Go 1.24; go.mod says 1.22 -- 1.128.2.) Says what it wrote. */
func (a App) WriteFirstFiles(data string, uid, gid int) ([]string, error) {
	var wrote []string
	for _, ff := range a.FirstFiles {
		if err := writeFirstFile(filepath.Join(data, ff.Dir), ff, uid, gid); err == errThere {
			continue // its own now
		} else if err != nil {
			return wrote, fmt.Errorf("%s: %w", ff.Path, err)
		}
		wrote = append(wrote, ff.Path)
	}
	return wrote, nil
}

var errThere = errors.New("there already")

func writeFirstFile(base string, ff FirstFile, uid, gid int) error {
	const dirFlags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	dfd, err := syscall.Open(base, dirFlags, 0)
	if err != nil {
		return &fs.PathError{Op: "open", Path: base, Err: err}
	}
	defer func() { syscall.Close(dfd) }()
	parts := strings.Split(ff.Path, "/")
	name := parts[len(parts)-1]
	for _, dir := range parts[:len(parts)-1] {
		if err := syscall.Mkdirat(dfd, dir, 0o750); err != nil && err != syscall.EEXIST {
			return &fs.PathError{Op: "mkdir", Path: dir, Err: err}
		}
		next, err := syscall.Openat(dfd, dir, dirFlags, 0)
		if err != nil {
			// ELOOP or ENOTDIR: a link, or not a directory.
			return &fs.PathError{Op: "open", Path: dir, Err: err}
		}
		syscall.Close(dfd)
		dfd = next
		if err := syscall.Fchown(dfd, uid, gid); err != nil {
			return &fs.PathError{Op: "chown", Path: dir, Err: err}
		}
	}
	fd, err := syscall.Openat(dfd, name, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err == syscall.EEXIST {
		return errThere // anything there, a link included, is left alone
	} else if err != nil {
		return &fs.PathError{Op: "create", Path: name, Err: err}
	}
	f := os.NewFile(uintptr(fd), name)
	if _, err := f.WriteString(ff.Content); err != nil {
		f.Close()
		return err
	}
	if err := f.Chown(uid, gid); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

/* GPUDevice is a graphics chip's render node, as an app is given it:
 * the node, and the group that may open it (the node's own). */
type GPUDevice struct {
	Path string
	GID  int
}

/* FindGPU is the machine's first render node under devRoot ("/dev"), or
 * nil: /dev/dri/renderD128 and on. Its group is read from the node itself,
 * not looked up by name ("render" on Debian, "video" on some). */
func FindGPU(devRoot string) *GPUDevice {
	nodes, _ := filepath.Glob(filepath.Join(devRoot, "dri", "renderD*"))
	sort.Strings(nodes)
	for _, n := range nodes {
		fi, err := os.Stat(n)
		if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
			continue
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			continue
		}
		return &GPUDevice{Path: n, GID: int(st.Gid)}
	}
	return nil
}

var gpuPath = regexp.MustCompile(`^/[A-Za-z0-9_./-]*/dri/renderD[0-9]+$`)

// FirstEnvDir is where an add-on leaves an app's first-start settings: <id>.first.env.
const FirstEnvDir = "/var/db/panel/apps"

// FirstEnvPath is the file an app's first-start settings are read from.
func FirstEnvPath(dir, id string) string {
	if dir == "" {
		dir = FirstEnvDir
	}
	return filepath.Join(dir, id+".first.env")
}

// Unit is the systemd unit that runs it.
func (a App) Unit() string { return "panel-" + a.ID + ".service" }

// Container is the container's name.
func (a App) Container() string { return "panel-" + a.ID }

// User is the system account it runs as, made at install.
func (a App) User() string { return "panel-" + a.ID }

// Ref is the image, as podman pulls and runs it.
func (a App) Ref() string {
	if a.Digest != "" {
		return a.Image + "@" + a.Digest
	}
	return a.Image + ":" + a.Tag
}

// WebPort is the port of its own web page, or 0.
func (a App) WebPort() int {
	for _, p := range a.Ports {
		if p.Web {
			return p.Port
		}
	}
	return 0
}

// HasFolder says whether it uses a folder with this id.
func (a App) HasFolder(id string) bool {
	_, ok := a.Folder(id)
	return ok
}

// Folder is its folder with that id.
func (a App) Folder(id string) (Folder, bool) {
	for _, f := range a.Folders {
		if f.ID == id {
			return f, true
		}
	}
	return Folder{}, false
}

// DefaultFolders is the folders it is first set up with.
func (a App) DefaultFolders() map[string]string {
	out := map[string]string{}
	for _, f := range a.Folders {
		out[f.ID] = f.Default
	}
	return out
}

//go:embed catalogue/*.json
var catalogueFS embed.FS

/* table is the catalogue, loaded as a variable rather than in init: Go
 * sets package variables first, and Jellyfin below needs it. */
var table = loadCatalogue()

func loadCatalogue() map[string]App {
	table := map[string]App{}
	entries, err := fs.Glob(catalogueFS, "catalogue/*.json")
	if err != nil {
		panic(err)
	}
	for _, e := range entries {
		b, _ := catalogueFS.ReadFile(e)
		var a App
		dec := json.NewDecoder(strings.NewReader(string(b)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil {
			panic(fmt.Sprintf("apps: %s: %v", e, err))
		}
		if err := a.Validate(); err != nil {
			panic(fmt.Sprintf("apps: %s: %v", e, err))
		}
		if filepath.Base(e) != a.ID+".json" {
			panic(fmt.Sprintf("apps: %s holds %q", e, a.ID))
		}
		table[a.ID] = a
	}
	return table
}

// Get is the application called id.
func Get(id string) (App, bool) {
	a, ok := table[id]
	return a, ok
}

// All is every application in the catalogue, by name.
func All() []App {
	out := make([]App, 0, len(table))
	for _, a := range table {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Jellyfin is the first recipe, which Media's code knows by name.
var Jellyfin = func() App { a, _ := Get("jellyfin"); return a }()

// DefaultLibrary is Jellyfin's first folder (decision 61).
const DefaultLibrary = "/srv/media"

// DataRoot is where the applications keep their own data: /var/lib/panel/apps/<id>.
const DataRoot = "/var/lib/panel/apps"

// Categories are the ones the Apps page groups by.
// "household" (1.231.0, Yuvomi): for running the house together.
var Categories = []string{"media", "files", "household", "tools"}

// Addons are the add-ons the panel has code for.
var Addons = map[string]bool{"jellyfin": true, "syncthing": true, "trek": true, "plex": true, "yuvomi": true}

var (
	idRE      = regexp.MustCompile(`^[a-z][a-z0-9]{1,15}$`)
	imageRE   = regexp.MustCompile(`^[a-z0-9.-]+(/[a-z0-9._-]+)+$`)
	digestRE  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	nameRE    = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	envNameRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	pathRE    = regexp.MustCompile(`^/[A-Za-z0-9/._-]*$`)
	memRE     = regexp.MustCompile(`^[1-9][0-9]?%$`)
	argRE     = regexp.MustCompile(`^[A-Za-z0-9/._=:+-]{1,128}$`) // + for the JVM's -XX:+ (1.193.0)
	// entrypointRE is a path whose names may hold single spaces, nothing else systemd or podman would read.
	entrypointRE = regexp.MustCompile(`^(/[A-Za-z0-9._-]+( [A-Za-z0-9._-]+)*)+$`)
)

/* Validate checks a recipe as strictly as the unit it becomes needs: every
 * field that reaches the unit or podman's command line is held to what
 * both take without quoting. A recipe is the panel's own, but the check is
 * what keeps a mistake in one from being a hole. */
func (a App) Validate() error {
	switch {
	case !idRE.MatchString(a.ID):
		return fmt.Errorf("id %q", a.ID)
	case a.Name == "" || len(a.Name) > 40 || strings.ContainsAny(a.Name, "\n%$\"\\"):
		return fmt.Errorf("name %q", a.Name)
	case a.Version == "" || strings.ContainsAny(a.Version, " \n"):
		return fmt.Errorf("version %q", a.Version)
	case !imageRE.MatchString(a.Image):
		return fmt.Errorf("image %q", a.Image)
	case a.Digest != "" && !digestRE.MatchString(a.Digest):
		return fmt.Errorf("digest %q", a.Digest)
	case a.Digest == "" && !nameRE.MatchString(a.Tag):
		return errors.New("an image needs a digest")
	case a.Summary == "" || a.About == "":
		return errors.New("a summary and an about are needed")
	case a.Addon != "" && !Addons[a.Addon]:
		return fmt.Errorf("add-on %q is not one the panel has", a.Addon)
	case a.MemoryHigh != "" && !memRE.MatchString(a.MemoryHigh):
		return fmt.Errorf("memory_high %q", a.MemoryHigh)
	case a.FirstRun && a.Addon == "":
		return errors.New("first_run needs an add-on to make the first account")
	}
	okCat := false
	for _, c := range Categories {
		okCat = okCat || c == a.Category
	}
	if !okCat {
		return fmt.Errorf("category %q", a.Category)
	}
	at := map[string]bool{}
	mount := func(p string) error {
		if !pathRE.MatchString(p) || filepath.Clean(p) != p || p == "/" {
			return fmt.Errorf("mount point %q", p)
		}
		if at[p] {
			return fmt.Errorf("mount point %q twice", p)
		}
		at[p] = true
		return nil
	}
	seen := map[string]bool{}
	for _, d := range a.Dirs {
		if !nameRE.MatchString(d.Name) || seen[d.Name] {
			return fmt.Errorf("dir %q", d.Name)
		}
		seen[d.Name] = true
		if err := mount(d.At); err != nil {
			return err
		}
	}
	seen = map[string]bool{}
	for _, f := range a.Folders {
		if !nameRE.MatchString(f.ID) || seen[f.ID] || f.Label == "" {
			return fmt.Errorf("folder %q", f.ID)
		}
		seen[f.ID] = true
		if err := CheckLibrary(f.Default); err != nil {
			return fmt.Errorf("folder %s's default: %v", f.ID, err)
		}
		if err := mount(f.At); err != nil {
			return err
		}
	}
	webs := 0
	ports := map[int]bool{}
	for _, p := range a.Ports {
		if p.Port < 1 || p.Port > 65535 || (p.Proto != "tcp" && p.Proto != "udp") || p.Name == "" {
			return fmt.Errorf("port %+v", p)
		}
		if p.Scope != "local" {
			return fmt.Errorf("port %d: only local ports, for now", p.Port)
		}
		if p.Web {
			webs++
			if p.Proto != "tcp" {
				return fmt.Errorf("web port %d is not tcp", p.Port)
			}
		}
		if p.Proto == "tcp" {
			ports[p.Port] = true
		}
	}
	if webs > 1 {
		return errors.New("one web port at most")
	}
	declared := map[string]bool{}
	for _, p := range a.Ports {
		declared[p.Proto+"/"+strconv.Itoa(p.Port)] = true
	}
	for _, c := range a.ClosedPorts {
		key := c.Proto + "/" + strconv.Itoa(c.Port)
		switch {
		case c.Name == "" || (c.Proto != "tcp" && c.Proto != "udp") || c.Port < 0 || c.Port > 65535:
			return fmt.Errorf("closed port %+v", c)
		case c.Port == 0 && c.Proto != "udp":
			return fmt.Errorf("closed port %+v: any port the kernel picks is for udp only", c)
		case declared[key]:
			return fmt.Errorf("closed port %s is also one it opens", key)
		}
		declared[key] = true
	}
	for _, e := range a.Env {
		if !envNameRE.MatchString(e.Name) || strings.ContainsAny(e.Value, "\"'\\%$` \t\n") {
			return fmt.Errorf("setting %q", e.Name)
		}
	}
	if a.Workdir != "" && (!pathRE.MatchString(a.Workdir) || filepath.Clean(a.Workdir) != a.Workdir) {
		return fmt.Errorf("workdir %q", a.Workdir)
	}
	if a.Entrypoint != "" && (!entrypointRE.MatchString(a.Entrypoint) || filepath.Clean(a.Entrypoint) != a.Entrypoint) {
		return fmt.Errorf("entrypoint %q", a.Entrypoint)
	}
	dirs := map[string]bool{}
	for _, d := range a.Dirs {
		dirs[d.Name] = true
	}
	for _, ff := range a.FirstFiles {
		if !dirs[ff.Dir] || !firstPathRE.MatchString(ff.Path) || strings.Contains("/"+ff.Path+"/", "/../") ||
			strings.Contains("/"+ff.Path+"/", "/./") || len(ff.Content) > 8192 {
			return fmt.Errorf("first file %q in %q", ff.Path, ff.Dir)
		}
	}
	for _, sf := range a.StaleFiles {
		if !dirs[sf.Dir] || !firstPathRE.MatchString(sf.Path) || strings.Contains("/"+sf.Path+"/", "/../") ||
			strings.Contains("/"+sf.Path+"/", "/./") || strings.ContainsAny(sf.Path, "%\\\"") {
			return fmt.Errorf("stale file %q in %q", sf.Path, sf.Dir)
		}
	}
	if a.WebPath != "" && (!pathRE.MatchString(a.WebPath) || a.WebPort() == 0) {
		return fmt.Errorf("web_path %q needs a web port", a.WebPath)
	}
	for _, c := range a.Command {
		if !argRE.MatchString(c) {
			return fmt.Errorf("command argument %q", c)
		}
	}
	for _, e := range a.FirstEnv {
		if !envNameRE.MatchString(e) {
			return fmt.Errorf("first-start setting %q", e)
		}
	}
	if len(a.FirstEnv) > 0 && a.Addon == "" {
		return errors.New("first-start settings need an add-on to write them")
	}
	if !ports[a.Health.Port] || !pathRE.MatchString(a.Health.Path) {
		return fmt.Errorf("health %+v: a path on one of its tcp ports", a.Health)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		if a.Digest != "" && a.Sizes[arch] <= 0 {
			return fmt.Errorf("no size for %s", arch)
		}
	}
	return nil
}

/* systemDirs are where a folder may not be: the system's own places. A
 * folder there, even read-only, would put the machine's configuration or
 * programs in front of a third-party application, and a folder made there
 * by the installer would be a directory in the middle of the system. */
var systemDirs = []string{"/bin", "/boot", "/dev", "/etc", "/lib", "/lib32", "/lib64", "/libx32",
	"/proc", "/root", "/run", "/sbin", "/sys", "/tmp", "/usr", "/var", "/lost+found"}

/* CheckLibrary says why a folder cannot be one of an application's, or nil.
 * The text goes into a unit file and onto podman's command line, so it is
 * held to what both take without quoting surprises: an absolute, clean
 * path; spaces are fine, but not a colon (podman's volume separator),
 * quotes, a backslash, % (systemd's specifiers), $ (its variables) or a
 * control character. */
func CheckLibrary(p string) error {
	if p == "" {
		return errors.New("choose a folder")
	}
	if !filepath.IsAbs(p) {
		return errors.New("the folder must be a full path, starting with /")
	}
	if filepath.Clean(p) != p {
		return errors.New("write the folder without a trailing /, // or ..")
	}
	if len(p) > 200 {
		return errors.New("that path is too long")
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`:"'\%$`+"`", r) {
			return fmt.Errorf("a folder with %q in its name cannot be used; rename it or choose another", string(r))
		}
	}
	if p == "/" {
		return errors.New("the whole machine cannot be the folder; choose one")
	}
	for _, d := range systemDirs {
		if p == d || strings.HasPrefix(p, d+"/") {
			return fmt.Errorf("%s is one of the system's own folders; choose one outside it, such as /srv or a disk", d)
		}
	}
	if p == DataRoot || strings.HasPrefix(p, DataRoot+"/") {
		return errors.New("that is where the applications keep their own data")
	}
	return nil
}

// CheckFolders checks a full set of folders for the application.
func (a App) CheckFolders(folders map[string]string) error {
	if len(folders) != len(a.Folders) {
		return fmt.Errorf("%s uses %d folder(s)", a.Name, len(a.Folders))
	}
	for _, f := range a.Folders {
		p, ok := folders[f.ID]
		if !ok {
			return fmt.Errorf("no folder for %s", f.Label)
		}
		if err := CheckLibrary(p); err != nil {
			return fmt.Errorf("%s: %v", f.Label, err)
		}
	}
	return nil
}

// UnitParams is what a unit file is written with.
type UnitParams struct {
	Podman   string            // podman's absolute path
	DataRoot string            // DataRoot, or a test's
	Folders  map[string]string // folder id -> the person's path, checked
	/* Data is where the app keeps its own data when it was moved off
	 * DataRoot (1.115.0, decision 97): "" is DataRoot/<id>. */
	Data     string
	UID, GID int
	// FirstEnvDir is FirstEnvDir, or a test's.
	FirstEnvDir string
	// GPU is the chip an app with GPU is given (FindGPU); nil, none.
	GPU *GPUDevice
	/* AppArmor is the profile it runs under (1.192.1, apparmor.go):
	 * AppArmorName where the machine has AppArmor and the profile is
	 * loaded, "" where it has none -- podman's default, or nothing. */
	AppArmor string
}

// DataDir is where the app keeps its own data: p.Data, or DataRoot/<id>.
func (a App) DataDir(p UnitParams) string {
	if p.Data != "" {
		return p.Data
	}
	return filepath.Join(p.DataRoot, a.ID)
}

// DataDirOn is where an app's own data goes on a disk mounted at mount.
func DataDirOn(mount, id string) string { return filepath.Join(mount, "panel-apps", id) }

// Marker starts every unit file the panel writes for an application.
const Marker = "# Written by the panel"

// systemdQuote quotes one argument for ExecStart (and the path lists):
// CheckLibrary has already refused everything that would need escaping.
func systemdQuote(s string) string {
	if strings.ContainsAny(s, " \t") {
		return `"` + s + `"`
	}
	return s
}

/* RunArgs is podman run's arguments for it, without the ones only systemd
 * makes sense of (the cid file, the cgroup, the notify socket): the
 * unit's ExecStart is these with those added, and `panelctl certify` runs
 * exactly these, so what is certified is what runs. name is the
 * container's name. */
func (a App) RunArgs(p UnitParams, name string) ([]string, error) {
	if err := a.CheckFolders(p.Folders); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(p.DataRoot) {
		return nil, errors.New("the data directory must be an absolute path")
	}
	if p.Data != "" {
		if err := CheckLibrary(p.Data); err != nil {
			return nil, fmt.Errorf("its data: %v", err)
		}
	}
	data := a.DataDir(p)
	args := []string{"--rm", "--replace", "-d", "--pull=never",
		"--name", name,
		"--label", "io.panel.module=" + Module,
		"--label", "io.panel.unit=" + a.Unit(),
		"--network", "host",
		/* Nothing to gain (review, 1.108.0): the account is not root, and
		 * with no capabilities and no_new_privs a setuid program in the
		 * image, or one a plugin brings, cannot make it so. */
		"--cap-drop=all", "--security-opt=no-new-privileges",
		/* The image's own health check off (1.132.0, decision 177): Plex's
		 * runs every five seconds, each run a systemd unit of its own,
		 * which filled the journal with starts and exits and read as the
		 * app restarting. The panel checks each app itself, by its
		 * recipe's health (Plex: /identity on 32400). */
		"--health-cmd=none",
		"--user", strconv.Itoa(p.UID) + ":" + strconv.Itoa(p.GID),
		"--volume", "/etc/localtime:/etc/localtime:ro",
	}
	/* The panel's own AppArmor profile (1.192.1, apparmor.go): podman's,
	 * letting an app signal itself where crun's profile is stacked on it. */
	if p.AppArmor != "" {
		if p.AppArmor != AppArmorName {
			return nil, fmt.Errorf("%q is not the apps' AppArmor profile", p.AppArmor)
		}
		args = append(args, "--security-opt=apparmor="+p.AppArmor)
	}
	/* The graphics chip (1.126.0): its node, and its group added so the
	 * account -- not root, no capabilities -- may open it. Nothing else of
	 * /dev. */
	if a.GPU && p.GPU != nil {
		if !gpuPath.MatchString(p.GPU.Path) || p.GPU.GID <= 0 {
			return nil, fmt.Errorf("%q is not a render node to give an app", p.GPU.Path)
		}
		args = append(args, "--device", p.GPU.Path+":"+p.GPU.Path, "--group-add", strconv.Itoa(p.GPU.GID))
	}
	for _, e := range a.Env {
		args = append(args, "--env", e.Name+"="+e.Value)
	}
	/* Named only: podman sets one only when the unit's environment has it,
	 * which is at the first start, from the add-on's file. */
	for _, e := range a.FirstEnv {
		args = append(args, "--env", e)
	}
	if a.Workdir != "" {
		args = append(args, "--workdir", a.Workdir)
	}
	if a.Entrypoint != "" {
		// One argument, as podman takes a path that is not a JSON list: the program, whole.
		args = append(args, "--entrypoint="+a.Entrypoint)
	}
	for _, d := range a.Dirs {
		args = append(args, "--volume", filepath.Join(data, d.Name)+":"+d.At)
	}
	for _, f := range a.Folders {
		mode := ":ro"
		if f.Write {
			mode = ""
		}
		args = append(args, "--volume", p.Folders[f.ID]+":"+f.At+mode)
	}
	return append(append(args, a.Ref()), a.Command...), nil
}

/* UnitFile is the unit that runs the application. Resource weights below
 * the default (100), so the router, the panel and SSH win over a transcode
 * (decision 60's "an application cannot starve the device"); MemoryHigh
 * throttles it before the kernel has to kill anything. */
func (a App) UnitFile(p UnitParams) (string, error) {
	if !filepath.IsAbs(p.Podman) {
		return "", errors.New("podman must be an absolute path")
	}
	run, err := a.RunArgs(p, a.Container())
	if err != nil {
		return "", err
	}
	args := []string{p.Podman, "run", "--cidfile=%t/%n.ctr-id", "--cgroups=split", "--sdnotify=conmon"}
	for _, r := range run {
		args = append(args, systemdQuote(r))
	}
	data := a.DataDir(p)
	mounts := []string{systemdQuote(data)}
	for _, f := range a.Folders {
		mounts = append(mounts, systemdQuote(p.Folders[f.ID]))
	}
	mem := a.MemoryHigh
	if mem == "" {
		mem = "75%"
	}

	var b strings.Builder
	w := func(format string, v ...any) { fmt.Fprintf(&b, format+"\n", v...) }
	w("%s (the Apps module, panel-installd). Rewritten when a folder", Marker)
	w("# changes or the panel moves it to a new release; removed with the app.")
	w("# Changes made here are lost.")
	w("# panel-app: %s %s %s", a.ID, a.Version, a.Ref())
	for _, f := range a.Folders {
		w("# panel-folder: %s %s", f.ID, p.Folders[f.ID])
	}
	if p.Data != "" {
		w("# panel-data: %s", p.Data)
	}
	if a.GPU && p.GPU != nil {
		// With its group (1.189.2): a group that changes is a unit behind too.
		w("# panel-gpu: %s %d", p.GPU.Path, p.GPU.GID)
	}
	// Says the unit runs it without the image's health check (1.132.0): one without is rewritten.
	w("# panel-health: none")
	// Says it waits for the machine's name servers at its start (1.137.0): one without is rewritten.
	w("# panel-dns: wait")
	if p.AppArmor != "" {
		// Says the profile it runs under (1.192.1): one without, where AppArmor is on, is rewritten.
		w("# panel-apparmor: %s %s", p.AppArmor, AppArmorRev)
	}
	if len(a.StaleFiles) > 0 {
		// Says it clears what an unclean stop left (1.189.1): one without is rewritten.
		w("# panel-stale: cleared")
	}
	w("")
	w("[Unit]")
	w("Description=%s, for the panel's Apps", a.Name)
	w("Wants=network-online.target")
	w("After=network-online.target")
	w("RequiresMountsFor=%s", strings.Join(mounts, " "))
	w("")
	w("[Service]")
	w("Environment=PODMAN_SYSTEMD_UNIT=%%n")
	w("Restart=on-failure")
	w("RestartSec=5")
	w("TimeoutStartSec=300")
	w("TimeoutStopSec=70")
	w("CPUWeight=50")
	w("IOWeight=50")
	w("MemoryHigh=%s", mem) // an argument: its % is not Printf's
	if len(a.FirstEnv) > 0 {
		// Root's, 0600; there before the first start only ("-": absent is fine).
		w("EnvironmentFile=-%s", FirstEnvPath(p.FirstEnvDir, a.ID))
	}
	/* The machine's name servers waited for (1.137.0, decision 194): the
	 * app's container takes a copy of /etc/resolv.conf when it starts, and
	 * at boot a DHCP port ("allow-hotplug", which network-online does not
	 * wait for) may not have given the machine any yet -- Plex then had
	 * none until it was restarted, and could not reach plex.tv. Two
	 * minutes at most; then it starts anyway (the panel restarts it when
	 * they come: appsModule.followDNS). */
	w("ExecStartPre=/bin/sh -c '%s'", strings.ReplaceAll(DNSWait, "$", "$$"))
	/* Each folder checked before every start (review, 1.109.0): a folder
	 * is resolved when it is chosen, but podman follows links again at
	 * each start, and a folder inside another app's -- or a person's --
	 * could be swapped for a link to / meanwhile. */
	for _, f := range a.Folders {
		w("ExecStartPre=/bin/sh -c '%s' panel-folder-check %s",
			strings.ReplaceAll(FolderCheck, "$", "$$"), systemdQuote(p.Folders[f.ID]))
	}
	/* What an unclean stop left, removed before every start (1.189.1;
	 * StaleFiles): see StaleClear. "-": a file not there, a directory not
	 * made yet, or no setpriv, does not stop the start. */
	for _, sf := range a.StaleFiles {
		full := filepath.Join(data, sf.Dir, sf.Path)
		w("ExecStartPre=-/bin/sh -c '%s' panel-stale %s %s %d %d",
			strings.ReplaceAll(StaleClear, "$", "$$"), systemdQuote(filepath.Dir(full)),
			systemdQuote(filepath.Base(full)), p.UID, p.GID)
	}
	w("ExecStart=%s", strings.Join(args, " "))
	w("ExecStop=%s stop --ignore -t 10 --cidfile=%%t/%%n.ctr-id", p.Podman)
	w("ExecStopPost=-%s rm -f --ignore -t 0 --cidfile=%%t/%%n.ctr-id", p.Podman)
	w("Type=notify")
	w("NotifyAccess=all")
	/* --cgroups=split puts conmon and the container in cgroups below the
	 * unit's, which systemd must hand over; and stopping kills the main
	 * process first, the rest after -- as Quadlet writes it (review). */
	w("Delegate=yes")
	w("KillMode=mixed")
	w("")
	w("[Install]")
	w("WantedBy=multi-user.target")
	return b.String(), nil
}

/* FolderCheck is the shell line run before each start for each folder,
 * given it as $1: a directory, with no link on its way. No single quote
 * in it: the unit quotes it with them. */
const FolderCheck = `test -d "$1" && test "$(realpath -e -- "$1")" = "$1" || ` +
	`{ echo "$1 is not the folder that was chosen: it is gone, or a link is on its way. Not started." >&2; exit 1; }`

/* StaleClear removes one of an app's StaleFiles: $1 its directory, $2 its
 * name, $3 and $4 the app's account (1.189.1). Root goes into the
 * directory, and the removal is the app's account's: so it can remove only
 * what that account could -- were the directory swapped for a link to one
 * of root's, root would follow it and the removal there be refused. Not
 * the whole removal as the account: the panel's state directory above is
 * root's alone (0700), and the account could not reach its own file. */
const StaleClear = `cd "$1" && exec /usr/bin/setpriv --reuid="$3" --regid="$4" --clear-groups /bin/rm -f -- "$2"`

/* DNSWait is the shell line run before each start (1.137.0): up to two
 * minutes for a name server in /etc/resolv.conf, then on regardless. */
const DNSWait = `i=0; while [ $i -lt 120 ] && ! grep -qs '^nameserver' /etc/resolv.conf; do sleep 1; i=$((i+1)); done; exit 0`

// Installed is what a unit file the panel wrote says about itself.
type Installed struct {
	ID, Version, Ref string
	Folders          map[string]string
	/* Data is where the app keeps its own data (1.115.0, decision 97):
	 * DataRoot/<id> unless it was moved to a disk. "" in a unit written
	 * before, which is DataRoot/<id>. */
	Data string
	// GPU is the render node the unit gives the app (1.126.0); "" none.
	GPU string
	/* GPUGID is the node's group the unit adds the app's account to
	 * (1.189.2); 0 in a unit written before, which did not say it. */
	GPUGID int
	/* NoImageHealth: the unit runs it without the image's own health check
	 * (1.132.0, decision 177). False in a unit written before. */
	NoImageHealth bool
	/* DNSWait: the unit waits for the machine's name servers at its start
	 * (1.137.0, decision 194). False in a unit written before. */
	DNSWait bool
	/* StaleCleared: the unit removes the app's StaleFiles before its start
	 * (1.189.1). False in a unit written before. */
	StaleCleared bool
	/* AppArmor is the profile the unit runs the app under (1.192.1); ""
	 * podman's default, in a unit written before or where there is none. */
	AppArmor string
	// AppArmorRev is that profile's revision (1.192.2): "" in a unit of 1.192.1.
	AppArmorRev string
}

/* ReadUnit reads the panel's lines at the top of a unit file; ok is false
 * for a file the panel did not write. A unit from 1.108 says its one folder
 * as "# panel-library:", which is Jellyfin's "media". */
func ReadUnit(text string) (Installed, bool) {
	if !strings.HasPrefix(text, Marker) {
		return Installed{}, false
	}
	in := Installed{Folders: map[string]string{}}
	for i, line := range strings.Split(text, "\n") {
		if i > 40 || line == "" {
			break
		}
		if v, ok := strings.CutPrefix(line, "# panel-app: "); ok {
			f := strings.Fields(v)
			if len(f) == 3 {
				in.ID, in.Version, in.Ref = f[0], f[1], f[2]
			}
		}
		if v, ok := strings.CutPrefix(line, "# panel-folder: "); ok {
			if id, path, ok := strings.Cut(v, " "); ok {
				in.Folders[id] = path
			}
		}
		if v, ok := strings.CutPrefix(line, "# panel-library: "); ok {
			in.Folders["media"] = v
		}
		if v, ok := strings.CutPrefix(line, "# panel-data: "); ok {
			in.Data = v
		}
		if v, ok := strings.CutPrefix(line, "# panel-gpu: "); ok {
			path, gid, _ := strings.Cut(v, " ")
			in.GPU = path
			in.GPUGID, _ = strconv.Atoi(gid)
		}
		if line == "# panel-health: none" {
			in.NoImageHealth = true
		}
		if line == "# panel-dns: wait" {
			in.DNSWait = true
		}
		if line == "# panel-stale: cleared" {
			in.StaleCleared = true
		}
		if v, ok := strings.CutPrefix(line, "# panel-apparmor: "); ok {
			in.AppArmor, in.AppArmorRev, _ = strings.Cut(v, " ")
		}
	}
	return in, in.ID != ""
}
