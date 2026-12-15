package main

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"panel/internal/modreg"
)

// fakeSystem is accounts and groups in memory, and the commands run on them.
type fakeSystem struct {
	groups map[string]int   // name -> gid
	users  map[string][]int // name -> gids, primary first
	ran    []string
	fail   string // a command that fails, by its first word after the tool
}

func (f *fakeSystem) tools() accountTools {
	return accountTools{useradd: "useradd", groupadd: "groupadd", usermod: "usermod",
		run: func(argv ...string) error {
			f.ran = append(f.ran, strings.Join(argv, " "))
			last := argv[len(argv)-1]
			if f.fail != "" && strings.Contains(strings.Join(argv, " "), f.fail) {
				return os.ErrPermission
			}
			switch argv[0] {
			case "groupadd":
				f.groups[last] = 900 + len(f.groups)
			case "useradd":
				gid := 800 + len(f.users)
				f.groups[last] = gid
				f.users[last] = []int{gid, f.groups[argv[len(argv)-2]]}
			case "usermod":
				f.users[last] = append(f.users[last], f.groups[argv[len(argv)-2]])
			}
			return nil
		},
		groupsOf: func(name string) ([]int, bool) { g, ok := f.users[name]; return g, ok },
		gidOf:    func(name string) (int, bool) { g, ok := f.groups[name]; return g, ok },
	}
}

func mod(id, runAs string) *modreg.Module {
	return &modreg.Module{Manifest: modreg.Manifest{ID: id, RunAs: runAs}}
}

/* Each module's daemon gets an account of its own, in the module group,
 * and so does nothing else (1.147.0, decision 226). */
func TestEachModuleGetsAnAccountOfItsOwn(t *testing.T) {
	f := &fakeSystem{groups: map[string]int{"_panel": 100}, users: map[string][]int{
		"_panel": {100}, "_panel-sys": {700}}}
	f.groups["_panel-sys"] = 700
	router := mod("router", "")
	router.Group = true
	mods := []*modreg.Module{mod("net", "_panel-net"), mod("sys", "_panel-sys"),
		mod("odd", "_panel-net"), mod("old", "root"), router}
	ensureAccounts(mods, "_panel", "_panel-mod", f.tools(), log.New(io.Discard, "", 0))
	want := []string{
		"groupadd --system _panel-mod",
		"useradd --system --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin --comment panel module net --groups _panel-mod _panel-net",
		"usermod --append --groups _panel-mod _panel-sys",
		"usermod --append --groups _panel-mod _panel",
	}
	if strings.Join(f.ran, "\n") != strings.Join(want, "\n") {
		t.Errorf("ran\n%s\nwant\n%s", strings.Join(f.ran, "\n"), strings.Join(want, "\n"))
	}
	// A second start changes nothing.
	f.ran = nil
	ensureAccounts(mods, "_panel", "_panel-mod", f.tools(), log.New(io.Discard, "", 0))
	if len(f.ran) != 0 {
		t.Errorf("a second start ran %v", f.ran)
	}
	// A group that cannot be made stops it there, and says so.
	g := &fakeSystem{groups: map[string]int{}, users: map[string][]int{}, fail: "groupadd"}
	var said strings.Builder
	ensureAccounts(mods, "_panel", "_panel-mod", g.tools(), log.New(&said, "", 0))
	if len(g.ran) != 1 || !strings.Contains(said.String(), "the module group _panel-mod could not be made") {
		t.Errorf("ran %v, said %q", g.ran, said.String())
	}
}

/* The DNS module reads dnsmasq's log, which dnsmasq writes: its group is
 * let read it, and one not there yet is made so (1.147.0). */
func TestAModuleIsLetReadTheLogItNames(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("not root: a file's group cannot be changed")
	}
	dir := t.TempDir()
	there := filepath.Join(dir, "there.log")
	os.WriteFile(there, []byte("x\n"), 0o600)
	absent := filepath.Join(dir, "absent.log")
	f := &fakeSystem{groups: map[string]int{"_panel-dns": 4321, "nobody": 65534}, users: map[string][]int{}}
	m := mod("dns", "_panel-dns")
	m.Reads = []string{there, absent}
	ensureReadable(m, f.tools(), log.New(io.Discard, "", 0))
	for _, p := range []string{there, absent} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm()&0o040 == 0 || st.Mode().Perm()&0o007 != 0 {
			t.Errorf("%s: mode %v", p, st.Mode())
		}
		if gid := statGID(st); gid != 4321 {
			t.Errorf("%s: group %d", p, gid)
		}
	}
	if b, _ := os.ReadFile(there); string(b) != "x\n" {
		t.Error("the log's contents changed")
	}
	// Not the module's own account: nothing is touched.
	other := mod("dns", "nobody")
	other.Reads = []string{filepath.Join(dir, "never.log")}
	ensureReadable(other, f.tools(), log.New(io.Discard, "", 0))
	if _, err := os.Stat(filepath.Join(dir, "never.log")); err == nil {
		t.Error("a file was made for a module not in its own account")
	}
}

func TestTheCapabilitiesAManifestNames(t *testing.T) {
	m := mod("net", "_panel-net")
	m.Capabilities = []string{"net_admin", "kill"}
	if got := ambientOf(m); len(got) != 2 || got[0] != 12 || got[1] != 5 {
		t.Errorf("%v", got)
	}
	if ambientOf(mod("sys", "_panel-sys")) != nil {
		t.Error("capabilities for a module naming none")
	}
}

func statGID(st os.FileInfo) int {
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		return int(s.Gid)
	}
	return -1
}

/* The broker's directory is the module group's to pass through, and the
 * module sockets' directory inside it panel_group's, which the module
 * accounts are not in (1.147.0). */
func TestTheModulesReachTheBrokerAndNotEachOther(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("not root: a directory's group cannot be changed")
	}
	base := filepath.Join(t.TempDir(), "run")
	if err := prepareRuntimeDirs(filepath.Join(base, "broker.sock"), "nogroup", "root", log.New(io.Discard, "", 0)); err != nil {
		t.Skip(err)
	}
	for dir, want := range map[string]int{base: 65534, filepath.Join(base, "mod"): 0} {
		st, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if g := statGID(st); g != want || st.Mode().Perm() != 0o750 {
			t.Errorf("%s: group %d, mode %v", dir, g, st.Mode())
		}
	}
}
