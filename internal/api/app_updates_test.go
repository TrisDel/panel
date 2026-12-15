package api

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"panel/internal/events"
	"panel/internal/modreg"
	"panel/internal/store"
)

/* App updates in Activity (1.212.0): a newer version said once, however
 * often it is looked at, and an update's way back the day before it
 * goes -- not before. */
func TestAppUpdatesAreSaidOnce(t *testing.T) {
	hub := events.NewHub()
	for _, ch := range CoreChannels {
		hub.Register(ch)
	}
	root := t.TempDir()
	mod := &fakeModule{bodies: map[string]string{}}
	sock := filepath.Join(root, "apps.sock")
	// The module's manifest, on and alone: what it requires is not here.
	raw, _ := os.ReadFile("../../etc/module-apps.json")
	var manifest map[string]any
	json.Unmarshal(raw, &manifest)
	delete(manifest, "requires")
	delete(manifest, "default_off")
	raw, _ = json.Marshal(manifest)
	os.MkdirAll(filepath.Join(root, "apps"), 0o755)
	os.WriteFile(filepath.Join(root, "apps", "module.json"),
		[]byte(strings.Replace(string(raw), "/run/panel/mod/apps.sock", sock, 1)), 0o644)
	mod.serve(t, sock)
	reg := modreg.New(hub, log.New(io.Discard, "", 0))
	if probs := reg.Load(root); len(probs) > 0 {
		t.Fatal(probs)
	}
	reg.Recheck()
	st, _ := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	t.Cleanup(func() { st.Close() })
	srv := New(Config{Store: st, Hub: hub, Modules: reg, Logger: log.New(io.Discard, "", 0), CookieName: "s"})
	ctx := context.Background()

	soon, later := time.Now().Add(20*time.Hour), time.Now().Add(5*24*time.Hour)
	mod.set("/newer", map[string]any{
		"newer": []map[string]any{{"id": "jellyfin", "name": "Jellyfin", "version": "12.1.1", "from": "12.1"}},
		"undo": []map[string]any{
			{"id": "plex", "name": "Plex", "from": "1.43.4", "to": "1.43.5.10300", "until": soon, "bytes": 3200000000},
			{"id": "syncthing", "name": "Syncthing", "from": "2.1.5", "to": "2.1.6", "until": later, "bytes": 1000},
		}})
	srv.appUpdatesTick(ctx)
	srv.appUpdatesTick(ctx)
	ms, _ := st.ListMoments(ctx, 20)
	var said []string
	for _, m := range ms {
		said = append(said, m.Kind+" "+m.Text+" | "+m.Detail)
	}
	got := strings.Join(said, "\n")
	if len(ms) != 2 {
		t.Fatalf("said:\n%s", got)
	}
	for _, want := range []string{
		"appupdate Jellyfin 12.1.1 is out | This panel runs Jellyfin 12.1. panel hasn't tested 12.1.1 yet",
		"appundo Plex's update to 1.43.5.10300 can be undone until " + soon.Local().Format("15:04 on 2 Jan 2006") +
			" | Then panel removes Plex 1.43.4 and the copy of its data from before (3.2 GB).",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("not said: %q\nin:\n%s", want, got)
		}
	}
}
