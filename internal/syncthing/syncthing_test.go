package syncthing_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"panel/internal/syncthing"
	"panel/internal/syncthing/syncthingtest"
)

func TestThePasswordIsSetWithSyncthingsOwnKey(t *testing.T) {
	f := syncthingtest.New("k3y")
	defer f.Close()
	cfg := filepath.Join(t.TempDir(), "config", "config.xml")
	if _, err := syncthing.APIKey(cfg); !errors.Is(err, syncthing.ErrNoKey) {
		t.Errorf("no config.xml: %v", err)
	}
	syncthingtest.WriteConfig(cfg, "k3y")
	key, err := syncthing.APIKey(cfg)
	if err != nil || key != "k3y" {
		t.Fatalf("key %q %v", key, err)
	}
	c := syncthing.New(f.URL)
	ctx := context.Background()
	if err := c.Health(ctx); err != nil {
		t.Fatal(err)
	}
	if g, _ := c.ReadGUI(ctx, key); g.Address != "127.0.0.1:8384" {
		t.Errorf("before: %+v", g)
	}
	if err := c.SetPassword(ctx, key, "anna", "correct horse", "0.0.0.0:8384"); err != nil {
		t.Fatal(err)
	}
	if !f.Check("correct horse") || f.User != "anna" || f.Address != "0.0.0.0:8384" {
		t.Error("the password and address were not kept")
	}
	if err := c.SetPassword(ctx, "wrong", "anna", "x", ""); !errors.Is(err, syncthing.ErrRefused) {
		t.Errorf("a wrong key: %v", err)
	}
	f.Close()
	if err := c.Health(ctx); !errors.Is(err, syncthing.ErrNotAnswering) {
		t.Errorf("down: %v", err)
	}

	// A redirect is not followed: the key would go with it.
	elsewhere := syncthingtest.New("k3y")
	defer elsewhere.Close()
	redirect := httptest.NewServer(http.RedirectHandler(elsewhere.URL+"/rest/config/gui", http.StatusTemporaryRedirect))
	defer redirect.Close()
	if err := syncthing.New(redirect.URL).SetPassword(ctx, "k3y", "anna", "correct horse", ""); err == nil {
		t.Error("a redirect was followed")
	}
	if elsewhere.Patches != 0 {
		t.Error("the redirect's target was sent the password")
	}
}
