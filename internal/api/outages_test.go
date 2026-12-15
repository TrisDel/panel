package api

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"panel/internal/outage"
)

/* The outage log (1.190.0): the line's rounds read from the net module,
 * an outage of a minute or more kept once however often the same rounds
 * are read, said on Home's activity, listed for the Status page with the
 * one going on, and given as a file for the provider. */
func TestTheInternetsOutagesAreLogged(t *testing.T) {
	var mu sync.Mutex
	var rounds []outage.Round
	t0 := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	add := func(from time.Time, s string) {
		mu.Lock()
		defer mu.Unlock()
		for i, c := range s {
			up := c != 'x'
			rounds = append(rounds, outage.Round{At: from.Add(time.Duration(i) * 10 * time.Second), Internet: c == 'u', Gateway: &up})
		}
	}
	dir := t.TempDir()
	sock := filepath.Join(dir, "net.sock")
	root := filepath.Join(dir, "mods")
	manifest, err := os.ReadFile("../../etc/module-net.json")
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(root, "net"), 0o755)
	os.WriteFile(filepath.Join(root, "net", "module.json"), []byte(strings.Replace(string(manifest), "/run/panel/mod/net.sock", sock, 1)), 0o644)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/line/rounds" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"rounds": rounds, "every_seconds": 10})
	})}
	go hs.Serve(l)
	t.Cleanup(func() { hs.Close() })
	p := mkTestPanelWith(t, func(c *Config) {
		if probs := c.Modules.Load(root); len(probs) > 0 {
			t.Fatal(probs)
		}
		c.Modules.Recheck()
	})
	ctx := context.Background()

	add(t0, "uuddddddddddddu") // down two minutes, the modem answering
	p.srv.followOutages(ctx)
	p.srv.followOutages(ctx) // the same rounds again
	kept, _ := p.st.ListOutages(ctx, time.Time{})
	if len(kept) != 1 || kept[0].End.Sub(kept[0].Start) != 2*time.Minute {
		t.Fatalf("kept: %+v", kept)
	}
	ms, _ := p.st.ListMoments(ctx, 10)
	said := 0
	for _, m := range ms {
		if m.Kind == "outage" {
			said++
			if m.Text != "The internet was down for 2 minutes" || !strings.Contains(m.Detail, "your modem answered") || m.Link != "m/sys" {
				t.Errorf("the activity line: %+v", m)
			}
		}
	}
	if said != 1 {
		t.Errorf("said %d times on Home's activity", said)
	}

	// Down again now, past a minute: going on, not yet kept.
	now := time.Now().Truncate(time.Second)
	add(now.Add(-80*time.Second), "xxxxxxxxx")
	p.srv.followOutages(ctx)
	code, out := p.c.do("GET", "/api/outages", "")
	list, _ := out["outages"].([]any)
	on, _ := out["ongoing"].(map[string]any)
	if code != 200 || len(list) != 1 || out["watching"] != true || on == nil || on["cause"] != "your modem did not answer either" {
		t.Fatalf("the page's list: %d %v", code, out)
	}
	if first := list[0].(map[string]any); first["length"] != "2 minutes" || first["cut"] != false {
		t.Errorf("the outage listed: %v", first)
	}

	// The file for the provider.
	req := httptest.NewRequest("GET", "/api/outages.csv", nil)
	req.AddCookie(p.c.cookie)
	w := httptest.NewRecorder()
	p.srv.Handler().ServeHTTP(w, req)
	body, _ := io.ReadAll(w.Body)
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/csv") || len(lines) != 2 ||
		lines[0] != "started,ended,minutes,where,note" || !strings.Contains(lines[1], ",2,your modem answered; the line beyond it did not,") {
		t.Errorf("the file: %d %q", w.Code, body)
	}

}

// Lengths as a person says them, to the minute.
func TestOutageLengthsInWords(t *testing.T) {
	for d, want := range map[time.Duration]string{
		50 * time.Second: "a minute", time.Minute: "a minute", 4*time.Minute + 20*time.Second: "4 minutes",
		60 * time.Minute: "1 hour", 65 * time.Minute: "1 hour 5 minutes", 150 * time.Minute: "2 hours 30 minutes",
	} {
		if got := lengthWords(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}
