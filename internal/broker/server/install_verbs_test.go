package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/installer"
	"panel/internal/pkgbundle"
)

/* The install job (1.94.0), against a fake apt-get and dpkg played by this
 * test binary (TestFakeAptTool): they keep a dpkg status file, speak
 * apt's status protocol on fd 3, and fail or linger when a file says so.
 * The real apt, with a real signed repository, is exercised by
 * TestARealBundleThroughRealApt when PANEL_REAL_APT=1. */

func TestFakeAptTool(t *testing.T) {
	root := os.Getenv("PANEL_FAKE_APT")
	if root == "" {
		t.Skip("run as a tool by the tests below")
	}
	args := os.Args
	for i, a := range args {
		if a == "--" {
			args = args[i+1:]
			break
		}
	}
	f, _ := os.OpenFile(filepath.Join(root, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	line := strings.Join(args, " ")
	if c := os.Getenv("APT_CONFIG"); c != "" {
		b, _ := os.ReadFile(c)
		line += " APT_CONFIG{" + strings.ReplaceAll(string(b), "\n", " ") + "}"
	}
	fmt.Fprintln(f, line)
	f.Close()
	if code := fakeApt(root, args[0], args[1:]); code != 0 {
		os.Exit(code)
	}
	os.Exit(0)
}

func has(root, name string) bool {
	_, err := os.Stat(filepath.Join(root, name))
	return err == nil
}

func fakeApt(root, tool string, args []string) int {
	status := filepath.Join(root, "status")
	if tool == "apt-cache" {
		if has(root, "cache-fails") {
			return 100
		}
		/* Every package after "--", as apt-cache says them; one called
		 * unknown-* is not in the lists, which makes it fail, saying the
		 * rest. A file "cache-slow" makes each run take a second. */
		if has(root, "cache-slow") {
			time.Sleep(time.Second)
		}
		os.WriteFile(filepath.Join(root, "cache-runs"), append(readOr(filepath.Join(root, "cache-runs")), '.'), 0o644)
		code := 0
		after := false
		for _, a := range args {
			if a == "--" {
				after = true
				continue
			}
			if !after {
				continue
			}
			if strings.HasPrefix(a, "unknown-") {
				code = 100
				continue
			}
			fmt.Println("Package: " + a + "\nVersion: 1\nSize: 1234\n")
		}
		return code
	}
	if tool == "dpkg" {
		if len(args) > 0 && args[0] == "--print-architecture" {
			fmt.Println("arm64")
		}
		return 0
	}
	// apt-get: find the verb and the packages after "--".
	var verb string
	var pkgs []string
	sim := false
	opt := map[string]string{}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-o":
			i++
			if k, v, ok := strings.Cut(args[i], "="); ok {
				opt[k] = v
			}
		case "-s":
			sim = true
		case "--":
			pkgs = args[i+1:]
			i = len(args)
		default:
			if !strings.HasPrefix(args[i], "-") && verb == "" {
				verb = args[i]
			}
		}
	}
	switch verb {
	case "update":
		if has(root, "fail-update") {
			fmt.Println("E: Could not resolve 'deb.debian.org'")
			return 100
		}
		if b, err := os.ReadFile(filepath.Join(root, "update-says")); err == nil {
			fmt.Println(string(b))
		}
		/* Pointed at a bundle: "verify" its InRelease into the lists, as
		 * apt does -- unless the test says the signature is bad. */
		if list := opt["Dir::Etc::SourceList"]; list != "" && !has(root, "bad-signature") {
			b, _ := os.ReadFile(list)
			f := strings.Fields(string(b)) // deb [signed-by=K arch=A] file:DIR SUITE COMP
			var dir, suite string
			for i, w := range f {
				if strings.HasPrefix(w, "file:") && i+1 < len(f) {
					dir, suite = strings.TrimPrefix(w, "file:"), f[i+1]
				}
			}
			rel, err := os.ReadFile(filepath.Join(dir, "dists", suite, "InRelease"))
			if err != nil {
				fmt.Println("E: no InRelease")
				return 100
			}
			os.WriteFile(filepath.Join(opt["Dir::State::Lists"], "_x_dists_"+suite+"_InRelease"), rel, 0o644)
		}
		if has(root, "bad-signature") {
			fmt.Println("W: GPG error: file:/x trixie InRelease: NO_PUBKEY 0123")
			fmt.Println("E: The repository 'file:/x trixie InRelease' is not signed.")
			return 100
		}
	case "install":
		if sim {
			for _, p := range append(append([]string{}, pkgs...), "libfake-dep") {
				fmt.Println("Inst " + p + " (1.0 Debian:13/stable [arm64])")
			}
			return 0
		}
		if has(root, "slow") {
			time.Sleep(700 * time.Millisecond)
		}
		// Services must be held while packages install.
		if b, err := os.ReadFile(filepath.Join(root, "policy-rc.d")); err == nil && strings.Contains(string(b), "exit 101") {
			os.WriteFile(filepath.Join(root, "was-held"), nil, 0o644)
		}
		fd3 := os.NewFile(3, "status")
		if fd3 != nil {
			fmt.Fprintln(fd3, "dlstatus:1:50:Retrieving file 1 of 2")
			fmt.Fprintln(fd3, "pmstatus:"+pkgs[0]+":60:Installing "+pkgs[0])
		}
		if has(root, "fail-install") {
			fmt.Println("E: Unable to locate package " + pkgs[0])
			return 100
		}
		add := append(append([]string{}, pkgs...), "libfake-dep")
		if b, err := os.ReadFile(filepath.Join(root, "install-also")); err == nil {
			add = append(add, strings.TrimSpace(string(b)))
		}
		b, _ := os.ReadFile(status)
		for _, p := range add {
			b = append(b, []byte("Package: "+p+"\nStatus: install ok installed\n\n")...)
		}
		os.WriteFile(status, b, 0o644)
		if has(root, "die-after-install") {
			// Installed, then cut off before apt returned: a crash.
			os.Remove(filepath.Join(root, "die-after-install"))
			fmt.Println("E: Sub-process /usr/bin/dpkg received signal 9")
			return 100
		}
		if b, err := os.ReadFile(filepath.Join(root, "install-says")); err == nil {
			fmt.Println(string(b))
		}
	case "remove", "purge":
		if sim {
			for _, p := range pkgs {
				fmt.Println("Remv " + p + " [1.0]")
			}
			if b, err := os.ReadFile(filepath.Join(root, "extra-removal")); err == nil {
				fmt.Println("Remv " + strings.TrimSpace(string(b)) + " [2.0]")
			}
			return 0
		}
		b, _ := os.ReadFile(status)
		var keep []string
		for _, st := range strings.Split(string(b), "\n\n") {
			drop := false
			for _, p := range pkgs {
				if strings.HasPrefix(st, "Package: "+p+"\n") {
					drop = true
				}
			}
			if !drop && strings.TrimSpace(st) != "" {
				keep = append(keep, st)
			}
		}
		os.WriteFile(status, []byte(strings.Join(keep, "\n\n")+"\n\n"), 0o644)
	}
	return 0
}

