package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

func marshal(v any) (json.RawMessage, error) {
	if v == nil {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}

func ctxBackground() context.Context { return context.Background() }

// runTool runs a program with a bounded wait and returns what it printed.
//
// Moved here from sys_verbs.go when that file went with the rest of the
// OpenBSD verbs at 0.98.0: CommitManager runs every check, apply, verify and
// recover command through it, so it is part of the commit machinery rather
// than of any one subject.
func runTool(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			// Returned alongside the error, not instead of it: a tool that
			// refuses something explains why on stderr, and that explanation
			// is the useful part of the answer.
			msg := strings.TrimSpace(string(ee.Stderr))
			return msg, fmt.Errorf("%s: %s", name, msg)
		}
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return string(out), nil
}
