//go:build !linux

package netprobe

import (
	"context"
	"time"
)

// ICMP is not built here: every echo is unavailable.
type ICMP struct{}

func (ICMP) Ping(ctx context.Context, addr string) (time.Duration, error) {
	return 0, ErrUnavailable
}
