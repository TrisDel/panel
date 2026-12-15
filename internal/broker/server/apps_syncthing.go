package server

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"panel/internal/apps"
	"panel/internal/broker/proto"
	"panel/internal/syncthing"
)

/* Syncthing's add-on (1.109.0; decision 74): its web page's name and
 * password, chosen when it is installed and set by the panel once it
 * answers, with Syncthing's own key read from its config.xml. Until then
 * its ports stay shut: a Syncthing without a password is anybody's on the
 * network to share folders from. The password is sent once, to
 * 127.0.0.1, and not kept; the panel keeps only that it was set, and by
 * whom. */

// syncthingRecord is what the panel keeps of Syncthing: syncthing.json.
type syncthingRecord struct {
	SetUp bool      `json:"set_up"`
	User  string    `json:"user,omitempty"`
	By    string    `json:"by,omitempty"`
	At    time.Time `json:"at,omitzero"`
}

type syncthingAddon struct {
	m   *appsModule
	app apps.App
	// wait is how long an install waits for Syncthing to answer.
	wait time.Duration
	// mu is held for each read-and-rewrite of syncthing.json.
	mu sync.Mutex
}

func newSyncthingAddon(m *appsModule) *syncthingAddon {
	a, _ := apps.Get("syncthing")
	return &syncthingAddon{m: m, app: a, wait: 3 * time.Minute}
}

func (s *syncthingAddon) register(reg *Registry, needs []UnveilPath) {
	parse := func(raw json.RawMessage) (appAccount, error) {
		var a appAccount
		if err := json.Unmarshal(raw, &a); err != nil {
			return a, proto.Errorf(proto.CodeBadArgs, "args must be a name and a password")
		}
		if err := a.check(); err != nil {
			return a, proto.Errorf(proto.CodeBadArgs, "%s", err.Error())
		}
		return a, nil
	}
	reg.Add(&Verb{
		Name: "apps.syncthing.account", Module: apps.Module, Mutates: true, Sensitive: true, Needs: needs,
		Summary: "Set the name and password of Syncthing's web page, with Syncthing's own key; the password is not kept.",
		Validate: func(args json.RawMessage) error {
			_, err := parse(args)
			return err
		},
		Detail: func(args json.RawMessage) string {
			a, _ := parse(args)
			return "Syncthing's web page to " + a.User + " and a new password"
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			a, err := parse(req.Args)
			if err != nil {
				return nil, err
			}
			if _, set := s.m.installed(s.app); !set {
				return map[string]any{"ok": false, "problem": "Syncthing is not installed"}, nil
			}
			if b := s.m.busy(s.app); b != "" {
				return map[string]any{"ok": false, "problem": b + "; wait for it to finish"}, nil
			}
			cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			if problem := s.set(cctx, a, req.Actor.User); problem != "" {
				return map[string]any{"ok": false, "problem": problem}, nil
			}
			return map[string]any{"ok": true}, nil
		},
	})
}

func (s *syncthingAddon) path() string { return filepath.Join(s.m.cfg.StateDir, "syncthing.json") }

func (s *syncthingAddon) load() syncthingRecord {
	var r syncthingRecord
	if b, err := os.ReadFile(s.path()); err == nil {
		json.Unmarshal(b, &r)
	}
	return r
}

func (s *syncthingAddon) save(r syncthingRecord) error {
	b, _ := json.MarshalIndent(r, "", "  ")
	return installFile(s.path(), b, 0o600)
}

// configXML is Syncthing's own settings, where its key is.
func (s *syncthingAddon) configXML() string {
	return filepath.Join(s.m.dataDir(s.app), "config", "config.xml")
}

func (s *syncthingAddon) client() *syncthing.Client { return syncthing.New(s.m.url(s.app)) }

func syncthingProblem(err error) string {
	switch {
	case errors.Is(err, syncthing.ErrNotAnswering):
		return "Syncthing is not answering; it may still be starting"
	case errors.Is(err, syncthing.ErrRefused):
		return "Syncthing refused its own key; it may have been changed -- try again in a moment"
	}
	return err.Error()
}

