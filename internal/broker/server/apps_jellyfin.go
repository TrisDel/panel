package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"

	"panel/internal/apps"
	"panel/internal/broker/proto"
	"panel/internal/jellyfin"
)

/* Jellyfin's add-on (1.108.0 as the Media module; decisions 62, 67, 68):
 * the one thing the panel holds of Jellyfin is an API key, made by Connect
 * with an administrator's password that is used once and not kept. With
 * it the broker reads what is playing and sends pause, resume and stop.
 * A Jellyfin not set up yet gets its first administrator from Connect,
 * here on 127.0.0.1 while its port is shut. Its users and libraries are
 * made in Jellyfin. */

// mediaKey is what the panel keeps of Jellyfin: jellyfin.json, 0600.
type mediaKey struct {
	Key         string    `json:"key,omitempty"`
	DeviceID    string    `json:"device_id"`
	ConnectedAs string    `json:"connected_as,omitempty"`
	ConnectedBy string    `json:"connected_by,omitempty"`
	Connected   time.Time `json:"connected,omitzero"`
	/* SetUp is Jellyfin having its administrator: until then its port
	 * stays shut (1.108.0, decided with the operator after the review), so
	 * nobody on the network can finish its setup first. */
	SetUp bool `json:"set_up,omitempty"`
	/* Hardware is what the panel did about hardware transcoding, once,
	 * after Jellyfin was first given the graphics chip (1.126.0): "vaapi"
	 * turned on, or "left" -- Jellyfin already had one chosen. Either
	 * way it is not touched again: from then on it is the operator's, in
	 * Jellyfin's dashboard. */
	Hardware string `json:"hardware,omitempty"`
}

var sessionIDRE = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

type jellyfinAddon struct {
	m   *appsModule
	app apps.App
	/* mu is held for each read-and-rewrite of the key file (review,
	 * 1.109.0): every open Apps page reads it, and a set-up mark written
	 * over a Connect would lose the new key. Never across a request to
	 * Jellyfin. */
	mu sync.Mutex
}

func newJellyfinAddon(m *appsModule) *jellyfinAddon {
	return &jellyfinAddon{m: m, app: apps.Jellyfin}
}

