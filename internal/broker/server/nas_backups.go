package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"

	"panel/internal/broker/proto"
	"panel/internal/durable"
	"panel/internal/nas"
)

/* Other panels' backups, kept on this NAS (1.183.0; design/appliances.md,
 * decisions 366-369). The core has them from the panel that sent them, over
 * the paired connection; here they are written into that panel's folder
 * on a disk the panel mounts, root's alone, and the old ones taken away by
 * the keeping rule (nas.ToRemove). Each is sealed with that panel's
 * passphrase: nothing here can read one. */

type backupsArgs struct {
	Dir  string `json:"dir"`
	Name string `json:"name,omitempty"`
	Data string `json:"data,omitempty"` // base64
}

// maxKeptBackup is the most one backup may be: they are tens of kilobytes.
const maxKeptBackup = 8 << 20

func (m *nasModule) backupMounts() []string {
	_, mounts := m.taken()
	var ats []string
	for _, x := range mounts {
		if nas.Writable(x.FSType) && nas.MountedAt(m.cfg.Roots.Proc, x.At) {
			ats = append(ats, x.At)
		}
	}
	return ats
}

func (m *nasModule) registerBackups(reg *Registry) {
	needs := []UnveilPath{{Path: nas.MountRoot, Perms: "rwc"}}
	parse := func(raw json.RawMessage, withName bool) (backupsArgs, error) {
		var a backupsArgs
		if err := json.Unmarshal(raw, &a); err != nil {
			return a, proto.Errorf(proto.CodeBadArgs, "args must name a folder")
		}
		if !nas.CheckBackupFolder(a.Dir, m.backupMounts()) {
			return a, proto.Errorf(proto.CodeBadArgs, "%q is not a folder for another panel's backups here", a.Dir)
		}
		if withName && !nas.ValidBackupName(a.Name) {
			return a, proto.Errorf(proto.CodeBadArgs, "%q is not a backup's name", a.Name)
		}
		return a, nil
	}
	list := func(dir string) []nas.KeptBackup {
		out := []nas.KeptBackup{}
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if !e.Type().IsRegular() || !nas.ValidBackupName(e.Name()) {
				continue
			}
			if fi, err := e.Info(); err == nil {
				out = append(out, nas.KeptBackup{Name: e.Name(), Size: fi.Size(), At: fi.ModTime().UTC()})
			}
		}
		sort.Slice(out, func(i, j int) bool { return out[i].At.After(out[j].At) })
		return out
	}
	reg.Add(&Verb{
		Name: "nas.backups.put", Module: NASModule, AlsoFor: []string{"core"}, CoreOnly: true, Mutates: true, Needs: needs,
		Summary: "Keep another panel's backup in its folder here, and take away the ones the keeping rule says go.",
		Validate: func(raw json.RawMessage) error {
			_, err := parse(raw, true)
			return err
		},
		Detail: func(raw json.RawMessage) string {
			var a backupsArgs
			json.Unmarshal(raw, &a)
			return "keeping " + a.Name + " in " + a.Dir
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, _ := parse(req.Args, true)
			data, err := base64.StdEncoding.DecodeString(a.Data)
			if err != nil || len(data) == 0 || len(data) > maxKeptBackup {
				return map[string]any{"ok": false, "problem": "that is not a backup to keep"}, nil
			}
			// Both made root's alone: panel-backups and the panel's own folder.
			if err := os.MkdirAll(a.Dir, 0o700); err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			if err := durable.WriteFile(filepath.Join(a.Dir, a.Name), data, 0o600); err != nil {
				return map[string]any{"ok": false, "problem": err.Error()}, nil
			}
			removed := nas.ToRemove(list(a.Dir), time.Now())
			for _, n := range removed {
				os.Remove(filepath.Join(a.Dir, n))
			}
			return map[string]any{"ok": true, "removed": removed}, nil
		},
	})
	reg.Add(&Verb{
		Name: "nas.backups.list", Module: NASModule, AlsoFor: []string{"core"}, CoreOnly: true, Needs: needs,
		Summary: "The backups kept here for another panel, newest first.",
		Validate: func(raw json.RawMessage) error {
			_, err := parse(raw, false)
			return err
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, _ := parse(req.Args, false)
			return map[string]any{"backups": list(a.Dir)}, nil
		},
	})
	reg.Add(&Verb{
		Name: "nas.backups.get", Module: NASModule, AlsoFor: []string{"core"}, CoreOnly: true, Needs: needs,
		Summary: "One of the backups kept here for another panel, to send back to it.",
		Validate: func(raw json.RawMessage) error {
			_, err := parse(raw, true)
			return err
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, _ := parse(req.Args, true)
			data, err := os.ReadFile(filepath.Join(a.Dir, a.Name))
			if err != nil {
				return map[string]any{"ok": false, "problem": "there is no backup called " + a.Name}, nil
			}
			return map[string]any{"ok": true, "data": base64.StdEncoding.EncodeToString(data)}, nil
		},
	})
}
