package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"panel/internal/events"
	"panel/internal/httpx"
)

// heartbeatInterval is how often a comment frame is written to keep the
// connection alive through relayd and any intervening idle timeout.
const heartbeatInterval = 15 * time.Second

// handleEvents is the single multiplexed Server-Sent Events stream.
//
// One connection carries every channel a session watches. Browsers cap
// concurrent HTTP/1.1 connections per origin at around six, and relayd does not
// offer HTTP/2, so opening one stream per module would exhaust that budget
// after a handful of modules.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	grants := httpx.Grants(ctx)

	if _, ok := w.(http.Flusher); !ok {
		httpx.Fail(w, http.StatusInternalServerError, "internal", "This server cannot stream events.")
		return
	}

	requested := parseChannels(r.URL.Query().Get("ch"))
	if len(requested) == 0 {
		httpx.FailHint(w, http.StatusBadRequest, "no_channels",
			"Name at least one channel to watch.",
			"Try /api/events?ch=core.heartbeat")
		return
	}

	allowed := make([]string, 0, len(requested))
	var refused []string
	for _, name := range requested {
		def, known := s.cfg.Hub.Lookup(name)
		if !known {
			refused = append(refused, name+" (no such channel)")
			continue
		}
		if !grants.Can(def.Perm) {
			refused = append(refused, name+" (needs "+def.Perm+")")
			continue
		}
		allowed = append(allowed, name)
	}
	if len(allowed) == 0 {
		httpx.FailHint(w, http.StatusForbidden, "no_channels",
			"None of those channels are available to you.",
			strings.Join(refused, ", "))
		return
	}

	sub, err := s.cfg.Hub.Subscribe(allowed)
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "subscribe_failed", err.Error())
		return
	}
	defer sub.Close()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	// Belt and braces for any buffering proxy placed in front later.
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	/* Every write with a deadline, and the stream ended when one fails
	 * (1.188.1). The server's WriteTimeout is 0 for this stream's sake, and
	 * errors were not looked at: a browser that took nothing more -- gone,
	 * or acknowledging and never reading -- left this goroutine blocked in
	 * a write, its queue of events held, for as long as the kernel kept the
	 * connection. A heartbeat goes every heartbeatInterval, so a write that
	 * cannot finish in that and ten seconds more is not going to. (A peer
	 * that stops acknowledging altogether is the listener's to end:
	 * httpx.DeadPeers.) */
	rc := http.NewResponseController(w)
	deadline := func() { _ = rc.SetWriteDeadline(time.Now().Add(heartbeatInterval + 10*time.Second)) }
	sent := func() bool { return rc.Flush() == nil }

	// Tell the client what it actually got, so the UI can explain a partial
	// subscription rather than silently showing empty panels.
	deadline()
	writeEvent(w, 0, "ready", map[string]any{
		"subscribed": allowed,
		"refused":    refused,
		"heartbeat":  int(heartbeatInterval.Seconds()),
	})
	// A retry hint shortens the browser's default reconnect backoff.
	fmt.Fprint(w, "retry: 3000\n\n")
	if !sent() {
		return
	}

	// Last-Event-ID resume: replay anything retained since the client's last
	// seen id before switching to the live stream.
	if since := lastEventID(r); since > 0 {
		deadline()
		for _, e := range sub.Replay(since) {
			writeEvent(w, e.ID, e.Channel, e)
		}
		if !sent() {
			return
		}
	}

	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return

		case <-s.shutdown:
			// The process is going away. Say so rather than dropping the
			// connection: the browser reconnects on a bare close and would
			// spend the shutdown retrying against a dying server.
			deadline()
			writeEvent(w, 0, "closed", map[string]any{"reason": "server shutting down"})
			sent()
			return

		case <-sub.Done():
			deadline()
			writeEvent(w, 0, "closed", map[string]any{"reason": sub.Reason()})
			sent()
			return

		case e, open := <-sub.Events():
			if !open {
				return
			}
			deadline()
			if gaps := sub.TakeGaps(); gaps != nil {
				writeEvent(w, 0, "gap", gaps)
			}
			writeEvent(w, e.ID, e.Channel, e)
			if !sent() {
				return
			}

		case <-ticker.C:
			// A comment frame is not delivered to EventSource handlers but
			// does keep the socket and any intermediary awake.
			deadline()
			fmt.Fprint(w, ": ping\n\n")
			if !sent() {
				return
			}
		}
	}
}

func writeEvent(w http.ResponseWriter, id uint64, name string, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		return
	}
	if id > 0 {
		fmt.Fprintf(w, "id: %d\n", id)
	}
	fmt.Fprintf(w, "event: %s\n", name)
	// SSE frames are line oriented; a payload containing a newline would end
	// the frame early. JSON escapes newlines, but be explicit about the rule.
	for _, line := range strings.Split(string(body), "\n") {
		fmt.Fprintf(w, "data: %s\n", line)
	}
	fmt.Fprint(w, "\n")
}

func parseChannels(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	seen := map[string]bool{}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

func lastEventID(r *http.Request) uint64 {
	raw := r.Header.Get("Last-Event-ID")
	if raw == "" {
		raw = r.URL.Query().Get("since")
	}
	n, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// CoreChannels are the channels the core itself owns.
var CoreChannels = []events.Channel{
	{
		Name:     "core.heartbeat",
		Perm:     "core.event.subscribe",
		Desc:     "Server clock and stream health, published every few seconds.",
		Delivery: events.Lossy,
		Replay:   16,
	},
	{
		/* A module was enabled or disabled (1.92.0), so every open page
		 * rebuilds its menu rather than offering a page that is gone or
		 * missing one that has arrived. */
		Name:     "core.modules",
		Perm:     "core.module.read",
		Desc:     "A module was enabled or disabled.",
		Delivery: events.Lossy,
		Replay:   1,
	},
	{
		Name:     "core.audit",
		Perm:     "core.audit.read",
		Desc:     "Audit records as they are written.",
		Delivery: events.Lossless,
		Replay:   200,
	},
	{
		/* The Panels page (1.101.0): a panel found, paired, revoked, or
		 * with new facts. The page asks again for the list. */
		Name:     "core.fleet",
		Perm:     "core.fleet.read",
		Desc:     "The Panels page: a panel found, paired, revoked, or with new facts.",
		Delivery: events.Lossy,
		Replay:   0,
	},
	{
		/* A change waiting to be confirmed began, was kept, rolled back
		 * or ran out (1.130.2, pending.go). Nothing in it: each client
		 * asks /api/pending again for what it may see. */
		Name:     pendingChannel,
		Perm:     "core.event.subscribe",
		Desc:     "A change waiting to be confirmed began, ended, or ran out; ask /api/pending again.",
		Delivery: events.Lossy,
		Replay:   0,
	},
}
