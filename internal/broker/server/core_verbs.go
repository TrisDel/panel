package server

import (
	"context"
	"encoding/json"
	"runtime"
	"time"

	"panel/internal/broker/proto"
)

// RegisterCoreVerbs installs the only verbs that exist before any module is
// packaged. None of them touch the system: they exist so the privileged path
// can be exercised, monitored and audited end to end while the verb table for
// real work is still empty.
func RegisterCoreVerbs(reg *Registry, version string, started time.Time) {
	reg.Add(&Verb{
		Name:    "core.ping",
		Module:  "core",
		Summary: "Round-trip the privileged path without touching the system.",
		Validate: func(args json.RawMessage) error {
			if len(args) == 0 {
				return nil
			}
			var v struct {
				Note string `json:"note"`
			}
			if err := json.Unmarshal(args, &v); err != nil {
				return proto.Errorf(proto.CodeBadArgs, "args must be an object")
			}
			if len(v.Note) > 128 {
				return proto.Errorf(proto.CodeBadArgs, "note must be 128 characters or fewer")
			}
			return nil
		},
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return map[string]any{
				"pong":   true,
				"broker": version,
				"uptime": int64(time.Since(started).Seconds()),
				"os":     runtime.GOOS,
				"actor":  req.Actor.User,
				"served": time.Now().UTC().Format(time.RFC3339),
			}, nil
		},
	})

	reg.Add(&Verb{
		Name:    "core.version",
		Module:  "core",
		Summary: "Report broker version and sandbox state.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return map[string]any{
				"version":   version,
				"os":        runtime.GOOS,
				"sandboxed": sandboxActive,
				"started":   started.UTC().Format(time.RFC3339),
			}, nil
		},
	})

	reg.Add(&Verb{
		Name:    "core.verbs",
		Module:  "core",
		Summary: "List every verb the broker is willing to perform.",
		Run: func(ctx context.Context, req proto.Request) (any, error) {
			return map[string]any{"verbs": reg.List()}, nil
		},
	})
}

// sandboxActive is set by the daemon once pledge/unveil have been applied.
var sandboxActive bool

func MarkSandboxed(v bool) { sandboxActive = v }
