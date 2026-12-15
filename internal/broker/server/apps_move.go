package server

import (
	"context"
	"encoding/json"
	"path/filepath"
	"syscall"
	"time"

	"panel/internal/apps"
	"panel/internal/broker/proto"
	"panel/internal/installer"
	"panel/internal/nas"
)

/* Moving an app's folders and its own data to a disk the NAS module
 * mounts, and back (1.115.0; design/appliances.md, decisions 95, 97-99).
 * The installer stops it, copies, checks, switches and starts it again;
 * the old copy stays until it is removed (apps.drop). Each refusal is made
 * here first, for the page, and again by the installer when it acts. */

// dataDir is where the app keeps its own data now: where its unit says.
func (m *appsModule) dataDir(a apps.App) string {
	have, _ := m.installed(a)
	return a.DataDir(apps.UnitParams{DataRoot: m.cfg.DataRoot, Data: have.Data})
}

// appDisk is one of the NAS module's disks, as the Apps page offers it.
type appDisk struct {
	Name     string `json:"name"`
	At       string `json:"at"`
	FSType   string `json:"fstype"`
	Writable bool   `json:"writable"` // keeps Linux's owners: an app may write there
	Mounted  bool   `json:"mounted"`
	Free     int64  `json:"free,omitempty"`
}

func (m *appsModule) nasDisks() []appDisk {
	out := []appDisk{}
	for _, x := range nas.PanelMounts(m.cfg.DiskUnits) {
		d := appDisk{Name: x.Name, At: x.At, FSType: x.FSType, Writable: nas.Writable(x.FSType),
			Mounted: nas.MountedAt(m.cfg.DiskProc, x.At)}
		var st syscall.Statfs_t
		if d.Mounted && syscall.Statfs(x.At, &st) == nil {
			d.Free = int64(st.Bavail) * int64(st.Bsize)
		}
		out = append(out, d)
	}
	return out
}

// oldCopies is the old copies a move left of one app, or of all ("").
func (m *appsModule) oldCopies(id string) []apps.OldCopy {
	out := []apps.OldCopy{}
	for _, c := range apps.OldCopies(m.cfg.DataRoot) {
		if id == "" || c.App == id {
			out = append(out, c)
		}
	}
	return out
}

/* whereTo is where a move of an app's folder ("" for its own data) to a
 * disk ("" for back to this machine) puts it, what it is called, and
 * where it is now -- or why it cannot go. */
func (m *appsModule) whereTo(a apps.App, have apps.Installed, folder, disk string) (from, to, what, problem string) {
	write := true
	if folder == "" {
		from, what = a.DataDir(apps.UnitParams{DataRoot: m.cfg.DataRoot, Data: have.Data}), a.Name+"'s own data"
	} else {
		f, ok := a.Folder(folder)
		if !ok {
			return "", "", "", a.Name + " has no folder " + folder
		}
		from = have.Folders[folder]
		if from == "" {
			from = m.defaults(a)[folder]
		}
		what, write = a.Name+"'s folder "+from, f.Write
	}
	if disk == "" {
		if folder == "" {
			to = filepath.Join(m.cfg.DataRoot, a.ID)
		} else {
			to = m.defaults(a)[folder]
		}
	} else {
		var d *appDisk
		for _, x := range m.nasDisks() {
			if x.Name == disk {
				x := x
				d = &x
			}
		}
		switch {
		case d == nil:
			return "", "", "", "there is no disk called " + disk
		case !d.Mounted:
			return "", "", "", "the disk " + disk + " is not mounted"
		case write && !d.Writable:
			return "", "", "", disk + " is " + d.FSType + ": apps read from such a disk and do not write to it " +
				"(it keeps no owners or permissions), so " + what + " needs a btrfs or ext4 disk"
		}
		if folder == "" {
			to = apps.DataDirOn(d.At, a.ID)
		} else {
			to = filepath.Join(d.At, filepath.Base(from))
		}
	}
	if to == from {
		return "", "", "", what + " is already there"
	}
	return from, to, what, ""
}