func (j *jellyfinAddon) register(reg *Registry, needs []UnveilPath) {
	type connArgs struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	parseConn := func(raw json.RawMessage) (connArgs, error) {
		var a connArgs
		if err := json.Unmarshal(raw, &a); err != nil || a.Username == "" || a.Password == "" ||
			len(a.Username) > 128 || len(a.Password) > 512 {
			return a, proto.Errorf(proto.CodeBadArgs, "args must be a Jellyfin name and password")
		}
		return a, nil
	}
	reg.Add(&Verb{
		Name: "apps.jellyfin.connect", Module: apps.Module, Mutates: true, Sensitive: true, Needs: needs,
		Summary: "Connect the panel to Jellyfin: sign in once as an administrator (made first, if Jellyfin has none), make an API key, sign out; only the key is kept.",
		Validate: func(args json.RawMessage) error {
			_, err := parseConn(args)
			return err
		},
		Detail: func(args json.RawMessage) string {
			a, _ := parseConn(args)
			return "connected to Jellyfin as " + a.Username
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := parseConn(req.Args)
			if err != nil {
				return nil, err
			}
			return j.connect(ctx, a.Username, a.Password, req.Actor), nil
		},
	})
	reg.Add(&Verb{
		Name: "apps.jellyfin.disconnect", Module: apps.Module, Mutates: true, Needs: needs,
		Summary: "Forget the panel's key for Jellyfin, and delete it in Jellyfin when it answers.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return j.disconnect(ctx, req.Actor), nil
		},
	})
	reg.Add(&Verb{
		Name: "apps.jellyfin.sessions", Module: apps.Module, HighVolume: true, Needs: needs,
		Summary: "What Jellyfin's clients are playing.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return j.sessions(ctx), nil
		},
	})

	type cmdArgs struct {
		Session string `json:"session"`
		Command string `json:"command"`
	}
	parseCmd := func(raw json.RawMessage) (cmdArgs, error) {
		var a cmdArgs
		if err := json.Unmarshal(raw, &a); err != nil || !sessionIDRE.MatchString(a.Session) {
			return a, proto.Errorf(proto.CodeBadArgs, "args must name a session")
		}
		if _, ok := jellyfin.Commands[a.Command]; !ok {
			return a, proto.Errorf(proto.CodeBadArgs, "command is pause, resume or stop")
		}
		return a, nil
	}
	reg.Add(&Verb{
		Name: "apps.jellyfin.command", Module: apps.Module, Mutates: true, Needs: needs,
		Summary: "Pause, resume or stop what one of Jellyfin's clients is playing.",
		Validate: func(args json.RawMessage) error {
			_, err := parseCmd(args)
			return err
		},
		Detail: func(args json.RawMessage) string {
			a, _ := parseCmd(args)
			return a.Command + " Jellyfin session " + a.Session
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := parseCmd(req.Args)
			if err != nil {
				return nil, err
			}
			k := j.loadKey()
			if k.Key == "" {
				return map[string]any{"ok": false, "problem": "the panel is not connected to Jellyfin"}, nil
			}
			cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			if err := j.client(k).Command(cctx, k.Key, a.Session, a.Command); err != nil {
				return map[string]any{"ok": false, "problem": jellyfinProblem(err)}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	})
}

func (j *jellyfinAddon) keyPath() string {
	return filepath.Join(j.m.cfg.MediaStateDir, "jellyfin.json")
}

func (j *jellyfinAddon) loadKey() mediaKey {
	var k mediaKey
	if b, err := os.ReadFile(j.keyPath()); err == nil {
		json.Unmarshal(b, &k)
	}
	return k
}

func (j *jellyfinAddon) saveKey(k mediaKey) error {
	b, _ := json.MarshalIndent(k, "", "  ")
	return installFile(j.keyPath(), b, 0o600)
}

// deviceID is this panel's, for Jellyfin: made once, kept with the key.
func (j *jellyfinAddon) deviceID() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	k := j.loadKey()
	if k.DeviceID != "" {
		return k.DeviceID
	}
	b := make([]byte, 12)
	rand.Read(b)
	k.DeviceID = "panel-" + hex.EncodeToString(b)
	if err := j.saveKey(k); err != nil {
		j.m.cfg.Logger.Printf("apps: jellyfin: %v", err)
	}
	return k.DeviceID
}

func (j *jellyfinAddon) client(k mediaKey) *jellyfin.Client {
	id := k.DeviceID
	if id == "" {
		id = j.deviceID()
	}
	return jellyfin.New(j.m.url(j.app), id, j.m.cfg.Version)
}

// jellyfinProblem says a Jellyfin failure in a sentence.
func jellyfinProblem(err error) string {
	switch {
	case errors.Is(err, jellyfin.ErrNotAnswering):
		return "Jellyfin is not answering; it may still be starting"
	case errors.Is(err, jellyfin.ErrRefused):
		return "Jellyfin refused the panel's key; it was deleted in Jellyfin -- connect again"
	}
	return err.Error()
}

func (j *jellyfinAddon) ready() bool { return j.loadKey().SetUp }

/* useGPU turns Jellyfin's hardware transcoding on, the first time it is
 * connected with the graphics chip in its unit (1.126.0; the operator
 * left the choice to the panel): VA-API on the chip's node, which serves
 * every Intel generation and AMD alike. Once only, whatever the outcome
 * but a failure to ask, which is tried again at the next look. */
