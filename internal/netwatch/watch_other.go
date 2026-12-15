//go:build !linux

package netwatch

import (
	"context"
	"errors"
)

var errUnsupported = errors.New("netwatch: Linux only")

// Change is one thing that is different now (see netwatch.go).
type Change struct {
	Kind, Iface, Addr, MAC string
	Family, Prefix         int
	Remaining              int
	Up, New, Gone, Added   bool
}

func Watch(ctx context.Context, fn func([]Change)) error          { return errUnsupported }
func WatchConntrack(ctx context.Context, fn func(n int)) error    { return errUnsupported }
func WatchFile(ctx context.Context, path string, fn func()) error { return errUnsupported }