type installFixture struct {
	root string
	gate *ModuleGate
	in   *Installer
	reg  *Registry
	cfg  InstallConfig
}

/* throughInstaller runs the fixture's jobs through panel-installd's line
 * rather than in this process; TestTheJobsAreTheSameThroughTheInstaller. */
var throughInstaller bool

func newInstallFixture(t *testing.T) *installFixture {
	t.Helper()
	quietAtEnd(t) // 1.138.1: its windows stopped and its background work waited for at its end
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "status"),
		[]byte("Package: iproute2\nStatus: install ok installed\n\n"), 0o644)
	tool := func(name string) string {
		p := filepath.Join(root, "bin", name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("#!/bin/sh\nPANEL_FAKE_APT='"+root+"' exec '"+os.Args[0]+
			"' -test.run='^TestFakeAptTool$' -- "+name+" \"$@\"\n"), 0o755)
		return p
	}
	os.WriteFile(filepath.Join(root, "os-release"), []byte("ID=debian\nVERSION_CODENAME=trixie\n"), 0o644)
	os.WriteFile(filepath.Join(root, "keyring.gpg"), []byte("keys"), 0o644)
	gate := NewModuleGate(ModulesConfig{
		StatePath: filepath.Join(root, "modules", "state.json"),
		Modules: []ModuleInfo{
			{ID: "fw", Name: "Firewall", Base: true},
			{ID: "vpn", Name: "VPN", Packages: []string{"wireguard-tools"}},
			// Another module that shares the dependency, so removal must keep it.
			{ID: "other", Name: "Other", Packages: []string{"libfake-dep"}},
		},
		DpkgStatus: filepath.Join(root, "status"),
		Logger:     log.New(io.Discard, "", 0),
	})
	cfg := InstallConfig{
		StateDir: filepath.Join(root, "modules"), Spool: filepath.Join(root, "spool", "bundle.tar.gz"),
		WorkDir: filepath.Join(root, "cache"), SystemLists: filepath.Join(root, "lists"),
		Keyring: filepath.Join(root, "keyring.gpg"), OSRelease: filepath.Join(root, "os-release"),
		PolicyRcd: filepath.Join(root, "policy-rc.d"),
		AptGet:    tool("apt-get"), AptCache: tool("apt-cache"), Dpkg: tool("dpkg"),
		Logger: log.New(io.Discard, "", 0),
	}
	if throughInstaller {
		/* The installer on its own socket, as under the master: the same
		 * Local, reached over the line (1.104.0). */
		local := installer.NewLocal(installer.Config{
			WorkDir: cfg.WorkDir, SystemLists: cfg.SystemLists, BundleSpool: cfg.Spool,
			UploadUID: cfg.SpoolUID, Keyring: cfg.Keyring, OSRelease: cfg.OSRelease,
			PolicyRcd: cfg.PolicyRcd, AptGet: cfg.AptGet, Dpkg: cfg.Dpkg, Logger: cfg.Logger,
		})
		sock := filepath.Join(root, "installer.sock")
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		go installer.Serve(ln, local, func(int32, uint32) error { return nil }, log.New(io.Discard, "", 0))
		cfg.Ops = &installer.Client{Path: sock}
	}
	in := NewInstaller(cfg, gate)
	reg := NewRegistry()
	RegisterInstallVerbs(reg, in)
	in.cfg.defaults()
	return &installFixture{root: root, gate: gate, in: in, reg: reg, cfg: in.cfg}
}

