package api

import (
	"context"
	"runtime"
	"time"
)

// PublishHeartbeat keeps a low-rate stream flowing on core.heartbeat.
//
// It exists so the realtime path can be verified before a single module is
// installed: if the tape in the UI is moving, subscription, permission checks,
// fan-out, flushing and reconnect all work.
func (s *Server) PublishHeartbeat(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = 5 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)

			err := s.cfg.Hub.Publish("core.heartbeat", "tick", map[string]any{
				"time":        now.UTC().Format(time.RFC3339),
				"uptime":      int64(time.Since(s.started).Seconds()),
				"subscribers": s.cfg.Hub.SubCount(),
				"goroutines":  goroutines(),
				"heap_kb":     ms.HeapAlloc / 1024,
				"modules":     len(s.cfg.Modules.List()),
			})
			if err != nil {
				s.cfg.Logger.Printf("heartbeat publish: %v", err)
			}
		}
	}
}
