//go:build !linux

package supervise

import (
	"context"
	"os"
)

func waitReadable(ctx context.Context, f *os.File) bool { return ctx.Err() == nil }