func (f *installFixture) call(t *testing.T, verb string, args any) map[string]any {
	t.Helper()
	v, _ := f.reg.Lookup(verb)
	raw, _ := json.Marshal(args)
	got, err := v.Run(context.Background(), proto.Request{Verb: verb, Args: raw, Actor: proto.Actor{User: "robin"}})
	if err != nil {
		t.Fatalf("%s: %v", verb, err)
	}
	b, _ := json.Marshal(got)
	var m map[string]any
	json.Unmarshal(b, &m)
	return m
}

// wait returns the job once it has finished.
func (f *installFixture) wait(t *testing.T) *Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if j := f.in.Current(); j != nil && j.State != "running" {
			return j
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the job never finished")
	return nil
}

func (f *installFixture) installed(t *testing.T) map[string]bool {
	t.Helper()
	m, err := dpkgInstalled(filepath.Join(f.root, "status"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func stepStates(j *Job) string {
	var s []string
	for _, st := range j.Steps {
		s = append(s, st.State)
	}
	return strings.Join(s, ",")
}

func TestInstallingFromTheInternetInstallsHoldsServicesAndEnables(t *testing.T) {
	f := newInstallFixture(t)
	f.gate.set(context.Background(), proto.Actor{User: "x"}, "vpn", false) // off, as a module with no packages is
	got := f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	if got["ok"] != true {
		t.Fatalf("refused: %v", got)
	}
	j := f.wait(t)
	if j.State != "done" {
		t.Fatalf("job %s: %s (%s)", j.State, j.Problem, stepStates(j))
	}
	if !f.installed(t)["wireguard-tools"] {
		t.Error("the package was not installed")
	}
	if !f.gate.Enabled("vpn") {
		t.Error("the module was not enabled afterwards")
	}
	if !has(f.root, "was-held") {
		t.Error("services were not held while packages installed")
	}
	if _, err := os.Stat(f.cfg.PolicyRcd); err == nil {
		t.Error("the hold on services was left in place")
	}
	rec := f.in.loadInstalled()["vpn"]
	if strings.Join(rec, ",") != "libfake-dep,wireguard-tools" {
		t.Errorf("recorded as installed by the panel: %v", rec)
	}
	calls := string(mustRead(t, filepath.Join(f.root, "calls")))
	for _, want := range []string{"--no-install-recommends", "APT::Status-Fd=3", "-- wireguard-tools"} {
		if !strings.Contains(calls, want) {
			t.Errorf("apt was not run with %q:\n%s", want, calls)
		}
	}
}

func TestAFailureSaysWhereAndRetryFinishesIt(t *testing.T) {
	f := newInstallFixture(t)
	os.WriteFile(filepath.Join(f.root, "fail-update"), nil, 0o644)
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	j := f.wait(t)
	if j.State != "failed" || !strings.Contains(j.Problem, "Could not resolve") {
		t.Fatalf("job: %s %q", j.State, j.Problem)
	}
	if j.Steps[2].State != "failed" || j.Steps[3].State != "pending" {
		t.Errorf("the failed step is not the one that failed: %s", stepStates(j))
	}
	if f.installed(t)["wireguard-tools"] {
		t.Error("installed anyway")
	}
	os.Remove(filepath.Join(f.root, "fail-update"))
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	if j := f.wait(t); j.State != "done" {
		t.Fatalf("retry: %s %s", j.State, j.Problem)
	}
}

func TestOneJobAtATime(t *testing.T) {
	f := newInstallFixture(t)
	os.WriteFile(filepath.Join(f.root, "slow"), nil, 0o644)
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	got := f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	if got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), "already being installed") {
		t.Errorf("a second job started: %v", got)
	}
	f.wait(t)
}

func TestARestartMidJobLeavesItFailedAndRetryable(t *testing.T) {
	f := newInstallFixture(t)
	j := Job{ID: "1", Module: "vpn", Name: "VPN", Action: "install", State: "running",
		Steps: []Step{{Text: "Installing", State: "running"}}}
	b, _ := json.Marshal(j)
	os.WriteFile(filepath.Join(f.cfg.StateDir, "job.json"), b, 0o640)
	os.WriteFile(f.cfg.PolicyRcd, []byte("#!/bin/sh\n"+policyMarker+"\nexit 101\n"), 0o755)

	in := NewInstaller(f.cfg, f.gate)
	got := in.Current()
	if got.State != "failed" || !strings.Contains(got.Problem, "restarted") || got.Steps[0].State != "failed" {
		t.Errorf("after a restart: %+v", got)
	}
	if _, err := os.Stat(f.cfg.PolicyRcd); err == nil {
		t.Error("the hold a crash left on services was not taken off")
	}
}

func TestSomebodysOwnPolicyRcdIsLeftAlone(t *testing.T) {
	f := newInstallFixture(t)
	os.WriteFile(f.cfg.PolicyRcd, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	f.wait(t)
	if b, err := os.ReadFile(f.cfg.PolicyRcd); err != nil || string(b) != "#!/bin/sh\nexit 0\n" {
		t.Errorf("a policy-rc.d the panel did not write was changed or removed: %q %v", b, err)
	}
}

/* --- bundles ----------------------------------------------------------- */

const testRelease = "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\nOrigin: Debian\nCodename: trixie\n" +
	"Date: Sat, 06 Sep 2025 09:45:12 UTC\n-----BEGIN PGP SIGNATURE-----\n"

func writeBundle(t *testing.T, path string, meta pkgbundle.Meta, release ...string) {
	t.Helper()
	rel := testRelease
	if len(release) > 0 {
		rel = release[0]
	}
	os.MkdirAll(filepath.Dir(path), 0o755)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	mb, _ := json.Marshal(meta)
	for name, body := range map[string]string{
		"bundle.json": string(mb),
		"repo/dists/" + meta.Suite + "/InRelease": rel,
		"repo/pool/main/w/wg/wg.deb":              "deb",
	} {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	os.WriteFile(path, buf.Bytes(), 0o640)
}

func TestABundleIsInstalledFromItselfTrustingOnlyDebiansKey(t *testing.T) {
	f := newInstallFixture(t)
	writeBundle(t, f.cfg.Spool, pkgbundle.Meta{Format: 1, Module: "vpn", Packages: []string{"wireguard-tools"},
		Suite: "trixie", Components: []string{"main"}, Arch: "arm64"})
	if got := f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "bundle"}); got["ok"] != true {
		t.Fatalf("refused: %v", got)
	}
	j := f.wait(t)
	if j.State != "done" {
		t.Fatalf("job %s: %s (%s)", j.State, j.Problem, stepStates(j))
	}
	calls := string(mustRead(t, filepath.Join(f.root, "calls")))
	for _, want := range []string{"Dir::Etc::SourceList=", "Dir::Etc::SourceParts=", "Dir::State::Lists="} {
		if strings.Count(calls, want) < 2 {
			t.Errorf("update and install were not both pointed at the bundle alone (%s):\n%s", want, calls)
		}
	}
	if _, err := os.Stat(f.cfg.Spool); err == nil {
		t.Error("the upload was left behind")
	}
}

func TestABundleForAnotherMachineIsRefusedBeforeApt(t *testing.T) {
	for name, meta := range map[string]pkgbundle.Meta{
		"arch":   {Format: 1, Module: "vpn", Packages: []string{"wireguard-tools"}, Suite: "trixie", Components: []string{"main"}, Arch: "amd64"},
		"suite":  {Format: 1, Module: "vpn", Packages: []string{"wireguard-tools"}, Suite: "bookworm", Components: []string{"main"}, Arch: "arm64"},
		"module": {Format: 1, Module: "nas", Packages: []string{"samba"}, Suite: "trixie", Components: []string{"main"}, Arch: "arm64"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newInstallFixture(t)
			writeBundle(t, f.cfg.Spool, meta)
			f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "bundle"})
			j := f.wait(t)
			if j.State != "failed" || j.Steps[1].State != "failed" {
				t.Fatalf("job: %s %q (%s)", j.State, j.Problem, stepStates(j))
			}
			if b, _ := os.ReadFile(filepath.Join(f.root, "calls")); strings.Contains(string(b), "apt-get") {
				t.Errorf("apt ran for a bundle that was not for this machine:\n%s", b)
			}
		})
	}
}

