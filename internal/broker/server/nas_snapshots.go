package server

import (
	"context"
	"encoding/json"
	"path"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/installer"
	"panel/internal/nas"
)

/* Snapshots, as the broker sees them (1.191.0; decisions 379-380). It
 * reaches neither /srv nor btrfs, so the installer takes them, lets them
 * go, lists a folder of one and restores from one; the broker asks it
 * every minute -- with the disks' tending, and not while a job runs -- and
 * keeps its answer for the page. */

// snapsOf is the last answer about a disk's snapshots, or nothing yet.
func (m *nasModule) snapsOf(name string) (installer.SnapDisk, bool) {
	m.snapMu.Lock()
	defer m.snapMu.Unlock()
	d, ok := m.snaps[name]
	return d, ok
}

// snapOnce asks the installer to take this hour's snapshots, and keeps what it says.
func (m *nasModule) snapOnce() {
	in := m.cfg.Installer
	if in == nil || in.ops == nil || (m.cfg.Gate != nil && !m.cfg.Gate.Enabled(NASModule)) || in.running() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := in.ops.Disk(ctx, installer.DiskRequest{Op: "snapshot"}, nil)
	if err != nil {
		m.cfg.Logger.Printf("nas: snapshots: %v", err)
		return
	}
	var rep installer.SnapReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		m.cfg.Logger.Printf("nas: snapshots: the installer's answer: %v", err)
		return
	}
	m.snapMu.Lock()
	defer m.snapMu.Unlock()
	for name, d := range rep.Disks {
		if d.Problem != "" && d.Problem != m.snaps[name].Problem {
			m.cfg.Logger.Printf("nas: snapshots of %s: %s", name, d.Problem)
		}
	}
	m.snaps = rep.Disks
}

// snapState is a btrfs disk's snapshots, for the page: the times, newest first.
func (m *nasModule) snapState(x nas.Mounted) map[string]any {
	d, ok := m.snapsOf(x.Name)
	if !ok {
		return map[string]any{"snaps": []string{}, "asked": false}
	}
	snaps := make([]string, 0, len(d.Snaps))
	for i := len(d.Snaps) - 1; i >= 0; i-- {
		snaps = append(snaps, d.Snaps[i])
	}
	return map[string]any{"snaps": snaps, "asked": true, "paused": d.Paused, "problem": d.Problem}
}

type snapArgs struct {
	Name string `json:"name"`
	Snap string `json:"snap"`
	Path string `json:"path"`
}

func (m *nasModule) registerSnapshots(reg *Registry) {
	parse := func(raw json.RawMessage, op string) (installer.DiskRequest, error) {
		var a snapArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return installer.DiskRequest{}, proto.Errorf(proto.CodeBadArgs, "args must name a disk, a snapshot and a path")
		}
		r := installer.DiskRequest{Op: op, Name: a.Name, Snap: a.Snap, Path: a.Path}
		if err := r.Check(); err != nil {
			return r, proto.Errorf(proto.CodeBadArgs, "%s", err.Error())
		}
		return r, nil
	}
	reg.Add(&Verb{
		Name: "nas.snapshots.browse", Module: NASModule,
		Summary:  "List a folder as it was in one of a disk's snapshots, and whether each thing in it is there now.",
		Validate: func(raw json.RawMessage) error { _, err := parse(raw, "snapls"); return err },
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			r, err := parse(req.Args, "snapls")
			if err != nil {
				return nil, err
			}
			in := m.cfg.Installer
			if in == nil || in.ops == nil {
				return map[string]any{"ok": false, "problem": "the installer is not available"}, nil
			}
			c, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			out, err := in.ops.Disk(c, r, nil)
			if err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				return nil, err
			}
			got["ok"] = true
			return got, nil
		},
	})
	/* A folder on a disk now, to choose one to share (1.215.0; nas/folders.go):
	 * its folders counted, its files greyed. Only read. */
	reg.Add(&Verb{
		Name: "nas.folders.browse", Module: NASModule,
		Summary: "List a folder on a disk the panel mounts -- its folders, and some of its files -- to choose one to share.",
		Validate: func(raw json.RawMessage) error {
			var a snapArgs
			if err := json.Unmarshal(raw, &a); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "args must name a disk and a path")
			}
			r := installer.DiskRequest{Op: "ls", Name: a.Name, Path: a.Path}
			if err := r.Check(); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "%s", err.Error())
			}
			return nil
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			var a snapArgs
			json.Unmarshal(req.Args, &a)
			in := m.cfg.Installer
			if in == nil || in.ops == nil {
				return map[string]any{"ok": false, "problem": "the installer is not available"}, nil
			}
			c, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			out, err := in.ops.Disk(c, installer.DiskRequest{Op: "ls", Name: a.Name, Path: a.Path}, nil)
			if err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				return nil, err
			}
			got["ok"] = true
			return got, nil
		},
	})
	reg.Add(&Verb{
		Name: "nas.snapshots.restore", Module: NASModule, Mutates: true,
		Summary: "Copy a file or folder back from a disk's snapshot to where it was; beside what is there now, never over it.",
		Validate: func(raw json.RawMessage) error {
			r, err := parse(raw, "restore")
			if err == nil && r.Path == "" {
				err = proto.Errorf(proto.CodeBadArgs, "choose a file or a folder to restore, not the whole disk")
			}
			return err
		},
		Detail: func(raw json.RawMessage) string {
			r, _ := parse(raw, "restore")
			when := r.Snap
			if t, ok := nas.SnapTime(r.Snap); ok {
				when = t.Local().Format("2 Jan 2006 15:04")
			}
			return "restoring " + r.Name + ":/" + r.Path + " from " + when
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			r, err := parse(req.Args, "restore")
			if err != nil {
				return nil, err
			}
			return jobResult(m.restore(r, req.Actor))
		},
	})
}

// restore starts the job that copies something back from a snapshot.
func (m *nasModule) restore(r installer.DiskRequest, actor proto.Actor) (*Job, string) {
	in := m.cfg.Installer
	if in == nil {
		return nil, "the installer is not available"
	}
	if r.Path == "" {
		return nil, "choose a file or a folder to restore, not the whole disk"
	}
	if _, ok := m.snapsOf(r.Name); !ok {
		return nil, r.Name + " keeps no snapshots"
	}
	when := r.Snap
	if t, ok := nas.SnapTime(r.Snap); ok {
		when = t.Local().Format("2 Jan 2006 15:04")
	}
	steps := []string{"Copying " + r.Path + " on " + r.Name + " back from " + when}
	return in.startJobOf(Job{Module: NASModule, Disk: r.Name, Name: path.Base(r.Path), Action: "restore", By: actor.User}, steps,
		func(run runner) string {
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
			defer cancel()
			run.step(0, "running", "")
			out, err := in.ops.Disk(ctx, r, func(line string) { run.detail(0, line) })
			if err != nil {
				run.step(0, "failed", err.Error())
				return err.Error()
			}
			run.step(0, "done", out)
			return ""
		})
}
