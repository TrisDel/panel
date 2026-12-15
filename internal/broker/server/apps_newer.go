package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"panel/internal/apps"
	"panel/internal/broker/proto"
	"panel/internal/installer"
)

/* Newer versions than the panel carries (1.212.0; apps/newer.go,
 * installer/appnewer.go).
 *
 * Once a day the installer is asked, for each installed app, for the
 * newest small step past what it runs; what it finds is kept here and
 * shown on the page, on Home, and -- once a version -- in a notification,
 * which the web tier sends. Not for an app with a release's update
 * waiting: that comes first. The person moves an app on as a job: the
 * installer checks the image here and copies the data, then this waits
 * for the app to answer, and puts it back if it doesn't. For 14 days the
 * page has Keep and Undo; then the copy goes by itself. */

// newerFound is what the daily look found for one app.
type newerFound struct {
	From    string    `json:"from"` // the version it was found for
	Tag     string    `json:"tag"`
	Version string    `json:"version"`
	Digest  string    `json:"digest"`
	Checked time.Time `json:"checked"`
}

func (m *appsModule) newerPath() string { return filepath.Join(m.cfg.StateDir, "newer.json") }

func (m *appsModule) loadNewer() map[string]newerFound {
	out := map[string]newerFound{}
	if b, err := os.ReadFile(m.newerPath()); err == nil {
		json.Unmarshal(b, &out)
	}
	return out
}

func (m *appsModule) saveNewer(n map[string]newerFound) {
	b, _ := json.MarshalIndent(n, "", "  ")
	tmp := m.newerPath() + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, m.newerPath())
	}
}

/* newerOf is what was found for the app as it runs now: nothing once it
 * has moved, or when a release's update is waiting. */
func (m *appsModule) newerOf(a apps.App, have apps.Installed) (newerFound, bool) {
	n, ok := m.loadNewer()[a.ID]
	if !ok || n.From != have.Version || have.Ref != apps.Effective(a, have).Ref() ||
		!apps.SmallUpdate(have.Version, n.Tag) {
		return newerFound{}, false
	}
	return n, true
}

// newerEntry adds to a page's entry what was found and the way back.
func (m *appsModule) newerEntry(e map[string]any, a apps.App, have apps.Installed) {
	if n, ok := m.newerOf(a, have); ok {
		e["newer"] = map[string]any{"version": n.Version, "checked": n.Checked}
	}
	if u, ok := apps.UndoOf(m.cfg.DataRoot, a.ID); ok {
		e["undo"] = map[string]any{"from": apps.ShownVersion(u.FromVersion), "to": apps.ShownVersion(u.ToVersion),
			"at": u.At, "until": u.Until, "bytes": u.Bytes}
	}
	e["ahead"] = apps.Ahead(a, have)
}

/* checkNewer asks the installer about each installed app, and keeps what
 * it finds. An app the registry couldn't be asked about keeps what was
 * found before. */