/* --- removal ----------------------------------------------------------- */

func TestRemovingTakesOnlyWhatThePanelInstalled(t *testing.T) {
	f := newInstallFixture(t)
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	f.wait(t)

	if got := f.call(t, "core.modules.remove", map[string]any{"id": "vpn", "confirm": "VPN"}); got["ok"] != false {
		t.Errorf("removed without the name typed: %v", got)
	}
	f.call(t, "core.modules.remove", map[string]any{"id": "vpn", "confirm": "vpn"})
	j := f.wait(t)
	if j.State != "done" {
		t.Fatalf("remove: %s %s (%s)", j.State, j.Problem, stepStates(j))
	}
	inst := f.installed(t)
	if inst["wireguard-tools"] {
		t.Error("the module's package is still installed")
	}
	if !inst["libfake-dep"] {
		t.Error("a package another module lists was removed")
	}
	if !inst["iproute2"] {
		t.Error("a package the panel never installed was removed")
	}
	if f.gate.Enabled("vpn") {
		t.Error("the module is still enabled")
	}
}

func TestNothingIsRemovedIfAptWouldTakeMore(t *testing.T) {
	f := newInstallFixture(t)
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	f.wait(t)
	os.WriteFile(filepath.Join(f.root, "extra-removal"), []byte("somebodys-tool"), 0o644)
	f.call(t, "core.modules.remove", map[string]any{"id": "vpn", "confirm": "vpn"})
	j := f.wait(t)
	if j.State != "failed" || !strings.Contains(j.Problem, "somebodys-tool") {
		t.Fatalf("remove: %s %q", j.State, j.Problem)
	}
	if !f.installed(t)["wireguard-tools"] {
		t.Error("packages were removed although apt would have taken something else too")
	}
	// Nothing else changed either (review, 1.94.0): still on, settings kept.
	if !f.gate.Enabled("vpn") {
		t.Error("the module was disabled although nothing could be removed")
	}
}

