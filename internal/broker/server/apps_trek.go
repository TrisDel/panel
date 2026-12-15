package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"panel/internal/apps"
)

/* TREK's add-on (1.121.0; the operator's answers of 2 October): its first
 * administrator, an email and a password typed in the panel at install.
 * TREK makes it itself, at its first start, from ADMIN_EMAIL and
 * ADMIN_PASSWORD -- given only then, from a root-only file written here
 * before the start and removed once TREK answers (apps.FirstEnv), never in
 * the unit. Until then its port stays shut. TREK asks that administrator
 * for a new password at the first sign-in; the panel keeps only the email,
 * and that it was set. */

// trekRecord is what the panel keeps of TREK: trek.json.
type trekRecord struct {
	SetUp bool      `json:"set_up"`
	Email string    `json:"email,omitempty"`
	By    string    `json:"by,omitempty"`
	At    time.Time `json:"at,omitzero"`
	// Checked is false when TREK's sign-in could not confirm the account.
	Checked bool `json:"checked,omitempty"`
}

type trekAddon struct {
	m   *appsModule
	app apps.App
	// wait is how long an install waits for TREK's first start.
	wait time.Duration
	mu   sync.Mutex
}

func newTrekAddon(m *appsModule) *trekAddon {
	a, _ := apps.Get("trek")
	return &trekAddon{m: m, app: a, wait: 5 * time.Minute}
}

func (t *trekAddon) path() string { return filepath.Join(t.m.cfg.StateDir, "trek.json") }

// envPath is the first-start file, beside the record: the unit reads it there.
func (t *trekAddon) envPath() string { return apps.FirstEnvPath(t.m.cfg.StateDir, t.app.ID) }

func (t *trekAddon) load() trekRecord {
	var r trekRecord
	if b, err := os.ReadFile(t.path()); err == nil {
		json.Unmarshal(b, &r)
	}
	return r
}

func (t *trekAddon) save(r trekRecord) error {
	b, _ := json.MarshalIndent(r, "", "  ")
	return installFile(t.path(), b, 0o600)
}

var trekEmailRE = regexp.MustCompile(`^[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9.-]{1,190}$`)

/* trekAccountProblem is why TREK would not take an email and password,
 * or "": its own rules for a password (eight or more -- the panel's ten --, upper and lower
 * case, a digit and a sign), checked here so a first start is not spent
 * on one it refuses. Not a quote, a backslash or a control character: the
 * file systemd reads them from is written with them quoted. */
func trekAccountProblem(email, password string) string {
	if !trekEmailRE.MatchString(email) || strings.HasPrefix(email, ".") {
		return "that is not an email address TREK takes"
	}
	var upper, lower, digit, sign bool
	for _, r := range password {
		switch {
		case r < 0x20 || r > 0x7e || r == '\'' || r == '"' || r == '\\':
			return "the password may not have quotes, a backslash, or letters outside plain ASCII"
		case r >= 'A' && r <= 'Z':
			upper = true
		case r >= 'a' && r <= 'z':
			lower = true
		case r >= '0' && r <= '9':
			digit = true
		default:
			sign = true
		}
	}
	switch {
	case len(password) < 10 || len(password) > 128:
		return "the password is 10 to 128 characters"
	case !upper || !lower || !digit || !sign:
		return "TREK wants a password with upper and lower case letters, a digit and a sign such as ! or #"
	case strings.Count(password, password[:1]) == len(password):
		return "TREK does not take a password of one character repeated"
	}
	return ""
}

// firstEnv is the file the unit reads at the first start.
func trekFirstEnv(email, password string) []byte {
	return []byte("# The panel's: TREK's first administrator, for its first start only.\n" +
		"ADMIN_EMAIL='" + email + "'\nADMIN_PASSWORD='" + password + "'\n")
}

/* installStep is the install's last step. The file is written now, before
 * the job starts TREK; the step waits for TREK to answer, signs in once to
 * see it took the account, and removes the file. */
func (t *trekAddon) installStep(acct *appAccount, by string) (*appStep, string) {
	if acct == nil {
		return nil, "type an email and a password for TREK's first administrator"
	}
	a := *acct
	if p := trekAccountProblem(a.User, a.Password); p != "" {
		return nil, p
	}
	if err := installFile(t.envPath(), trekFirstEnv(a.User, a.Password), 0o600); err != nil {
		return nil, "TREK's first administrator could not be written down for its first start: " + err.Error()
	}
	return &appStep{text: "Making TREK's first administrator", run: func(ctx context.Context) (string, string) {
		deadline := time.Now().Add(t.wait)
		for !t.m.health(ctx, t.app) {
			if time.Now().After(deadline) || ctx.Err() != nil {
				return "", "TREK did not answer within " + t.wait.String() + "; it is installed with its port shut. " +
					"Its first start may still be going on: look on the Self-hosted page in a while"
			}
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
			}
		}
		/* One sign-in, not a loop: TREK lets an address try ten times in
		 * a quarter of an hour. */
		checked, problem := t.signIn(ctx, a)
		if problem != "" {
			os.Remove(t.envPath())
			return "", problem
		}
		os.Remove(t.envPath())
		t.mu.Lock()
		err := t.save(trekRecord{SetUp: true, Email: a.User, By: by, At: time.Now().UTC(), Checked: checked})
		t.mu.Unlock()
		if err != nil {
			return "", "TREK has its administrator, and it could not be recorded: " + err.Error()
		}
		t.m.cfg.Logger.Printf("apps: TREK's first administrator is %s, by %s", a.User, by)
		if t.m.cfg.Gate != nil {
			t.m.cfg.Gate.Changed(ctx, "TREK has its first administrator, so its port opens", by)
		}
		detail := a.User + "; TREK asks for a new password at the first sign-in"
		if !checked {
			detail += " (TREK's sign-in did not say whether it took it)"
		}
		return detail, ""
	}}, ""
}

/* signIn tries the account once: true when TREK took it; a problem when it
 * said no; false, "" when its answer says neither. */
func (t *trekAddon) signIn(ctx context.Context, a appAccount) (bool, string) {
	body, _ := json.Marshal(map[string]string{"email": a.User, "password": a.Password})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.m.url(t.app)+"/api/auth/login", bytes.NewReader(body))
	if err != nil {
		return false, ""
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.m.http.Do(req)
	if err != nil {
		return false, ""
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return true, ""
	case resp.StatusCode == http.StatusUnauthorized:
		return false, "TREK started and does not take that email and password: it made its first administrator " +
			"another way (its log says how: journalctl -u " + t.app.Unit() + "). Its port stays shut; " +
			"remove TREK with its data and install it again"
	}
	return false, ""
}

func (t *trekAddon) ready() bool { return t.load().SetUp }

func (t *trekAddon) info(ctx context.Context) map[string]any {
	r := t.load()
	out := map[string]any{"set_up": r.SetUp}
	if r.Email != "" {
		out["user"] = r.Email
	}
	return out
}

func (t *trekAddon) effect(ctx context.Context) string { return "" }

func (t *trekAddon) purge(ctx context.Context) (string, error) {
	t.mu.Lock()
	err := os.Remove(t.path())
	t.mu.Unlock()
	os.Remove(t.envPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return "TREK's first administrator's email", nil
}
