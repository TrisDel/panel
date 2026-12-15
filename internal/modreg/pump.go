package modreg

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// The path a module serves its event stream on. Paths under "_" are reserved
// for core-to-module traffic and are never proxied from a browser.
const eventPath = "/_events"

// maxEventLine caps one published event. Modules emit small structured
// samples; anything larger is a bug or an attempt to exhaust the core.
const maxEventLine = 256 << 10

// outboundEvent is one line of a module's NDJSON event stream.
type outboundEvent struct {
	Channel string          `json:"channel"`
	Type    string          `json:"type"`
	Data    json.RawMessage `json:"data"`
}

// StartPumps runs one reader per module that declares channels.
//
// A module publishes by streaming newline-delimited JSON from its own socket;
// the core validates each line and republishes it on the hub. Modules never
// touch the hub directly, which is what makes the channel namespace
// enforceable rather than advisory.
func (r *Registry) StartPumps(ctx context.Context) {
	for _, m := range r.List() {
		if len(m.Channels) == 0 {
			continue
		}
		go r.pump(ctx, m)
	}
}

func (r *Registry) pump(ctx context.Context, m *Module) {
	// Only the channels in the manifest. A module that names someone else's
	// channel at runtime is not making a mistake we should absorb quietly.
	allowed := make(map[string]bool, len(m.Channels))
	for _, c := range m.Channels {
		allowed[c.Name] = true
	}

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", m.Socket)
			},
		},
		// No timeout: the response is a long-lived stream.
	}

	backoff := time.Second
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		n, err := r.drain(ctx, client, m, allowed)
		if ctx.Err() != nil {
			return
		}

		if n > 0 {
			// It worked for a while; treat a drop as transient.
			backoff = time.Second
			r.logger.Printf("module %s: event stream ended after %d events: %v", m.ID, n, err)
		} else if backoff <= 2*time.Second {
			// Only log the first few failures, or a stopped module fills the
			// log with one line per second forever.
			r.logger.Printf("module %s: event stream unavailable: %v", m.ID, err)
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// drain holds one connection open and republishes what comes down it.
func (r *Registry) drain(ctx context.Context, client *http.Client, m *Module, allowed map[string]bool) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://module"+eventPath, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/x-ndjson")

	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("module answered %s", resp.Status)
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 8192), maxEventLine)

	count, refused := 0, 0
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var ev outboundEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return count, fmt.Errorf("malformed event: %w", err)
		}
		if !allowed[ev.Channel] {
			// Namespacing is enforced here, not trusted. Publishing to
			// core.audit from a module would otherwise be one line of JSON.
			refused++
			if refused <= 3 {
				r.logger.Printf("module %s: refusing to publish on %q, which it did not declare",
					m.ID, ev.Channel)
			}
			continue
		}
		if err := r.hub.Publish(ev.Channel, ev.Type, ev.Data); err != nil {
			r.logger.Printf("module %s: publish on %s: %v", m.ID, ev.Channel, err)
			continue
		}
		count++
	}
	if err := sc.Err(); err != nil {
		return count, err
	}
	return count, io.EOF
}
