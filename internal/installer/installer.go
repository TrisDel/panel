/* Package installer runs what the broker may not once it is confined: a
 * module's packages installed or removed, and the panel upgraded (1.104.0;
 * design/appliances.md, decision 54).
 *
 * # WHY A SEPARATE PROCESS
 *
 * The broker is confined with Landlock from 1.104.0, and whatever a
 * confined process starts is confined with it, for life. A package's
 * maintainer scripts write anywhere -- /usr, /opt, /var/lib -- and an
 * upgrade replaces the panel's own binaries in /usr/local/sbin. Granting
 * the broker those would leave nothing worth confining. So panel-installd,
 * started by the master and NOT confined, does exactly these jobs, and the
 * broker asks it to.
 *
 * # NOT A ROOT COMMAND RUNNER
 *
 * The installer takes a fixed set of jobs -- Ops, below -- and builds every
 * command line itself. Nothing a caller sends reaches apt as an option: a
 * package name must look like one (pkgRE), and there is no way to say "-o"
 * at all, which matters because apt's options include
 * APT::Update::Pre-Invoke, a shell command run as root. An upgrade is
 * staged from the fixed spool by the installer itself, and the broker
 * cannot write the spool, the staged release, WorkDir or sbin.
 *
 * WHAT THAT DOES NOT COVER, YET. The confined broker may still write /etc
 * (1.104.0), and the installer runs apt, which reads /etc/apt, and reads
 * panel.conf for its paths. So a broker made to write a chosen file under
 * /etc could still have root run something outside its sandbox. Narrowing
 * /etc is the next step (HANDOVER); until then this is a limit on the
 * broker's mistakes elsewhere, not a wall.
 *
 * Only the broker may ask: the installer answers a connection only when the
 * master says the process on the other end is the broker it started
 * (package whois, decision 53).
 *
 * # LOCAL AND REMOTE
 *
 * Local does the work. The installer serves it (Serve); the broker uses it
 * through Client. A broker started by hand, with no master and so no
 * installer, uses Local in-process -- it is not confined then either.
 */
package installer

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"

	"panel/internal/pkgbundle"
)

// Ops is every job the installer does.
type Ops interface {
	// Configure finishes anything dpkg left half-done: dpkg --configure -a.
	Configure(ctx context.Context) (string, error)
	/* OpenBundle unpacks the uploaded bundle from the fixed spool, checks
	 * it is for this module, machine and release, and points a private apt
	 * configuration at it. problem is "" on success. */
	OpenBundle(ctx context.Context, module string, pkgs []string) (meta pkgbundle.Meta, problem string)
	// CheckBundle checks the index apt accepted from the bundle (after an
	// update with Source "bundle"); "" when it is fit to install from.
	CheckBundle() string
	// CleanBundle removes everything of an unpacked bundle.
	CleanBundle()
	/* Apt runs apt-get as the request says. progress, if not nil, is told
	 * apt's progress as it goes. An install holds every service start
	 * (policy-rc.d) while it runs. */
	Apt(ctx context.Context, r AptRequest, progress func(string)) (string, error)
	/* Upgrade is one of the panel's own upgrade jobs: stage, apply,
	 * discard, confirm, rollback, revert (UpgradeOps), asked for by the
	 * person named by (for the log). It answers as the core.upgrade.*
	 * verbs do, with ok and problem. */
	Upgrade(ctx context.Context, op, by string, args json.RawMessage) (map[string]any, error)
	/* App sets up or removes one of the panel's applications in a
	 * container (1.108.0; apps.go): its account, directories, image and
	 * unit. progress, if not nil, is told each step and podman's lines. */
	App(ctx context.Context, r AppRequest, progress func(string)) (string, error)
	/* Disk formats, mounts or ejects a disk for the NAS module (1.115.0;
	 * disks.go). progress, if not nil, is told each step. */
	Disk(ctx context.Context, r DiskRequest, progress func(string)) (string, error)
	/* DoH sets encrypted DNS up (1.127.0; doh.go): dnscrypt-proxy's
	 * configuration written as the panel's, and its socket and service
	 * started. The package itself is installed first, with Apt. */
	DoH(ctx context.Context) (string, error)
	/* OS installs Debian's updates ("install") or only looks at whether a
	 * restart is needed ("check") (1.129.0; osupdate.go). The string is a
	 * line saying what happened, or apt's output when it failed. */
	OS(ctx context.Context, op string, progress func(string)) (OSResult, string, error)
	/* Machine puts this machine onto a disk (1.139.0; machine.go):
	 * panelctl install, its lines as progress. */
	Machine(ctx context.Context, r MachineRequest, progress func(string)) (string, error)
}

// AptRequest is one run of apt-get.
type AptRequest struct {
	Kind     string   `json:"kind"`               // update, install, remove, purge
	Simulate bool     `json:"simulate,omitempty"` // -s: say what would happen
	Source   string   `json:"source,omitempty"`   // "" or "internet": the machine's own; "bundle"
	Packages []string `json:"packages,omitempty"`
}

/* pkgRE is a Debian package name (Policy 5.6.1): lower case letters,
 * digits, + - and ., starting with a letter or digit, at least two long.
 * Nothing starting with "-" can pass, so no name is read as an option. */
var pkgRE = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]{1,99}$`)

// moduleRE is a module id, as the broker checks it.
var moduleRE = regexp.MustCompile(`^[a-z][a-z0-9_]{1,15}$`)

// UpgradeOps are the upgrade jobs, in the order a person meets them.
var UpgradeOps = []string{"stage", "apply", "discard", "confirm", "rollback", "revert"}

func isUpgradeOp(op string) bool {
	for _, o := range UpgradeOps {
		if o == op {
			return true
		}
	}
	return false
}

// CheckPackages refuses anything that is not a list of package names.
func CheckPackages(pkgs []string) error {
	if len(pkgs) == 0 {
		return fmt.Errorf("no packages named")
	}
	if len(pkgs) > 64 {
		return fmt.Errorf("too many packages named")
	}
	for _, p := range pkgs {
		if !pkgRE.MatchString(p) {
			return fmt.Errorf("%q is not a package name", p)
		}
	}
	return nil
}

// Check refuses a request the installer does not do.
func (r AptRequest) Check() error {
	switch r.Source {
	case "", "internet", "bundle":
	default:
		return fmt.Errorf("packages come from the internet or a bundle, not %q", r.Source)
	}
	switch r.Kind {
	case "update":
		if len(r.Packages) > 0 || r.Simulate {
			return fmt.Errorf("an update names no packages")
		}
		return nil
	case "install":
		return CheckPackages(r.Packages)
	case "remove", "purge":
		if r.Source == "bundle" {
			return fmt.Errorf("nothing is removed through a bundle")
		}
		return CheckPackages(r.Packages)
	}
	return fmt.Errorf("apt is not asked to %q here", r.Kind)
}

/* args is apt-get's command line for the request -- built here, whole,
 * from the kind and the checked names. The same lines the broker ran
 * before 1.104.0. */
func (r AptRequest) args() []string {
	switch r.Kind {
	case "update":
		return []string{"update"}
	case "install":
		a := append([]string{"install", "-y", "--no-install-recommends", "--no-remove",
			"-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold",
			"--"}, r.Packages...)
		if r.Simulate {
			a = append([]string{"-s"}, a...)
		}
		return a
	default: // remove, purge
		first := "-y"
		if r.Simulate {
			first = "-s"
		}
		return append([]string{first, r.Kind, "--"}, r.Packages...)
	}
}
