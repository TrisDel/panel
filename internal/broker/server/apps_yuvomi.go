package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"panel/internal/apps"
	"panel/internal/houseclock"
)

/* Yuvomi's add-on (1.231.0; the operator's answers of 23 December):
 * its first administrator, a name and a password typed in the panel at
 * install. Unlike TREK, Yuvomi takes it over its own setup call --
 * POST /api/v1/auth/setup, open until it has an account -- so nothing is
 * written to disk: the panel waits for Yuvomi to answer, makes the
 * account with that call, and opens its port only then. Until then its
 * setup page would be anybody's on the network. The panel keeps only the
 * name, and that it was set. The house's time zone goes with it, as
 * Yuvomi's household zone. */

// yuvomiRecord is what the panel keeps of Yuvomi: yuvomi.json.
type yuvomiRecord struct {
	SetUp bool      `json:"set_up"`
	User  string    `json:"user,omitempty"`
	By    string    `json:"by,omitempty"`
	At    time.Time `json:"at,omitzero"`
}

type yuvomiAddon struct {
	m   *appsModule
	app apps.App
	// wait is how long an install waits for Yuvomi's first start.
	wait time.Duration
	// zone is the house's time zone, given to Yuvomi; a test's otherwise.
	zone func() string
	mu   sync.Mutex
}

func newYuvomiAddon(m *appsModule) *yuvomiAddon {
	a, _ := apps.Get("yuvomi")
	return &yuvomiAddon{m: m, app: a, wait: 5 * time.Minute, zone: houseclock.Name}
}

func (y *yuvomiAddon) path() string { return filepath.Join(y.m.cfg.StateDir, "yuvomi.json") }

func (y *yuvomiAddon) load() yuvomiRecord {
	var r yuvomiRecord
	if b, err := os.ReadFile(y.path()); err == nil {
		json.Unmarshal(b, &r)
	}
	return r
}

func (y *yuvomiAddon) save(r yuvomiRecord) error {
	b, _ := json.MarshalIndent(r, "", "  ")
	return installFile(y.path(), b, 0o600)
}

// Yuvomi's own rule for a username.
var yuvomiUserRE = regexp.MustCompile(`^[A-Za-z0-9._-]{3,64}$`)

/* yuvomiAccountProblem is why Yuvomi would not take a name, or "": its
 * rule, 3 to 64 letters, digits, dots, hyphens and underscores, checked
 * here so the one setup call is not spent on one it refuses. The
 * password is held to the panel's ten characters (appAccount.check),
 * past Yuvomi's eight. */
func yuvomiAccountProblem(user string) string {
	if !yuvomiUserRE.MatchString(user) {
		return "Yuvomi wants a name of 3 to 64 letters, digits, dots, hyphens or underscores, with no spaces"
	}
	return ""
}

/* installStep is the install's last step: it waits for Yuvomi to answer,
 * then makes its first administrator with Yuvomi's setup call. */
func (y *yuvomiAddon) installStep(acct *appAccount, by string) (*appStep, string) {
	if acct == nil {
		return nil, "type a name and a password for Yuvomi's first administrator"
	}
	a := *acct
	if p := yuvomiAccountProblem(a.User); p != "" {
		return nil, p
	}
	return &appStep{text: "Making Yuvomi's first administrator", run: func(ctx context.Context) (string, string) {
		deadline := time.Now().Add(y.wait)
		for !y.m.health(ctx, y.app) {
			if time.Now().After(deadline) || ctx.Err() != nil {
				return "", "Yuvomi did not answer within " + y.wait.String() + "; it is installed with its port shut. " +
					"Its first start may still be going on: remove it and install it again in a while"
			}
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
			}
		}
		// One call, not a loop: every refusal counts against Yuvomi's sign-in limit.
		if problem := y.setup(ctx, a, y.zone()); problem != "" {
			return "", problem
		}
		y.mu.Lock()
		err := y.save(yuvomiRecord{SetUp: true, User: a.User, By: by, At: time.Now().UTC()})
		y.mu.Unlock()
		if err != nil {
			return "", "Yuvomi has its administrator, and it could not be recorded: " + err.Error()
		}
		y.m.cfg.Logger.Printf("apps: Yuvomi's first administrator is %s, by %s", a.User, by)
		if y.m.cfg.Gate != nil {
			y.m.cfg.Gate.Changed(ctx, "Yuvomi has its first administrator, so its port opens", by)
		}
		return a.User + "; they add the rest of the family in Yuvomi", ""
	}}, ""
}

/* setup makes the first administrator: "" when Yuvomi made it. The zone
 * is left out when Yuvomi doesn't know it, as its own setup page does. */
func (y *yuvomiAddon) setup(ctx context.Context, a appAccount, zone string) string {
	body := map[string]string{"username": a.User, "display_name": a.User, "password": a.Password}
	if zone != "" && !houseclock.IsUTC(zone) {
		body["timezone"] = zone
	}
	code, answer := y.post(ctx, body)
	if code == http.StatusBadRequest && answer.Reason == "invalid_timezone" {
		delete(body, "timezone")
		code, answer = y.post(ctx, body)
	}
	switch {
	case code == http.StatusCreated || (code >= 200 && code < 300):
		return ""
	case code == http.StatusForbidden || code == http.StatusNotFound:
		return "Yuvomi started and already has an administrator, made another way (its log says how: journalctl -u " +
			y.app.Unit() + "). Its port stays shut; remove Yuvomi with its data and install it again"
	case code == http.StatusBadRequest && answer.Error != "":
		return "Yuvomi did not take that name and password: " + answer.Error
	case code == http.StatusTooManyRequests:
		return "Yuvomi refused for now, after too many tries. Remove it with its data and install it again in a quarter of an hour"
	case code == 0:
		return "Yuvomi could not be reached to make its administrator. Its port stays shut; remove it with its data and install it again"
	}
	return "Yuvomi answered " + http.StatusText(code) + " when its administrator was made. Its port stays shut; " +
		"remove it with its data and install it again"
}

type yuvomiAnswer struct {
	Error  string `json:"error"`
	Reason string `json:"reason"`
}

func (y *yuvomiAddon) post(ctx context.Context, body map[string]string) (int, yuvomiAnswer) {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, y.m.url(y.app)+"/api/v1/auth/setup", bytes.NewReader(b))
	if err != nil {
		return 0, yuvomiAnswer{}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := y.m.http.Do(req)
	if err != nil {
		return 0, yuvomiAnswer{}
	}
	defer resp.Body.Close()
	var ans yuvomiAnswer
	json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&ans)
	if len(ans.Error) > 200 {
		ans.Error = ans.Error[:200]
	}
	ans.Error = strings.TrimRight(ans.Error, ".")
	return resp.StatusCode, ans
}

func (y *yuvomiAddon) ready() bool { return y.load().SetUp }

func (y *yuvomiAddon) info(ctx context.Context) map[string]any {
	r := y.load()
	out := map[string]any{"set_up": r.SetUp}
	if r.User != "" {
		out["user"] = r.User
	}
	return out
}

func (y *yuvomiAddon) effect(ctx context.Context) string { return "" }

func (y *yuvomiAddon) purge(ctx context.Context) (string, error) {
	y.mu.Lock()
	err := os.Remove(y.path())
	y.mu.Unlock()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return "Yuvomi's first administrator's name", nil
}
