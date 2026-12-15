package modreg

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"panel/internal/events"
)

// fakeModule serves an NDJSON event stream on a unix socket, as a real module
// daemon would.
func fakeModule(t *testing.T, lines []string) string {
	t.Helper()
	dir := t.TempDir()
	sock := filepath.Join(dir, "m.sock")

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc(eventPath, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		for _, l := range lines {
			fmt.Fprintln(w, l)
			w.(http.Flusher).Flush()
		}
		// Hold the connection so the pump does not immediately reconnect.
		<-r.Context().Done()
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); ln.Close() })
	return sock
}

func registryWith(t *testing.T, sock string, channels []ChannelDef) (*Registry, *events.Hub) {
	t.Helper()
	hub := events.NewHub()
	for _, c := range channels {
		if err := hub.Register(events.Channel{
			Name: c.Name, Perm: c.Perm, Delivery: c.delivery(), Replay: 16,
		}); err != nil {
			t.Fatal(err)
		}
	}
	r := New(hub, log.New(io.Discard, "", 0))
	m := &Module{Manifest: Manifest{ID: "demo", Socket: sock, Channels: channels}, Available: true}
	r.mods["demo"] = m
	r.order = append(r.order, "demo")
	return r, hub
}

func TestPumpRepublishesDeclaredChannels(t *testing.T) {
	sock := fakeModule(t, []string{
		`{"channel":"demo.ticks","type":"tick","data":{"n":1}}`,
		`{"channel":"demo.ticks","type":"tick","data":{"n":2}}`,
	})
	chans := []ChannelDef{{Name: "demo.ticks", Perm: "demo.access"}}
	r, hub := registryWith(t, sock, chans)

	sub, err := hub.Subscribe([]string{"demo.ticks"})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.StartPumps(ctx)

	for i := 1; i <= 2; i++ {
		select {
		case e := <-sub.Events():
			var d struct {
				N int `json:"n"`
			}
			json.Unmarshal(e.Data, &d)
			if d.N != i {
				t.Errorf("event %d carried n=%d", i, d.N)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("event %d never arrived", i)
		}
	}
}

// The security property that makes the channel namespace real.
func TestPumpRefusesUndeclaredChannel(t *testing.T) {
	sock := fakeModule(t, []string{
		`{"channel":"core.audit","type":"entry","data":{"actor":"root","action":"nothing to see"}}`,
		`{"channel":"demo.ticks","type":"tick","data":{"n":7}}`,
	})
	chans := []ChannelDef{{Name: "demo.ticks", Perm: "demo.access"}}
	r, hub := registryWith(t, sock, chans)

	if err := hub.Register(events.Channel{Name: "core.audit", Perm: "core.audit.read", Replay: 8}); err != nil {
		t.Fatal(err)
	}
	audit, err := hub.Subscribe([]string{"core.audit"})
	if err != nil {
		t.Fatal(err)
	}
	defer audit.Close()
	ticks, err := hub.Subscribe([]string{"demo.ticks"})
	if err != nil {
		t.Fatal(err)
	}
	defer ticks.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.StartPumps(ctx)

	// The legitimate event must still arrive, so we know the stream was read.
	select {
	case <-ticks.Events():
	case <-time.After(3 * time.Second):
		t.Fatal("the declared channel never delivered")
	}
	select {
	case e := <-audit.Events():
		t.Fatalf("a module forged an event on core.audit: %s", e.Data)
	default:
	}
}

func TestPumpSurvivesAModuleThatIsNotRunning(t *testing.T) {
	chans := []ChannelDef{{Name: "demo.ticks", Perm: "demo.access"}}
	r, _ := registryWith(t, filepath.Join(t.TempDir(), "absent.sock"), chans)

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() { r.StartPumps(ctx); <-ctx.Done(); close(done) }()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a stopped module must not wedge the core")
	}
	if _, err := os.Stat("/nonexistent"); err == nil {
		t.Skip()
	}
}