func TestARefusedRemovalDeletesNoSettings(t *testing.T) {
	f := newInstallFixture(t)
	purged := false
	f.gate.SetHooks("vpn", ModuleHooks{Purge: func(context.Context) (string, error) {
		purged = true
		return "", nil
	}})
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	f.wait(t)
	os.WriteFile(filepath.Join(f.root, "extra-removal"), []byte("somebodys-tool"), 0o644)
	f.call(t, "core.modules.remove", map[string]any{"id": "vpn", "confirm": "vpn", "purge": true})
	if j := f.wait(t); j.State != "failed" || purged || !f.gate.Enabled("vpn") {
		t.Fatalf("remove: %s %q purged=%v enabled=%v", j.State, j.Problem, purged, f.gate.Enabled("vpn"))
	}
}

func TestPurgeCallsTheModulesOwnHook(t *testing.T) {
	f := newInstallFixture(t)
	purged := false
	f.gate.SetHooks("vpn", ModuleHooks{Purge: func(context.Context) (string, error) {
		purged = true
		return "the tunnel's configuration and keys", nil
	}})
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	f.wait(t)
	f.call(t, "core.modules.remove", map[string]any{"id": "vpn", "confirm": "vpn", "purge": true})
	if j := f.wait(t); j.State != "done" || !purged {
		t.Fatalf("purge: %s %s purged=%v", j.State, j.Problem, purged)
	}
	// And without purge, settings are kept.
	purged = false
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	f.wait(t)
	f.call(t, "core.modules.remove", map[string]any{"id": "vpn", "confirm": "vpn"})
	f.wait(t)
	if purged {
		t.Error("settings were deleted without being asked")
	}
}

/* --- the review's findings (1.94.0) ------------------------------------ */

func bundleFixture(t *testing.T, release ...string) *installFixture {
	f := newInstallFixture(t)
	writeBundle(t, f.cfg.Spool, pkgbundle.Meta{Format: 1, Module: "vpn", Packages: []string{"wireguard-tools"},
		Suite: "trixie", Components: []string{"main"}, Arch: "arm64"}, release...)
	return f
}

func (f *installFixture) bundleJob(t *testing.T) *Job {
	t.Helper()
	if got := f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "bundle"}); got["ok"] != true {
		t.Fatalf("refused: %v", got)
	}
	j := f.wait(t)
	if _, err := os.Stat(filepath.Join(f.cfg.WorkDir, "bundle")); err == nil {
		t.Errorf("the unpacked bundle was left behind (%s)", j.State)
	}
	if _, err := os.Stat(filepath.Join(f.cfg.WorkDir, "apt")); err == nil {
		t.Errorf("apt's lists for the bundle were left behind (%s)", j.State)
	}
	return j
}

func TestASpoolThatIsALinkIsNotFollowed(t *testing.T) {
	f := newInstallFixture(t)
	real := filepath.Join(f.root, "elsewhere.tar.gz")
	writeBundle(t, real, pkgbundle.Meta{Format: 1, Module: "vpn", Packages: []string{"wireguard-tools"},
		Suite: "trixie", Components: []string{"main"}, Arch: "arm64"})
	os.MkdirAll(filepath.Dir(f.cfg.Spool), 0o755)
	os.Symlink(real, f.cfg.Spool)
	j := f.bundleJob(t)
	if j.State != "failed" || !strings.Contains(j.Problem, "link") {
		t.Fatalf("job: %s %q", j.State, j.Problem)
	}
	if b, _ := os.ReadFile(filepath.Join(f.root, "calls")); strings.Contains(string(b), "apt-get") {
		t.Errorf("apt ran:\n%s", b)
	}
}

