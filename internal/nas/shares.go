package nas

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

/* Shares (1.116.0; design/appliances.md, decisions 100-106): folders on
 * the disks the panel mounts, offered over SMB to panel accounts by their
 * own name and password -- each account Read, or Read and write, per
 * share; nobody else, no guest.
 *
 * Samba knows an account by a Linux account of its own, nas-<name>, with
 * no shell and no home, whose only use is to be one: Samba will not let
 * anyone in who has none. A username map makes "anna" nas-anna, so
 * people sign in with the panel's names. The password file is Samba's
 * smbpasswd, written whole from the NT hashes the panel keeps.
 *
 * Everything written over a share is the folder's owner's (force user):
 * panel-nas for a folder the panel made, or the account that owns one
 * already there -- Syncthing's, say, so what arrives over the share is
 * Syncthing's to change. */

// Share is one shared folder.
type Share struct {
	Name    string            `json:"name"`              // as it shows on the network: "Films"
	Path    string            `json:"path"`              // the folder: /srv/films/Films
	Comment string            `json:"comment,omitempty"` // shown beside it in some clients
	Access  map[string]string `json:"access"`            // panel account -> "read" or "write"
	// Owner is who what is written over the share belongs to: the folder's owner.
	Owner string `json:"owner,omitempty"`
}

// The access an account has to a share.
const (
	Read  = "read"
	Write = "write"
)

var shareNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _.-]{0,31}$`)

// Names Samba keeps for itself.
var reservedShares = map[string]bool{"global": true, "homes": true, "printers": true, "print$": true, "ipc$": true}

// CheckShareName refuses a share's name, or returns nil.
func CheckShareName(n string) error {
	switch {
	case !shareNameRE.MatchString(n) || strings.TrimSpace(n) != n:
		return fmt.Errorf("a share's name is letters, digits, spaces, dots, dashes and underscores, "+
			"starting with a letter or digit, up to 32: %q is not", n)
	case reservedShares[strings.ToLower(n)]:
		return fmt.Errorf("%s is a name Samba keeps for itself", n)
	}
	return nil
}

// UnixName is the Linux account Samba knows a panel account by.
func UnixName(user string) string { return "nas-" + user }

/* MaxShareUser is the longest panel account name that can use shares: a
 * Linux name is at most 32, and nas- takes four. */
const MaxShareUser = 28

// ShareGroup is the group of every share account, and the owner of the folders the panel makes.
const ShareGroup = "panel-nas"

// AccountComment is how the panel describes a share account it made.
func AccountComment(user string) string { return user + ", the panel's shares" }

// Login is an account that may sign in: its name and NT hash.
type Login struct {
	Username string `json:"username"`
	NTHash   string `json:"nt_hash"`
}

var ntRE = regexp.MustCompile(`^[0-9A-F]{32}$`)

// ValidLogin says whether a login can go into Samba's files.
func ValidLogin(l Login) bool {
	return len(l.Username) <= MaxShareUser && userRE.MatchString(l.Username) && ntRE.MatchString(l.NTHash)
}

// userRE is the panel's account names (store.ValidUsername's).
var userRE = regexp.MustCompile(`^[a-z_][a-z0-9_-]{1,31}$`)

/* SharePath says whether a folder can be shared as it is written: Samba
 * reads it out of its configuration, which takes neither a line break, a
 * quote, a backslash nor a %, and drops the spaces at the end of a value
 * -- so "/srv/d/ " would share /srv/d, the whole disk (review, 1.116.0).
 * No part of it starts or ends with a space. */
func SharePath(p string) bool {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p || p == "/" || strings.ContainsAny(p, "\n\r\t\"\\%") {
		return false
	}
	for _, part := range strings.Split(p[1:], "/") {
		if part != strings.TrimSpace(part) {
			return false
		}
	}
	return true
}

// CheckShare refuses a share as it would be saved, or returns nil.
func CheckShare(s Share) error {
	if err := CheckShareName(s.Name); err != nil {
		return err
	}
	if !SharePath(s.Path) {
		return fmt.Errorf("%q is not a folder that can be shared: no part of it may start or end with a space", s.Path)
	}
	if strings.ContainsAny(s.Comment, "\n\r\\%") || len(s.Comment) > 80 {
		return fmt.Errorf("the comment is one line, up to 80 characters")
	}
	if len(s.Access) == 0 {
		return fmt.Errorf("give at least one account access to %s", s.Name)
	}
	for u, a := range s.Access {
		if !userRE.MatchString(u) || len(u) > MaxShareUser {
			return fmt.Errorf("%q cannot use shares: a name of up to %d letters is needed", u, MaxShareUser)
		}
		if a != Read && a != Write {
			return fmt.Errorf("%s's access is read or write, not %q", u, a)
		}
	}
	return nil
}

// Files are what Samba is configured with, rendered.
type Files struct {
	Conf    string // /etc/samba/smb.conf
	UserMap string // the username map
	Passwd  string // smbpasswd
}

// ConfHeader marks smb.conf as the panel's.
const ConfHeader = "# Written by the panel's NAS module; changes made here are lost."

/* Render is Samba's configuration for shares, the logins that may use
 * them, and where the map and password files are. uids are the share
 * accounts' Linux uids, by panel account; a login without one is left
 * out. writable says, by share, whether its disk keeps Linux owners: on
 * one that does not (exFAT, NTFS) a share is read-only, whatever its
 * accounts may do. snaps says, by share, the mount point of its disk when
 * that disk keeps snapshots (btrfs): Windows then offers its earlier
 * versions, through shadow_copy2 (1.191.0, decision 380). */
func Render(shares []Share, logins []Login, uids map[string]int, writable map[string]bool, snaps map[string]string,
	mapPath, passwdPath string) Files {
	var f Files
	in := map[string]bool{}
	var pw, um strings.Builder
	sorted := append([]Login{}, logins...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Username < sorted[j].Username })
	for _, l := range sorted {
		uid, ok := uids[l.Username]
		if !ok || !ValidLogin(l) {
			continue
		}
		in[l.Username] = true
		/* name:uid:LM hash (none):NT hash:flags:last change. U a user, X
		 * whose password does not expire; and a last change that is not 0,
		 * which Samba reads as "must change it" (seen with Samba 4.19). */
		fmt.Fprintf(&pw, "%s:%d:%s:%s:[UX         ]:LCT-60000000:\n", UnixName(l.Username), uid,
			strings.Repeat("X", 32), l.NTHash)
		fmt.Fprintf(&um, "%s = %s\n", UnixName(l.Username), l.Username)
	}
	f.Passwd, f.UserMap = pw.String(), um.String()

	var b strings.Builder
	w := func(format string, v ...any) { fmt.Fprintf(&b, format+"\n", v...) }
	w("%s", ConfHeader)
	w("# Shares are made on the NAS page; see design/appliances.md, decisions 100-106.")
	w("[global]")
	w("   server string = %%h")
	w("   server role = standalone server")
	w("   workgroup = WORKGROUP")
	w("   security = user")
	w("   passdb backend = smbpasswd:%s", passwdPath)
	w("   username map = %s", mapPath)
	w("   map to guest = never")
	w("   restrict anonymous = 2")
	w("   server min protocol = SMB2_10")
	w("   disable netbios = yes")
	w("   smb ports = 445")
	w("   load printers = no")
	w("   printing = bsd")
	w("   printcap name = /dev/null")
	w("   disable spoolss = yes")
	w("   unix password sync = no")
	w("   obey pam restrictions = no")
	w("   wide links = no")
	w("   log file = /var/log/samba/log.%%m")
	w("   max log size = 1000")
	w("   logging = file")
	// macOS: Finder's metadata and names, as Apple's own server keeps them.
	w("   fruit:metadata = stream")
	w("   fruit:model = MacSamba")
	w("   fruit:posix_rename = yes")
	w("   fruit:veto_appledouble = no")
	w("   fruit:nfs_aces = no")
	w("   fruit:wipe_intentionally_left_blank_rfork = yes")
	w("   fruit:delete_empty_adfiles = yes")
	ss := append([]Share{}, shares...)
	sort.Slice(ss, func(i, j int) bool { return strings.ToLower(ss[i].Name) < strings.ToLower(ss[j].Name) })
	for _, s := range ss {
		var users, readers, writers []string
		names := make([]string, 0, len(s.Access))
		for u := range s.Access {
			names = append(names, u)
		}
		sort.Strings(names)
		for _, u := range names {
			if !in[u] {
				continue // no share password yet, or no account to be
			}
			users = append(users, UnixName(u))
			if s.Access[u] == Write && writable[s.Name] {
				writers = append(writers, UnixName(u))
			} else {
				readers = append(readers, UnixName(u))
			}
		}
		w("")
		w("[%s]", s.Name)
		w("   path = %s", s.Path)
		if s.Comment != "" {
			w("   comment = %s", s.Comment)
		}
		w("   browseable = yes")
		w("   read only = yes")
		if len(users) == 0 {
			// Nobody can sign in to it yet (no share password): not offered.
			w("   available = no")
			continue
		}
		w("   valid users = %s", strings.Join(users, " "))
		if len(readers) > 0 {
			w("   read list = %s", strings.Join(readers, " "))
		}
		if len(writers) > 0 {
			w("   write list = %s", strings.Join(writers, " "))
		}
		at := snaps[s.Name]
		/* The whole disk shared (1.215.0): neither its snapshots' folder
		 * nor the apps' own data is shown in it, or reached through it. */
		veto := ""
		if s.Path == at || filepath.Dir(s.Path) == MountRoot {
			veto = "   veto files = /" + SnapDir + "/" + AppsDir + "/"
		}
		if veto != "" && !writable[s.Name] {
			w("%s", veto)
		}
		if writable[s.Name] {
			if at != "" {
				/* Last: below streams_xattr, so a file's streams are read
				 * from the snapshot too. The snapshots' folder is the disk's
				 * own; a share of the whole disk does not show it. */
				w("   vfs objects = catia fruit streams_xattr shadow_copy2")
				w("   shadow:mountpoint = %s", at)
				w("   shadow:snapdir = %s", at+"/"+SnapDir)
				w("   shadow:format = %s", SambaSnapFormat)
				w("   shadow:sort = desc")
				if veto != "" {
					w("%s", veto)
				}
			} else {
				w("   vfs objects = catia fruit streams_xattr")
				if veto != "" {
					w("%s", veto)
				}
			}
			if s.Owner != "" {
				w("   force user = %s", s.Owner)
			}
			w("   force group = %s", ShareGroup)
			w("   create mask = 0664")
			w("   directory mask = 0775")
		}
	}
	f.Conf = b.String()
	return f
}

/* WsddUnit is the service that announces the shares to Windows' Network
 * (decision 104): Debian's wsdd2, with its own unit -- Debian 13 has no
 * wsdd, the program 1.116.0 asked for (the operator's new Pi: "Package
 * 'wsdd' has no installation candidate"). Bound to smbd by its unit. */
const WsddUnit = "wsdd2.service"

/* WsddDropIn is the panel's change to it, written by the installer:
 * Windows' discovery alone (-w), not wsdd2's LLMNR name service as well,
 * which nothing here asked for. */
const WsddDropIn = "wsdd2.service.d/panel.conf"

// WsddDropInFile is that drop-in's text.
const WsddDropInFile = `# Written by the panel's NAS module: Windows' discovery (WSD) only.
[Service]
ExecStart=
ExecStart=/usr/sbin/wsdd2 -w
`

// OldWsddUnit is the unit 1.116.0 wrote for wsdd, taken away again.
const OldWsddUnit = "panel-wsdd.service"
