package jellyfin_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"panel/internal/jellyfin"
	"panel/internal/jellyfin/jellyfintest"
)

func TestConnectMakesAKeyAndKeepsNoSignIn(t *testing.T) {
	jf := jellyfintest.New()
	defer jf.Close()
	c := jellyfin.New(jf.URL, "panel-test-device", "1.108.0")
	ctx := context.Background()

	if _, err := c.Connect(ctx, "admin", "wrong", "Panel"); err == nil || !strings.Contains(err.Error(), "did not accept") {
		t.Errorf("a wrong password: %v", err)
	}
	if _, err := c.Connect(ctx, "kid", "pw", "Panel"); err == nil || !strings.Contains(err.Error(), "not an administrator") {
		t.Errorf("a viewer: %v", err)
	}
	key, err := c.Connect(ctx, "admin", "secret", "Panel")
	if err != nil || key == "" {
		t.Fatalf("connect: %q %v", key, err)
	}
	jf.Mu.Lock()
	if jf.Keys[key] != "Panel" {
		t.Errorf("the key is not Jellyfin's: %v", jf.Keys)
	}
	if len(jf.Tokens) != 0 {
		t.Errorf("a sign-in was kept: %v", jf.Tokens)
	}
	jf.Mu.Unlock()

	// A second connect makes a second key, and finds the new one.
	key2, err := c.Connect(ctx, "admin", "secret", "Panel")
	if err != nil || key2 == key {
		t.Errorf("a second connect: %q %v", key2, err)
	}
	if err := c.Revoke(ctx, key); err != nil {
		t.Errorf("revoke: %v", err)
	}
	jf.Mu.Lock()
	_, still := jf.Keys[key]
	jf.Mu.Unlock()
	if still {
		t.Error("the revoked key is still there")
	}
}

func TestWhatIsPlayingAndTheCommands(t *testing.T) {
	jf := jellyfintest.New()
	defer jf.Close()
	c := jellyfin.New(jf.URL, "panel-test-device", "1.108.0")
	ctx := context.Background()
	key, err := c.Connect(ctx, "admin", "secret", "Panel")
	if err != nil {
		t.Fatal(err)
	}
	jf.Mu.Lock()
	jf.Sessions = []jellyfintest.Session{
		{ID: "s1", User: "anna", Client: "Jellyfin Android TV", Device: "Living room", DeviceID: "tv",
			Title: "The Sound", Series: "Night Trains", Season: 1, Episode: 4, Kind: "Episode",
			Seconds: 600, Length: 2700, Control: true, Playing: true},
		{ID: "s2", User: "anna", Client: "Jellyfin Web", Device: "Firefox", DeviceID: "ff"},
		{ID: "own", Client: "Panel", DeviceID: "panel-test-device"},
	}
	jf.Mu.Unlock()

	got, err := c.Sessions(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("the panel's own session is shown, or one is missing: %+v", got)
	}
	s := got[0]
	if !s.Playing || s.Title != "The Sound" || s.Subtitle != "Night Trains, S1 E4" || s.Position != 600 ||
		s.Length != 2700 || s.Paused || !s.Control || s.Device != "Living room" {
		t.Errorf("playing: %+v", s)
	}
	if got[1].Playing {
		t.Errorf("idle: %+v", got[1])
	}

	for _, cmd := range []string{"pause", "resume", "stop"} {
		if err := c.Command(ctx, key, "s1", cmd); err != nil {
			t.Errorf("%s: %v", cmd, err)
		}
	}
	if err := c.Command(ctx, key, "s1", "seek"); err == nil {
		t.Error("a command the panel does not send was sent")
	}
	jf.Mu.Lock()
	if strings.Join(jf.Commands, ",") != "s1 Pause,s1 Unpause,s1 Stop" {
		t.Errorf("sent %v", jf.Commands)
	}
	jf.Mu.Unlock()

	if _, err := c.Sessions(ctx, "not-a-key"); !errors.Is(err, jellyfin.ErrRefused) {
		t.Errorf("a wrong key: %v", err)
	}
}

func TestAJellyfinThatIsNotThereSaysSo(t *testing.T) {
	c := jellyfin.New("http://127.0.0.1:1", "d", "v")
	if _, err := c.PublicInfo(context.Background()); !errors.Is(err, jellyfin.ErrNotAnswering) {
		t.Errorf("got %v", err)
	}
	jf := jellyfintest.New()
	defer jf.Close()
	info, err := jellyfin.New(jf.URL, "d", "v").PublicInfo(context.Background())
	if err != nil || info.Version != "12.1.0" || info.StartupWizardCompleted == nil || !*info.StartupWizardCompleted {
		t.Errorf("info: %+v %v", info, err)
	}
}

func TestAJellyfinNotSetUpGetsItsAdministratorFromThePanel(t *testing.T) {
	jf := jellyfintest.New()
	defer jf.Close()
	jf.Mu.Lock()
	jf.Wizard, jf.Users = false, map[string]jellyfintest.User{}
	jf.Mu.Unlock()
	c := jellyfin.New(jf.URL, "d", "v")
	ctx := context.Background()
	if err := c.FirstAdmin(ctx, "anna", "long-pass-phrase"); err != nil {
		t.Fatal(err)
	}
	info, _ := c.PublicInfo(ctx)
	if info.StartupWizardCompleted == nil || !*info.StartupWizardCompleted {
		t.Error("setup is not finished")
	}
	if _, err := c.Connect(ctx, "anna", "long-pass-phrase", "Panel"); err != nil {
		t.Errorf("the new administrator cannot connect: %v", err)
	}
	// Once finished, nobody makes another that way.
	if err := c.FirstAdmin(ctx, "mallory", "x"); err == nil {
		t.Error("setup was done twice")
	}
}

// A redirect is not followed: the password would go with it.
func TestARedirectIsNotFollowed(t *testing.T) {
	elsewhere := jellyfintest.New()
	defer elsewhere.Close()
	redirect := httptest.NewServer(http.RedirectHandler(elsewhere.URL+"/Users/AuthenticateByName", http.StatusTemporaryRedirect))
	defer redirect.Close()
	if _, err := jellyfin.New(redirect.URL, "d", "1").Connect(context.Background(), "admin", "secret", "Panel"); err == nil {
		t.Error("a redirect was followed")
	}
	elsewhere.Mu.Lock()
	defer elsewhere.Mu.Unlock()
	if len(elsewhere.Tokens) != 0 || len(elsewhere.Keys) != 0 {
		t.Error("the redirect's target was signed in to")
	}
}