func (m *appsModule) checkNewer(ctx context.Context) {
	ops := m.ops()
	if ops == nil {
		return
	}
	found := m.loadNewer()
	for _, a := range apps.All() {
		have, set := m.installed(a)
		if !set {
			delete(found, a.ID)
			continue
		}
		// A release's update first: it is checked, and this is not.
		if have.Ref != apps.Effective(a, have).Ref() {
			delete(found, a.ID)
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		out, err := ops.App(cctx, installer.AppRequest{Op: "latest", App: a.ID}, nil)
		cancel()
		if err != nil {
			m.cfg.Logger.Printf("apps: %v", err)
			continue
		}
		var got struct {
			Found bool       `json:"found"`
			From  string     `json:"from"`
			Newer apps.Newer `json:"newer"`
		}
		if json.Unmarshal([]byte(out), &got) != nil {
			continue
		}
		if !got.Found {
			delete(found, a.ID)
			continue
		}
		was, seen := found[a.ID]
		found[a.ID] = newerFound{From: got.From, Tag: got.Newer.Tag, Version: got.Newer.Version,
			Digest: got.Newer.Digest, Checked: time.Now().UTC()}
		if !seen || was.Tag != got.Newer.Tag {
			m.cfg.Logger.Printf("apps: %s %s is out (%s runs %s)", a.Name, got.Newer.Version, a.Name, apps.ShownVersion(got.From))
		}
	}
	m.saveNewer(found)
}

/* tidyUndos lets each way back go once its 14 days are over: Keep, as
 * the panel. */
func (m *appsModule) tidyUndos() {
	in := m.cfg.Installer
	if in == nil {
		return
	}
	for _, u := range apps.Undos(m.cfg.DataRoot) {
		if time.Now().Before(u.Until) {
			continue
		}
		a, ok := apps.Get(u.App)
		if !ok || m.busy(a) != "" {
			continue
		}
		if _, problem := m.keep(a, proto.Actor{User: "the panel"}); problem != "" {
			m.cfg.Logger.Printf("apps: letting %s's undo copy go: %s", a.Name, problem)
		}
	}
}

// runNewer is the daily look, and the hourly tidy.
func (m *appsModule) runNewer(first time.Duration) {
	time.Sleep(first)
	last := time.Time{}
	for {
		if time.Since(last) >= 24*time.Hour {
			m.checkNewer(context.Background())
			last = time.Now()
		}
		m.tidyUndos()
		time.Sleep(time.Hour)
	}
}

/* selfUpdate moves an app to the newer version found for it: the
 * installer's part, then waiting for it to answer. */
func (m *appsModule) selfUpdate(a apps.App, version string, actor proto.Actor) (*Job, string) {
	in := m.cfg.Installer
	if in == nil {
		return nil, "the installer is not available"
	}
	have, set := m.installed(a)
	if !set {
		return nil, a.Name + " is not installed"
	}
	n, ok := m.newerOf(a, have)
	if !ok || n.Version != version {
		return nil, "there is no newer " + a.Name + " " + version + " to move to; the page may be out of date"
	}
	if _, pending := apps.UndoOf(m.cfg.DataRoot, a.ID); pending {
		return nil, a.Name + "'s last update can still be undone: keep it or undo it first"
	}
	on := m.isOn(a.ID)
	steps := []string{"Downloading " + a.Name + " " + n.Version + ", checking it on this machine and copying its data"}
	if on {
		steps = append(steps, "Waiting for "+a.Name+" "+n.Version+" to answer")
	}
	return in.startApp(a, "selfupdate", actor.User, steps, func(r runner) string {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Minute)
		defer cancel()
		r.step(0, "running", "")
		out, err := in.ops.App(ctx, installer.AppRequest{Op: "selfupdate", App: a.ID, Version: n.Tag, Digest: n.Digest},
			func(line string) { r.detail(0, line) })
		if err != nil {
			r.step(0, "failed", err.Error())
			return err.Error()
		}
		r.step(0, "done", out)
		found := m.loadNewer()
		delete(found, a.ID)
		m.saveNewer(found)
		if !on {
			return ""
		}
		r.step(1, "running", "")
		wait, every := m.cfg.AnswerWait, 5*time.Second
		if wait == 0 {
			wait = 5 * time.Minute
		} else {
			every = wait / 10
		}
		for deadline := time.Now().Add(wait); time.Now().Before(deadline); time.Sleep(every) {
			hctx, hcancel := context.WithTimeout(ctx, 3*time.Second)
			ok := m.health(hctx, a)
			hcancel()
			if ok {
				r.step(1, "done", a.Name+" "+n.Version+" answers")
				return ""
			}
		}
		/* Not answering after five minutes: put back as it was, without
		 * being asked. */
		r.detail(1, "It didn't answer in five minutes; putting "+apps.ShownVersion(have.Version)+" back")
		back, err := in.ops.App(context.WithoutCancel(ctx), installer.AppRequest{Op: "undo", App: a.ID},
			func(line string) { r.detail(1, line) })
		if err != nil {
			problem := a.Name + " " + n.Version + " didn't answer, and putting " + apps.ShownVersion(have.Version) + " back failed: " + err.Error()
			r.step(1, "failed", problem)
			return problem
		}
		problem := a.Name + " " + n.Version + " didn't answer in five minutes, so " + back
		r.step(1, "failed", problem)
		return problem
	})
}

