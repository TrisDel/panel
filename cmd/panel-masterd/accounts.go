package main

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"

	"panel/internal/modreg"
)

/* An account for each module daemon (1.147.0; design/appliances.md,
 * decision 226).
 *
 * Until 1.147.0 every module daemon started as root and dropped what it did
 * not need: a daemon compromised in its first instructions was root, and all
 * of them were the same uid -- able to reach Podman's socket and each
 * other's files. Now each runs as _panel-<id>, a system account of its own,
 * holding from its first instruction only the capability its manifest names
 * (handed across as an ambient capability; supervise.Child.Ambient).
 *
 * Made here, at every start, rather than by the installer: an upgrade
 * replaces the manifests and the binaries and runs no installer, so the
 * first start of a release that names an account is the first moment the
 * account is needed -- and the master is root then, before it drops what it
 * holds. Only accounts named _panel-<the module's id>: a manifest cannot
 * have the master make an account of any other name.
 *
 * Every module account is also in module_group (_panel-mod), and so is
 * panel_user: it is the group of the broker's socket and of the directory
 * it is in, the one thing the daemons share. The module sockets are
 * panel_group's, which the module accounts are not in, so a module cannot
 * call another module.
 */

// accountTools are the commands and lookups, a test's to replace.
type accountTools struct {
	useradd, groupadd, usermod string
	run                        func(argv ...string) error
	// groupsOf is every group an account is in, primary first; ok false
	// when there is no such account.
	groupsOf func(name string) (gids []int, ok bool)
	// gidOf is a group's id; ok false when there is no such group.
	gidOf func(name string) (gid int, ok bool)
}

func systemAccountTools(useradd, groupadd, usermod string) accountTools {
	return accountTools{
		useradd: useradd, groupadd: groupadd, usermod: usermod,
		run: func(argv ...string) error {
			out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput()
			if err != nil {
				return fmt.Errorf("%s: %v: %s", strings.Join(argv, " "), err, strings.TrimSpace(string(out)))
			}
			return nil
		},
		groupsOf: func(name string) ([]int, bool) {
			g, err := lookupGroups(name)
			return g, err == nil
		},
		gidOf: func(name string) (int, bool) {
			g, err := user.LookupGroup(name)
			if err != nil {
				return 0, false
			}
			n, _ := strconv.Atoi(g.Gid)
			return n, true
		},
	}
}

// moduleAccount is the account a module's daemon runs as.
func moduleAccount(id string) string { return "_panel-" + id }

/* ensureAccounts makes the module group, each module's account, and puts
 * them and panelUser in the group. What could not be done is logged: the
 * daemon whose account is missing then fails to start, and says so. */
func ensureAccounts(mods []*modreg.Module, panelUser, modGroup string, t accountTools, lg *log.Logger) {
	if modGroup == "" {
		return
	}
	gid, ok := t.gidOf(modGroup)
	if !ok {
		if err := t.run(t.groupadd, "--system", modGroup); err != nil {
			lg.Printf("WARNING: the module group %s could not be made: %v", modGroup, err)
			return
		}
		if gid, ok = t.gidOf(modGroup); !ok {
			lg.Printf("WARNING: the module group %s was made and cannot be found", modGroup)
			return
		}
		lg.Printf("made the group %s, for the module daemons to reach the broker", modGroup)
	}
	join := func(name string) {
		gids, ok := t.groupsOf(name)
		if !ok {
			return
		}
		for _, g := range gids {
			if g == gid {
				return
			}
		}
		if err := t.run(t.usermod, "--append", "--groups", modGroup, name); err != nil {
			lg.Printf("WARNING: %s could not be put in %s: %v", name, modGroup, err)
			return
		}
		lg.Printf("put %s in %s", name, modGroup)
	}
	for _, m := range mods {
		if m.Group || m.RunAs == "" {
			continue
		}
		if m.RunAs != moduleAccount(m.ID) {
			if m.RunAs == "root" {
				lg.Printf("module %s runs as root; the panel's own modules each have an account of their own", m.ID)
			}
			continue
		}
		if _, ok := t.groupsOf(m.RunAs); !ok {
			if err := t.run(t.useradd, "--system", "--user-group", "--no-create-home",
				"--home-dir", "/nonexistent", "--shell", "/usr/sbin/nologin",
				"--comment", "panel module "+m.ID, "--groups", modGroup, m.RunAs); err != nil {
				lg.Printf("WARNING: the account %s could not be made, so module %s will not start: %v", m.RunAs, m.ID, err)
				continue
			}
			lg.Printf("made the account %s, for module %s", m.RunAs, m.ID)
			continue
		}
		join(m.RunAs)
	}
	if panelUser != "" && panelUser != "root" {
		join(panelUser)
	}
}

/* ensureReadable gives a module's group read on the files its manifest
 * names (dnsmasq's log, for the DNS module): owner and the rest left as
 * they are. A file not there yet is made empty, the group's to read, so the
 * program that writes it appends to it as it is (dnsmasq makes its log
 * 0640 and its own, and keeps a file it finds). At the master's start,
 * while it is root: changing the mode of a file it does not own needs more
 * than it keeps. */
func ensureReadable(m *modreg.Module, t accountTools, lg *log.Logger) {
	if len(m.Reads) == 0 || m.RunAs != moduleAccount(m.ID) {
		return
	}
	gid, ok := t.gidOf(m.RunAs)
	if !ok {
		return
	}
	for _, path := range m.Reads {
		st, err := os.Stat(path)
		if os.IsNotExist(err) {
			f, cerr := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
			if cerr != nil {
				lg.Printf("WARNING: module %s reads %s, which could not be made: %v", m.ID, path, cerr)
				continue
			}
			f.Close()
			st, err = os.Stat(path)
		}
		if err != nil {
			lg.Printf("WARNING: module %s reads %s: %v", m.ID, path, err)
			continue
		}
		if err := os.Chown(path, -1, gid); err != nil {
			lg.Printf("WARNING: module %s reads %s, which could not be given to %s: %v", m.ID, path, m.RunAs, err)
			continue
		}
		if mode := st.Mode().Perm(); mode&0o040 == 0 {
			if err := os.Chmod(path, mode|0o040); err != nil {
				lg.Printf("WARNING: module %s reads %s, which its group could not be let read: %v", m.ID, path, err)
			}
		}
	}
}

// ambientOf is the capabilities a manifest names, as Linux numbers them.
func ambientOf(m *modreg.Module) []uintptr {
	var out []uintptr
	for _, c := range m.Capabilities {
		if n, ok := modreg.Capabilities[c]; ok {
			out = append(out, n)
		}
	}
	return out
}
