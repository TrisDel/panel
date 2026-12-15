package nas

import (
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

/* A share from another panel's NAS, mounted here for the apps (1.182.0;
 * design/appliances.md, decisions 362-365): a systemd mount unit of its
 * own kind, /srv/<name> over SMB, its password in a file only root reads.
 * The unit is the whole record, as a disk's is; a disk's own header is not
 * on it, so nothing here takes it for a disk. */

// ShareHeader begins a unit that mounts another panel's share.
const ShareHeader = "# panel-share: "

// CredDir is where each share's account and password are, root's alone.
const CredDir = "/etc/panel/shares"

var hostRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,62})(\.[A-Za-z0-9]([A-Za-z0-9-]{0,62}))*$`)

// ValidServer is a NAS to mount from: an IPv4 address or a host name.
func ValidServer(s string) bool {
	if ip := net.ParseIP(s); ip != nil {
		return ip.To4() != nil
	}
	return len(s) <= 253 && hostRE.MatchString(s)
}

// FleetShare is one such mount, as its unit says.
type FleetShare struct {
	Name   string `json:"name"`   // /srv/<name>
	At     string `json:"at"`     // /srv/<name>
	Server string `json:"server"` // 10.0.1.5
	Share  string `json:"share"`  // Films
	Write  bool   `json:"write"`
}

// ShareUnit is the unit that mounts share from server at at, with the credentials in cred.
func ShareUnit(name, at, server, share, cred string, write bool) string {
	opts := "credentials=" + cred + ",vers=3.0,iocharset=utf8,noserverino,nofail,_netdev,uid=0,gid=0"
	if write {
		// The apps run as accounts of their own: one asked to write may.
		opts += ",file_mode=0666,dir_mode=0777,rw"
	} else {
		opts += ",file_mode=0644,dir_mode=0755,ro"
	}
	return ShareHeader + name + "\n" +
		"# Written by the panel for a share another panel gave it; removed when it is no longer used here.\n" +
		"[Unit]\n" +
		"Description=panel: " + share + " on " + server + "\n" +
		"Wants=network-online.target\n" +
		"After=network-online.target\n\n" +
		"[Mount]\n" +
		"What=//" + server + "/" + share + "\n" +
		"Where=" + at + "\n" +
		"Type=cifs\n" +
		"Options=" + opts + "\n" +
		"TimeoutSec=30\n\n" +
		"[Install]\n" +
		"WantedBy=remote-fs.target\n"
}

// FleetShares are the shares from other panels the panel mounts, from their units.
func FleetShares(dir string) []FleetShare {
	var out []FleetShare
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		n := e.Name()
		if !strings.HasPrefix(n, "srv-") || !strings.HasSuffix(n, ".mount") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, n))
		// Its name is on the header only the panel writes: a unit without it has none, and is not listed.
		if err != nil {
			continue
		}
		f := FleetShare{}
		for _, line := range strings.Split(string(b), "\n") {
			switch {
			case strings.HasPrefix(line, ShareHeader):
				f.Name = strings.TrimSpace(strings.TrimPrefix(line, ShareHeader))
			case strings.HasPrefix(line, "What=//"):
				if srv, sh, ok := strings.Cut(strings.TrimPrefix(line, "What=//"), "/"); ok {
					f.Server, f.Share = srv, sh
				}
			case strings.HasPrefix(line, "Where="):
				f.At = strings.TrimPrefix(line, "Where=")
			case strings.HasPrefix(line, "Options="):
				f.Write = strings.HasSuffix(line, ",rw")
			}
		}
		if ValidName(f.Name) && f.Server != "" && UnitName(f.Name) == n {
			out = append(out, f)
		}
	}
	return out
}