func TestABundleIsInstalledWithAptsTrustPinned(t *testing.T) {
	f := bundleFixture(t)
	if j := f.bundleJob(t); j.State != "done" {
		t.Fatalf("job %s: %s (%s)", j.State, j.Problem, stepStates(j))
	}
	calls := string(mustRead(t, filepath.Join(f.root, "calls")))
	for _, want := range []string{"Acquire::AllowInsecureRepositories=false",
		"Acquire::AllowDowngradeToInsecureRepositories=false", "APT::Get::AllowUnauthenticated=false",
		"Acquire::Check-Valid-Until=true", "Dir::Etc::Preferences=/dev/null",
		"Dir::Etc::PreferencesParts=", "--no-remove"} {
		if !strings.Contains(calls, want) {
			t.Errorf("apt was not run with %q", want)
		}
	}
	if strings.Contains(calls, "Sandbox::User") {
		t.Error("apt's own sandbox was switched off")
	}
	/* Its own configuration, not the machine's (1.94.2): on the Pi, the
	 * machine's asked the bundle for translations it does not carry. */
	for _, line := range strings.Split(strings.TrimSpace(calls), "\n") {
		if !strings.Contains(line, "apt-get") || !strings.Contains(line, "Dir::State::Lists=") {
			continue
		}
		if !strings.Contains(line, `Dir::Etc::Main "/dev/null"`) || !strings.Contains(line, "Dir::Etc::Parts") ||
			!strings.Contains(line, `Acquire::Languages { "none"; }`) {
			t.Errorf("apt read the machine's configuration for a bundle: %s", line)
		}
	}
}

func TestABundleAptDoesNotTrustIsRefused(t *testing.T) {
	t.Run("bad signature", func(t *testing.T) {
		f := bundleFixture(t)
		os.WriteFile(filepath.Join(f.root, "bad-signature"), nil, 0o644)
		if j := f.bundleJob(t); j.State != "failed" || !strings.Contains(j.Problem, "not signed by Debian") {
			t.Fatalf("job: %s %q", j.State, j.Problem)
		}
	})
	t.Run("a warning only", func(t *testing.T) {
		f := bundleFixture(t)
		os.WriteFile(filepath.Join(f.root, "update-says"),
			[]byte("W: The repository 'file:/x trixie InRelease' is not signed."), 0o644)
		if j := f.bundleJob(t); j.State != "failed" || !strings.Contains(j.Problem, "not signed by Debian") {
			t.Fatalf("job: %s %q", j.State, j.Problem)
		}
		if f.installed(t)["wireguard-tools"] {
			t.Error("installed from a source apt called unsigned")
		}
	})
	t.Run("unauthenticated packages", func(t *testing.T) {
		f := bundleFixture(t)
		os.WriteFile(filepath.Join(f.root, "install-says"),
			[]byte("WARNING: The following packages cannot be authenticated!"), 0o644)
		if j := f.bundleJob(t); j.State != "failed" {
			t.Fatalf("job: %s %q", j.State, j.Problem)
		}
	})
}

func TestABundleSignedForAnotherReleaseIsRefused(t *testing.T) {
	f := bundleFixture(t, strings.Replace(testRelease, "Codename: trixie", "Codename: bookworm", 1))
	j := f.bundleJob(t)
	if j.State != "failed" || !strings.Contains(j.Problem, "for Debian bookworm") {
		t.Fatalf("job: %s %q", j.State, j.Problem)
	}
	if f.installed(t)["wireguard-tools"] {
		t.Error("installed from another release's index")
	}
}

func TestABundleOlderThanTheMachinesListsIsRefused(t *testing.T) {
	newer := strings.Replace(testRelease, "Sat, 06 Sep 2025", "Sat, 01 Nov 2025", 1)
	f := bundleFixture(t)
	os.MkdirAll(f.cfg.SystemLists, 0o755)
	os.WriteFile(filepath.Join(f.cfg.SystemLists, "deb.debian.org_debian_dists_trixie_InRelease"), []byte(newer), 0o644)
	j := f.bundleJob(t)
	if j.State != "failed" || !strings.Contains(j.Problem, "older than") {
		t.Fatalf("job: %s %q", j.State, j.Problem)
	}

	// Another archive's index for the same release says nothing about Debian's.
	f = bundleFixture(t)
	os.MkdirAll(f.cfg.SystemLists, 0o755)
	os.WriteFile(filepath.Join(f.cfg.SystemLists, "archive.raspberrypi.com_debian_dists_trixie_InRelease"),
		[]byte(strings.Replace(newer, "Origin: Debian", "Origin: Raspberry Pi Foundation", 1)), 0o644)
	// And an older one of Debian's is no obstacle.
	os.WriteFile(filepath.Join(f.cfg.SystemLists, "deb.debian.org_debian_dists_trixie_InRelease"),
		[]byte(strings.Replace(testRelease, "Sat, 06 Sep 2025", "Sat, 09 Aug 2025", 1)), 0o644)
	if j := f.bundleJob(t); j.State != "done" {
		t.Fatalf("job: %s %q", j.State, j.Problem)
	}
}