func (j *jellyfinAddon) useGPU(ctx context.Context) {
	k := j.loadKey()
	if k.Key == "" || k.Hardware != "" {
		return
	}
	have, set := j.m.installed(j.app)
	if !set || have.GPU == "" {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	changed, was, err := j.client(k).UseVAAPI(cctx, k.Key, have.GPU)
	if err != nil {
		j.m.cfg.Logger.Printf("apps: jellyfin: hardware transcoding not set yet: %s", jellyfinProblem(err))
		return
	}
	done := "left"
	if changed {
		done = "vaapi"
		j.m.cfg.Logger.Printf("apps: Jellyfin transcodes on the graphics chip now (VA-API, %s)", have.GPU)
	} else {
		j.m.cfg.Logger.Printf("apps: Jellyfin already has hardware transcoding chosen (%s); left as it is", was)
	}
	j.mu.Lock()
	now := j.loadKey()
	if now.Key == k.Key {
		now.Hardware = done
		if err := j.saveKey(now); err != nil {
			j.m.cfg.Logger.Printf("apps: jellyfin: %v", err)
		}
	}
	j.mu.Unlock()
}

/* markSetUp records whether Jellyfin has its administrator and, when that
 * changed, has the firewall follow. */
func (j *jellyfinAddon) markSetUp(ctx context.Context, done bool) {
	j.mu.Lock()
	k := j.loadKey()
	if k.SetUp == done {
		j.mu.Unlock()
		return
	}
	k.SetUp = done
	err := j.saveKey(k)
	j.mu.Unlock()
	if err != nil {
		j.m.cfg.Logger.Printf("apps: jellyfin: %v", err)
		return
	}
	if done {
		j.m.cfg.Logger.Printf("apps: Jellyfin has its administrator; its port opens to the local networks")
	} else {
		j.m.cfg.Logger.Printf("apps: Jellyfin is not set up; its port stays shut until it is")
	}
	if j.m.cfg.Gate != nil {
		what := "Jellyfin isn't set up, so its port stays shut"
		if done {
			what = "Jellyfin has its administrator, so its port opens"
		}
		j.m.cfg.Gate.Changed(ctx, what, "")
	}
}

func (j *jellyfinAddon) info(ctx context.Context) map[string]any {
	k := j.loadKey()
	out := map[string]any{"connected": k.Key != ""}
	if k.Key != "" {
		out["connected_as"], out["connected_at"] = k.ConnectedAs, k.Connected
	}
	pi, err := j.client(k).PublicInfo(ctx)
	if err != nil {
		out["answering"], out["problem"] = false, jellyfinProblem(err)
		return out
	}
	done := pi.StartupWizardCompleted == nil || *pi.StartupWizardCompleted
	out["answering"], out["version"], out["server_name"], out["set_up"] = true, pi.Version, pi.ServerName, done
	// Set up some other way -- kept from before a reinstall.
	j.markSetUp(ctx, done)
	j.useGPU(ctx)
	if have, _ := j.m.installed(j.app); have.GPU != "" {
		out["gpu"] = have.GPU
		out["hardware"] = j.loadKey().Hardware
	}
	return out
}

func (j *jellyfinAddon) connect(ctx context.Context, user, password string, actor proto.Actor) map[string]any {
	if _, set := j.m.installed(j.app); !set {
		return map[string]any{"ok": false, "problem": "Jellyfin is not installed"}
	}
	if problem := j.m.listener(j.app, j.app.WebPort()); problem != "" {
		return map[string]any{"ok": false, "problem": problem}
	}
	old := j.loadKey()
	c := j.client(old)
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	/* Not set up yet: this name and password become its administrator
	 * first, here on 127.0.0.1 while its port is shut. */
	info, err := c.PublicInfo(cctx)
	if err != nil {
		return map[string]any{"ok": false, "problem": jellyfinProblem(err)}
	}
	made := false
	if info.StartupWizardCompleted != nil && !*info.StartupWizardCompleted {
		if err := c.FirstAdmin(cctx, user, password); err != nil {
			return map[string]any{"ok": false, "problem": jellyfinProblem(err)}
		}
		made = true
		j.m.cfg.Logger.Printf("apps: made Jellyfin's administrator %s, by %s", user, actor.User)
	}
	key, err := c.Connect(cctx, user, password, "Panel")
	if err != nil {
		return map[string]any{"ok": false, "problem": jellyfinProblem(err)}
	}
	j.mu.Lock()
	/* Set up as it is now, not as it was read before signing in: the
	 * catalogue may have marked it meanwhile. */
	before := j.loadKey()
	k := mediaKey{Key: key, DeviceID: c.DeviceID, ConnectedAs: user, ConnectedBy: actor.User,
		Connected: time.Now().UTC(), SetUp: before.SetUp, Hardware: before.Hardware}
	err = j.saveKey(k)
	j.mu.Unlock()
	if err != nil {
		// Not kept, so not left in Jellyfin either.
		c.Revoke(cctx, key)
		return map[string]any{"ok": false, "problem": "the key could not be kept: " + err.Error()}
	}
	// The key it replaces, deleted in Jellyfin: one key per panel.
	if old.Key != "" && old.Key != key {
		c.Revoke(cctx, old.Key)
	}
	j.m.cfg.Logger.Printf("apps: connected to Jellyfin as %s, by %s", user, actor.User)
	j.markSetUp(ctx, true)
	j.useGPU(ctx)
	return map[string]any{"ok": true, "made_administrator": made}
}

func (j *jellyfinAddon) disconnect(ctx context.Context, actor proto.Actor) map[string]any {
	k := j.loadKey()
	if k.Key == "" {
		return map[string]any{"ok": true}
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	revoked := j.client(k).Revoke(cctx, k.Key) == nil
	j.mu.Lock()
	now := j.loadKey()
	err := j.saveKey(mediaKey{DeviceID: now.DeviceID, SetUp: now.SetUp, Hardware: now.Hardware})
	j.mu.Unlock()
	if err != nil {
		return map[string]any{"ok": false, "problem": err.Error()}
	}
	j.m.cfg.Logger.Printf("apps: disconnected from Jellyfin, by %s", actor.User)
	out := map[string]any{"ok": true}
	if !revoked {
		out["problem"] = "the panel forgot its key, and Jellyfin did not answer to delete it; " +
			"delete the key named Panel in Jellyfin's dashboard (API Keys)"
	}
	return out
}

func (j *jellyfinAddon) sessions(ctx context.Context) map[string]any {
	k := j.loadKey()
	if k.Key == "" {
		return map[string]any{"connected": false, "sessions": []jellyfin.Session{}}
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	got, err := j.client(k).Sessions(cctx, k.Key)
	if err != nil {
		return map[string]any{"connected": true, "sessions": []jellyfin.Session{}, "problem": jellyfinProblem(err)}
	}
	return map[string]any{"connected": true, "sessions": got}
}

func (j *jellyfinAddon) effect(ctx context.Context) string {
	got := j.sessions(ctx)
	playing := 0
	if ss, ok := got["sessions"].([]jellyfin.Session); ok {
		for _, s := range ss {
			if s.Playing {
				playing++
			}
		}
	}
	switch playing {
	case 0:
		return ""
	case 1:
		return "something playing on Jellyfin stops with it"
	}
	return fmt.Sprintf("%d things playing on Jellyfin stop with it", playing)
}

// purge forgets the key, deleting it in Jellyfin first if it answers.
func (j *jellyfinAddon) purge(ctx context.Context) (string, error) {
	k := j.loadKey()
	if k.Key != "" {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		j.client(k).Revoke(cctx, k.Key)
		cancel()
	}
	j.mu.Lock()
	err := os.Remove(j.keyPath())
	j.mu.Unlock()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return "the panel's key for Jellyfin", nil
}

// fileOwner is a file's owner's uid.
func fileOwner(fi os.FileInfo) (int, bool) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid), true
	}
	return 0, false
}