func (m *appsModule) moveTo(a apps.App, folder, disk string, actor proto.Actor) (*Job, string) {
	in := m.cfg.Installer
	if in == nil {
		return nil, "the installer is not available"
	}
	have, set := m.installed(a)
	if !set {
		return nil, a.Name + " is not installed"
	}
	if have.Ref != apps.Effective(a, have).Ref() {
		return nil, a.Name + " is " + have.Version + "; update it to " + a.Version + " first, then move it"
	}
	_, to, what, problem := m.whereTo(a, have, folder, disk)
	if problem != "" {
		return nil, problem
	}
	return in.startApp(a, "move", actor.User, []string{"Moving " + what + " to " + to},
		func(r runner) string {
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
			defer cancel()
			r.step(0, "running", "")
			out, err := in.ops.App(ctx, installer.AppRequest{Op: "move", App: a.ID, Folder: folder, To: to},
				func(line string) { r.detail(0, line) })
			if m.cfg.Gate != nil {
				m.cfg.Gate.Changed(ctx, a.Name+" moved to "+to, actor.User)
			}
			if err != nil {
				r.step(0, "failed", err.Error())
				return err.Error()
			}
			r.step(0, "done", out)
			return ""
		})
}

func (m *appsModule) drop(a apps.App, path string, actor proto.Actor) (*Job, string) {
	in := m.cfg.Installer
	if in == nil {
		return nil, "the installer is not available"
	}
	found := false
	for _, c := range m.oldCopies(a.ID) {
		found = found || c.Path == path
	}
	if !found {
		return nil, path + " is not an old copy of " + a.Name + " the panel kept"
	}
	return in.startApp(a, "drop", actor.User, []string{"Removing the old copy at " + path},
		func(r runner) string {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
			defer cancel()
			r.step(0, "running", "")
			out, err := in.ops.App(ctx, installer.AppRequest{Op: "drop", App: a.ID, Path: path},
				func(line string) { r.detail(0, line) })
			if err != nil {
				r.step(0, "failed", err.Error())
				return err.Error()
			}
			r.step(0, "done", out)
			return ""
		})
}

func (m *appsModule) registerMove(reg *Registry, needs []UnveilPath) {
	type moveArgs struct {
		ID     string `json:"id"`
		Folder string `json:"folder"` // "" for its own data
		Disk   string `json:"disk"`   // "" for back to this machine
		Path   string `json:"path"`   // apps.drop: the old copy
	}
	parse := func(raw json.RawMessage) (moveArgs, apps.App, error) {
		var a moveArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return a, apps.App{}, proto.Errorf(proto.CodeBadArgs, "args must name an app")
		}
		app, ok := apps.Get(a.ID)
		if !ok {
			return a, app, proto.Errorf(proto.CodeBadArgs, "there is no app called %q", a.ID)
		}
		if a.Folder != "" && !app.HasFolder(a.Folder) {
			return a, app, proto.Errorf(proto.CodeBadArgs, "%s has no folder %q", app.Name, a.Folder)
		}
		if a.Disk != "" && !nas.ValidName(a.Disk) {
			return a, app, proto.Errorf(proto.CodeBadArgs, "%q is not a disk's name", a.Disk)
		}
		return a, app, nil
	}
	reg.Add(&Verb{
		Name: "apps.move", Module: apps.Module, Mutates: true, Needs: needs,
		Summary: "Move an app's folder, or its own data, to a disk the NAS module mounts, or back: stopped, copied, checked, switched and started again; the old copy is kept.",
		Validate: func(raw json.RawMessage) error {
			_, _, err := parse(raw)
			return err
		},
		Detail: func(raw json.RawMessage) string {
			a, app, _ := parse(raw)
			what := app.Name + "'s own data"
			if a.Folder != "" {
				what = app.Name + "'s folder " + a.Folder
			}
			if a.Disk == "" {
				return "moving " + what + " back to this machine"
			}
			return "moving " + what + " to " + a.Disk
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, app, err := parse(req.Args)
			if err != nil {
				return nil, err
			}
			return jobResult(m.moveTo(app, a.Folder, a.Disk, req.Actor))
		},
	})
	reg.Add(&Verb{
		Name: "apps.drop", Module: apps.Module, Mutates: true, Needs: needs,
		Summary: "Remove an old copy a move left of an app's folder or data.",
		Validate: func(raw json.RawMessage) error {
			a, _, err := parse(raw)
			if err == nil && a.Path == "" {
				err = proto.Errorf(proto.CodeBadArgs, "which old copy?")
			}
			return err
		},
		Detail: func(raw json.RawMessage) string {
			a, app, _ := parse(raw)
			return "removing " + app.Name + "'s old copy at " + a.Path
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, app, err := parse(req.Args)
			if err != nil {
				return nil, err
			}
			return jobResult(m.drop(app, a.Path, req.Actor))
		},
	})
}