/* set sets the password, and records it; the firewall follows. "" when
 * done, or the problem. */
func (s *syncthingAddon) set(ctx context.Context, a appAccount, by string) string {
	key, err := syncthing.APIKey(s.configXML())
	if err != nil {
		return syncthingProblem(err)
	}
	if problem := s.m.listener(s.app, s.app.WebPort()); problem != "" {
		return problem
	}
	/* The page opens beyond this machine only now, with its password: until
	 * then it listens on 127.0.0.1 alone (review, 1.109.0), which the
	 * recipe's empty STGUIADDRESS leaves as Syncthing's default. */
	if err := s.client().SetPassword(ctx, key, a.User, a.Password, "0.0.0.0:"+strconv.Itoa(s.app.WebPort())); err != nil {
		return syncthingProblem(err)
	}
	s.mu.Lock()
	was := s.load().SetUp
	err = s.save(syncthingRecord{SetUp: true, User: a.User, By: by, At: time.Now().UTC()})
	s.mu.Unlock()
	if err != nil {
		return "the password was set, and could not be recorded: " + err.Error()
	}
	s.m.cfg.Logger.Printf("apps: set Syncthing's web page to %s and a new password, by %s", a.User, by)
	if !was && s.m.cfg.Gate != nil {
		s.m.cfg.Gate.Changed(ctx, "Syncthing has a password, so its ports open", by)
	}
	return ""
}

/* installStep is the install's last step: the password chosen with it,
 * set once Syncthing has started and written its key. */
func (s *syncthingAddon) installStep(acct *appAccount, by string) (*appStep, string) {
	if acct == nil {
		return nil, "choose a name and password for Syncthing's web page"
	}
	a := *acct
	return &appStep{text: "Setting the password of Syncthing's web page", run: func(ctx context.Context) (string, string) {
		deadline := time.Now().Add(s.wait)
		problem := ""
		for {
			cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			problem = s.set(cctx, a, by)
			cancel()
			if problem == "" {
				return "set for " + a.User, ""
			}
			if time.Now().After(deadline) || ctx.Err() != nil {
				break
			}
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
		return "", problem + "; Syncthing is installed with its ports shut -- set its password on the Self-hosted page"
	}}, ""
}

func (s *syncthingAddon) ready() bool { return s.load().SetUp }

/* info reads the web page's settings with Syncthing's key: a password
 * taken off in Syncthing itself shuts its ports again. */
func (s *syncthingAddon) info(ctx context.Context) map[string]any {
	r := s.load()
	out := map[string]any{"set_up": r.SetUp}
	if r.User != "" {
		out["user"] = r.User
	}
	key, err := syncthing.APIKey(s.configXML())
	if err != nil {
		out["answering"], out["problem"] = false, syncthingProblem(err)
		return out
	}
	g, err := s.client().ReadGUI(ctx, key)
	if err != nil {
		out["answering"], out["problem"] = false, syncthingProblem(err)
		return out
	}
	out["answering"], out["user"] = true, g.User
	if r.SetUp && g.Password == "" {
		s.mu.Lock()
		r = s.load()
		r.SetUp = false
		err := s.save(r)
		s.mu.Unlock()
		if err == nil {
			s.m.cfg.Logger.Printf("apps: Syncthing's web page has no password now; its ports are shut until it has")
			if s.m.cfg.Gate != nil {
				s.m.cfg.Gate.Changed(ctx, "Syncthing has no password, so its ports shut", "")
			}
		}
		out["set_up"] = false
	}
	return out
}

func (s *syncthingAddon) effect(ctx context.Context) string { return "" }

func (s *syncthingAddon) purge(ctx context.Context) (string, error) {
	s.mu.Lock()
	err := os.Remove(s.path())
	s.mu.Unlock()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return "that Syncthing's password was set", nil
}