// undoUpdate puts back the version an app ran before its update, and its data.
func (m *appsModule) undoUpdate(a apps.App, actor proto.Actor) (*Job, string) {
	in := m.cfg.Installer
	if in == nil {
		return nil, "the installer is not available"
	}
	u, ok := apps.UndoOf(m.cfg.DataRoot, a.ID)
	if !ok {
		return nil, a.Name + " has no update to undo"
	}
	return m.installerStep(a, "undo", actor, "Putting "+a.Name+" "+apps.ShownVersion(u.FromVersion)+" back, with its data from "+
		u.At.Local().Format("2 January"), installer.AppRequest{Op: "undo", App: a.ID})
}

// keep lets an update's way back go: the copy of the data, and the old image.
func (m *appsModule) keep(a apps.App, actor proto.Actor) (*Job, string) {
	if m.cfg.Installer == nil {
		return nil, "the installer is not available"
	}
	u, ok := apps.UndoOf(m.cfg.DataRoot, a.ID)
	if !ok {
		return nil, a.Name + " has no update to keep"
	}
	return m.installerStep(a, "keep", actor, "Keeping "+a.Name+" "+apps.ShownVersion(u.ToVersion)+
		": removing the copy of its data and "+apps.ShownVersion(u.FromVersion), installer.AppRequest{Op: "keep", App: a.ID})
}

// installerStep is a job of one step: the installer asked one thing.
func (m *appsModule) installerStep(a apps.App, action string, actor proto.Actor, step string, req installer.AppRequest) (*Job, string) {
	in := m.cfg.Installer
	return in.startApp(a, action, actor.User, []string{step}, func(r runner) string {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
		defer cancel()
		r.step(0, "running", "")
		out, err := in.ops.App(ctx, req, func(line string) { r.detail(0, line) })
		if err != nil {
			r.step(0, "failed", err.Error())
			return err.Error()
		}
		r.step(0, "done", out)
		return ""
	})
}

// dataSize is what a copy of the app's data needs, and the room beside it, for the page to say first.
func (m *appsModule) dataSize(ctx context.Context, a apps.App) map[string]any {
	ops := m.ops()
	if ops == nil {
		return map[string]any{"ok": false, "problem": "the installer is not available"}
	}
	out, err := ops.App(ctx, installer.AppRequest{Op: "datasize", App: a.ID}, nil)
	if err != nil {
		return map[string]any{"ok": false, "problem": err.Error()}
	}
	var got struct {
		Bytes int64  `json:"bytes"`
		Free  uint64 `json:"free"`
	}
	json.Unmarshal([]byte(out), &got)
	return map[string]any{"ok": true, "bytes": got.Bytes, "free": got.Free,
		"room": uint64(got.Bytes+got.Bytes/10+64<<20) <= got.Free}
}

// newerList is every app with a newer version, and every way back: for the web tier's notifications.
func (m *appsModule) newerList() map[string]any {
	newer, undo := []map[string]any{}, []map[string]any{}
	for _, a := range apps.All() {
		have, set := m.installed(a)
		if !set {
			continue
		}
		if n, ok := m.newerOf(a, have); ok {
			newer = append(newer, map[string]any{"id": a.ID, "name": a.Name, "version": n.Version,
				"from": apps.ShownVersion(have.Version)})
		}
		if u, ok := apps.UndoOf(m.cfg.DataRoot, a.ID); ok {
			undo = append(undo, map[string]any{"id": a.ID, "name": a.Name, "from": apps.ShownVersion(u.FromVersion),
				"to": apps.ShownVersion(u.ToVersion), "until": u.Until, "bytes": u.Bytes})
		}
	}
	return map[string]any{"newer": newer, "undo": undo}
}
