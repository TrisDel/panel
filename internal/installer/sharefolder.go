package installer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"panel/internal/durable"
	"panel/internal/nas"
)

/* A folder made ready to share (1.116.0; design/appliances.md, decisions
 * 100-106). Here, as root: the broker reaches neither /srv nor
 * /etc/passwd's tools.
 *
 * On a disk the panel mounts, and mounted; not where an app keeps its own
 * data. The disk itself may be shared (1.215.0): Samba then hides its
 * snapshots and the apps' data (nas.Render), and nothing on it changes
 * owner -- only its top folder, root's, is made panel-nas's when shared
 * to write, so what is there already keeps whoever has it. A folder that is not there is made, and is
 * panel-nas's, which writes what arrives over a share. One already there
 * keeps its owner, who then writes what arrives -- Syncthing's folder stays
 * Syncthing's -- except root's: shared to write, it is made panel-nas's,
 * so nothing arrives over a share as root. The answer is the owner, or ""
 * for a share nothing is written to. */

func readShares(path string) []nas.Share {
	var st struct {
		Shares []nas.Share `json:"shares"`
	}
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, &st)
	}
	return st.Shares
}

func (l *Local) shareFolder(ctx context.Context, c DiskConfig, r DiskRequest, progress func(string)) (string, error) {
	// Again here, as for every request: the line is not the only way in.
	if !nas.SharePath(r.Path) {
		return "", fmt.Errorf("%q is not a folder that can be shared", r.Path)
	}
	var m nas.Mounted
	found := false
	for _, x := range nas.PanelMounts(c.UnitDir) {
		if nas.Under(r.Path, x.At) {
			m, found = x, true
		}
	}
	switch {
	case !found:
		return "", fmt.Errorf("%s is not on a disk the panel mounts", r.Path)
	case !mountedAt(c, m.At):
		return "", fmt.Errorf("the disk %s is not mounted", m.Name)
	case r.Path != m.At && (nas.Under(r.Path, filepath.Join(m.At, nas.AppsDir)) || nas.Under(filepath.Join(m.At, nas.AppsDir), r.Path)):
		return "", fmt.Errorf("%s is where apps keep their own data, or holds it; choose another folder", r.Path)
	}
	if res, err := resolve(r.Path); err != nil || res != r.Path {
		return "", fmt.Errorf("%s leads somewhere else (a link is on its way)", r.Path)
	}
	// The announcer for Windows, which the broker starts with Samba.
	if err := l.wsddUnit(ctx, c); err != nil {
		return "", err
	}
	if in := nas.MountsUnder(c.Roots.Proc, r.Path); len(in) > 0 {
		return "", fmt.Errorf("%s is mounted inside %s", in[0], r.Path)
	}
	writable := nas.Writable(m.FSType)
	if !writable {
		// exFAT, NTFS: read over the share, as apps read it.
		if fi, err := os.Stat(r.Path); err != nil || !fi.IsDir() {
			return "", fmt.Errorf("there is no folder %s; on %s it is made on another computer", r.Path, m.FSType)
		}
		return "", nil
	}
	uid, gid, err := l.shareAccount(ctx, c)
	if err != nil {
		return "", err
	}
	fi, err := os.Lstat(r.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		progress("Making " + r.Path)
		if err := os.MkdirAll(filepath.Dir(r.Path), 0o755); err != nil {
			return "", err
		}
		if err := os.Mkdir(r.Path, 0o775); err != nil {
			return "", err
		}
		if err := os.Lchown(r.Path, uid, gid); err != nil {
			return "", err
		}
		// After the owner, which takes setgid away. Go's own bit, not 02000.
		os.Chmod(r.Path, 0o775|os.ModeSetgid)
		return shareOwner(c), nil
	case err != nil:
		return "", err
	case !fi.IsDir():
		return "", fmt.Errorf("%s is a file, not a folder", r.Path)
	}
	owner := int(fi.Sys().(*syscall.Stat_t).Uid)
	if owner != 0 {
		u, err := user.LookupId(strconv.Itoa(owner))
		if err != nil {
			return "", fmt.Errorf("%s belongs to uid %d, which has no name here", r.Path, owner)
		}
		return u.Username, nil
	}
	if !r.Write {
		return "", nil
	}
	if r.Path == m.At {
		// The whole disk: its top folder alone, never what is in it.
		progress("Making the top of " + m.Name + " the shares' to write")
		if err := os.Lchown(r.Path, uid, gid); err != nil {
			return "", err
		}
		os.Chmod(r.Path, fi.Mode().Perm()|0o070|os.ModeSetgid)
		return shareOwner(c), nil
	}
	// Root's, and to be written to: panel-nas's, all of it.
	progress("Making " + r.Path + " the shares' to write")
	err = filepath.WalkDir(r.Path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.Lchown(p, uid, gid); err != nil {
			return err
		}
		if d.IsDir() {
			if info, err := d.Info(); err == nil {
				os.Chmod(p, info.Mode().Perm()|0o070|os.ModeSetgid)
			}
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("making %s the shares': %w", r.Path, err)
	}
	return shareOwner(c), nil
}

/* shareAccount is panel-nas, the account and group what is written over a
 * share belongs to, made if missing. */
func (l *Local) shareAccount(ctx context.Context, c DiskConfig) (uid, gid int, err error) {
	if c.ShareAccount != "" {
		u, err := user.Lookup(c.ShareAccount)
		if err != nil {
			return 0, 0, err
		}
		uid, _ = strconv.Atoi(u.Uid)
		gid, _ = strconv.Atoi(u.Gid)
		return uid, gid, nil
	}
	if _, err := user.LookupGroup(nas.ShareGroup); err != nil {
		if out, err := l.run(ctx, c.Groupadd, "--system", nas.ShareGroup); err != nil {
			return 0, 0, fmt.Errorf("making the group %s: %s", nas.ShareGroup, firstLine(out, err))
		}
	}
	u, err := user.Lookup(nas.ShareGroup)
	if err != nil {
		if out, err := l.run(ctx, c.Useradd, "--system", "--gid", nas.ShareGroup, "--home-dir", "/nonexistent",
			"--no-create-home", "--shell", "/usr/sbin/nologin", "--comment", "the panel's shares", "--",
			nas.ShareGroup); err != nil {
			return 0, 0, fmt.Errorf("making the account %s: %s", nas.ShareGroup, firstLine(out, err))
		}
		if u, err = user.Lookup(nas.ShareGroup); err != nil {
			return 0, 0, err
		}
	}
	uid, _ = strconv.Atoi(u.Uid)
	gid, _ = strconv.Atoi(u.Gid)
	if uid == 0 || gid == 0 || !strings.Contains(u.Name, "the panel's shares") {
		return 0, 0, fmt.Errorf("an account named %s is there and the panel did not make it", nas.ShareGroup)
	}
	return uid, gid, nil
}

// shareOwner is who what is written to a folder the panel made is.
func shareOwner(c DiskConfig) string {
	if c.ShareAccount != "" {
		return c.ShareAccount
	}
	return nas.ShareGroup
}

/* wsddUnit sets wsdd2 up as the panel runs it -- its drop-in -- and takes
 * away the unit 1.116.0 wrote for a wsdd Debian 13 does not have: the
 * broker starts and stops services, and cannot write units. */
func (l *Local) wsddUnit(ctx context.Context, c DiskConfig) error {
	changed := false
	old := filepath.Join(c.UnitDir, nas.OldWsddUnit)
	if _, err := os.Lstat(old); err == nil {
		l.run(ctx, c.Systemctl, "disable", "--now", nas.OldWsddUnit)
		if err := os.Remove(old); err != nil {
			return err
		}
		changed = true
	}
	path := filepath.Join(c.UnitDir, nas.WsddDropIn)
	if b, err := os.ReadFile(path); err != nil || string(b) != nas.WsddDropInFile {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := durable.WriteFile(path, []byte(nas.WsddDropInFile), 0o644); err != nil {
			return err
		}
		changed = true
	}
	if !changed {
		return nil
	}
	if out, err := l.run(ctx, c.Systemctl, "daemon-reload"); err != nil {
		return fmt.Errorf("systemd did not take %s: %s", nas.WsddDropIn, firstLine(out, err))
	}
	return nil
}