func TestACrashMidInstallStillRecordsWhatThePanelInstalled(t *testing.T) {
	f := newInstallFixture(t)
	os.WriteFile(filepath.Join(f.root, "die-after-install"), nil, 0o644)
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	if j := f.wait(t); j.State != "failed" {
		t.Fatalf("job: %s", j.State)
	}
	// Retry: the packages are there already, and were still the panel's.
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	if j := f.wait(t); j.State != "done" {
		t.Fatalf("retry: %s %s", j.State, j.Problem)
	}
	if rec := f.in.loadInstalled()["vpn"]; strings.Join(rec, ",") != "libfake-dep,wireguard-tools" {
		t.Errorf("recorded as the panel's: %v", rec)
	}
}

func TestOnlyWhatAptPlannedIsRecorded(t *testing.T) {
	/* Something else installed alongside -- by hand, or by another tool,
	 * while the job ran -- is not the panel's to remove later. */
	f := newInstallFixture(t)
	b, _ := os.ReadFile(filepath.Join(f.root, "status"))
	os.WriteFile(filepath.Join(f.root, "status"), b, 0o644)
	os.WriteFile(filepath.Join(f.root, "install-also"), []byte("somebodys-tool"), 0o644)
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	if j := f.wait(t); j.State != "done" {
		t.Fatalf("job: %s %s", j.State, j.Problem)
	}
	if !f.installed(t)["somebodys-tool"] {
		t.Fatal("the fake did not install the bystander")
	}
	if rec := f.in.loadInstalled()["vpn"]; strings.Join(rec, ",") != "libfake-dep,wireguard-tools" {
		t.Errorf("recorded as the panel's: %v", rec)
	}
}

func TestAModuleCannotBeSwitchedByHandWhileItsJobRuns(t *testing.T) {
	f := newInstallFixture(t)
	RegisterModuleVerbs(f.reg, f.gate)
	os.WriteFile(filepath.Join(f.root, "slow"), nil, 0o644)
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	got := f.call(t, "core.modules.set", map[string]any{"id": "vpn", "enabled": false})
	if got["ok"] != false || !strings.Contains(fmt.Sprint(got["problem"]), "being installed") {
		t.Errorf("switched while its install ran: %v", got)
	}
	// Another module is not held up by it.
	if got := f.call(t, "core.modules.set", map[string]any{"id": "other", "enabled": false}); got["ok"] != true {
		t.Errorf("another module: %v", got)
	}
	if j := f.wait(t); j.State != "done" {
		t.Fatalf("job: %s %s", j.State, j.Problem)
	}
	if got := f.call(t, "core.modules.set", map[string]any{"id": "vpn", "enabled": false}); got["ok"] != true {
		t.Errorf("after the job: %v", got)
	}
}

func readOr(p string) []byte {
	b, _ := os.ReadFile(p)
	return b
}

// sizeNow asks for a size, waits for the lookup it started, and asks again.
func (f *installFixture) sizeNow(t *testing.T, pkgs ...string) map[string]int64 {
	t.Helper()
	done := make(chan struct{}, 8)
	f.in.sizeMu.Lock()
	f.in.sizeDone = func() { done <- struct{}{} }
	f.in.sizeMu.Unlock()
	for _, p := range pkgs {
		f.in.sizeOf(p)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the lookup never finished")
	}
	out := map[string]int64{}
	for _, p := range pkgs {
		out[p] = f.in.sizeOf(p)
	}
	return out
}

func TestAFailedSizeLookupIsNotRememberedForLong(t *testing.T) {
	f := newInstallFixture(t)
	os.WriteFile(filepath.Join(f.root, "cache-fails"), nil, 0o644)
	if n := f.sizeNow(t, "wireguard-tools")["wireguard-tools"]; n != 0 {
		t.Fatalf("size from a failed lookup: %d", n)
	}
	os.Remove(filepath.Join(f.root, "cache-fails"))
	// Not asked again at once: a page load each time would run apt-cache each time.
	if n := f.in.sizeOf("wireguard-tools"); n != 0 {
		t.Errorf("asked again at once: %d", n)
	}
	f.in.sizeRetry = 0
	if n := f.sizeNow(t, "wireguard-tools")["wireguard-tools"]; n != 1234 {
		t.Errorf("after the lookup works: %d", n)
	}
}

/* 1.116.1: the module states do not wait for apt-cache. Asked for five
 * sizes on a slow machine, they answer at once, and one apt-cache looks
 * all five up -- one not in the lists among them. */
func TestTheModuleStatesDoNotWaitForSizes(t *testing.T) {
	f := newInstallFixture(t)
	os.WriteFile(filepath.Join(f.root, "cache-slow"), nil, 0o644)
	start := time.Now()
	for _, p := range []string{"samba", "wsdd", "gdisk", "btrfs-progs", "unknown-pkg"} {
		if n := f.in.sizeOf(p); n != 0 {
			t.Errorf("%s: %d before any lookup", p, n)
		}
	}
	f.gate.states(context.Background())
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Errorf("the sizes were waited for: %v", d)
	}
	got := f.sizeNow(t, "samba", "wsdd", "gdisk", "btrfs-progs", "unknown-pkg")
	if got["samba"] != 1234 || got["gdisk"] != 1234 || got["unknown-pkg"] != 0 {
		t.Errorf("sizes: %v", got)
	}
	if runs := len(readOr(filepath.Join(f.root, "cache-runs"))); runs > 2 {
		t.Errorf("apt-cache ran %d times for five packages", runs)
	}
}

func TestASlowSizeLookupDoesNotHoldTheGate(t *testing.T) {
	f := newInstallFixture(t)
	f.gate.sizeOf = func(string) int64 { time.Sleep(time.Second); return 1 }
	go f.gate.states(context.Background())
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	f.gate.record([]string{"other"}, false, "x")
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Errorf("a change to the module state waited %v for a size lookup", d)
	}
}

// Review follow-up (1.96.0): a module's own refusal is asked again inside
// the job -- what was true at the click may not be by the time it runs.
func TestRemovalAsksTheModuleAgainBeforeRemovingAnything(t *testing.T) {
	f := newInstallFixture(t)
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	f.wait(t)
	calls := 0
	f.gate.SetHooks("vpn", ModuleHooks{CanRemove: func() string {
		calls++
		if calls > 1 {
			return "not now"
		}
		return ""
	}})
	f.call(t, "core.modules.remove", map[string]any{"id": "vpn", "confirm": "vpn"})
	j := f.wait(t)
	if j.State != "failed" || j.Problem != "not now" || !f.installed(t)["wireguard-tools"] || !f.gate.Enabled("vpn") {
		t.Errorf("%s %q installed=%v enabled=%v", j.State, j.Problem, f.installed(t)["wireguard-tools"], f.gate.Enabled("vpn"))
	}
}

/* The installer (1.104.0) does what the broker did, over its line: the
 * same jobs, run again with the installing done by a Local served on a
 * socket and reached through installer.Client -- progress, failures and
 * apt's output coming back as they did in-process. */
func TestTheJobsAreTheSameThroughTheInstaller(t *testing.T) {
	throughInstaller = true
	defer func() { throughInstaller = false }()
	for name, fn := range map[string]func(*testing.T){
		"internet":         TestInstallingFromTheInternetInstallsHoldsServicesAndEnables,
		"failure":          TestAFailureSaysWhereAndRetryFinishesIt,
		"one at a time":    TestOneJobAtATime,
		"policy-rc.d":      TestSomebodysOwnPolicyRcdIsLeftAlone,
		"bundle":           TestABundleIsInstalledFromItselfTrustingOnlyDebiansKey,
		"bundle elsewhere": TestABundleForAnotherMachineIsRefusedBeforeApt,
		"remove":           TestRemovingTakesOnlyWhatThePanelInstalled,
		"remove more":      TestNothingIsRemovedIfAptWouldTakeMore,
		"purge":            TestPurgeCallsTheModulesOwnHook,
		"link":             TestASpoolThatIsALinkIsNotFollowed,
		"pinned":           TestABundleIsInstalledWithAptsTrustPinned,
		"distrust":         TestABundleAptDoesNotTrustIsRefused,
		"release":          TestABundleSignedForAnotherReleaseIsRefused,
		"older":            TestABundleOlderThanTheMachinesListsIsRefused,
		"planned":          TestOnlyWhatAptPlannedIsRecorded,
	} {
		t.Run(name, fn)
	}
}

/* 1.116.1: a module that is on, missing a package an update added to it,
 * is installed and left on -- and what switching it on does is done
 * again, so what was waiting for the package starts. */
func TestInstallingWhatAModuleThatIsOnLacksSwitchesItOnAgain(t *testing.T) {
	f := newInstallFixture(t)
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	if j := f.wait(t); j.State != "done" || !f.gate.Enabled("vpn") {
		t.Fatalf("install: %+v", j)
	}
	// An update gave it a package it does not have: as if never installed.
	st, _ := os.ReadFile(filepath.Join(f.root, "status"))
	os.WriteFile(filepath.Join(f.root, "status"), []byte(strings.Replace(string(st),
		"Package: wireguard-tools\nStatus: install ok installed", "Package: wireguard-tools\nStatus: deinstall ok config-files", 1)), 0o644)
	if m := f.gate.Missing("vpn"); len(m) != 1 || m[0] != "wireguard-tools" {
		t.Fatalf("missing: %v", m)
	}
	runs := 0
	f.gate.SetHooks("vpn", ModuleHooks{Enable: func(context.Context) string { runs++; return "started again" }})
	f.call(t, "core.modules.install", map[string]any{"id": "vpn", "source": "internet"})
	j := f.wait(t)
	if j.State != "done" || runs != 1 || j.Steps[len(j.Steps)-1].Detail != "started again" || !f.gate.Enabled("vpn") {
		t.Errorf("the job: %s, switched on again %d times: %+v", j.State, runs, j.Steps)
	}
	if m := f.gate.Missing("vpn"); len(m) != 0 {
		t.Errorf("still missing: %v", m)
	}
}
