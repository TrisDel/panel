//go:build !linux

package mdnsrelay

import (
	"context"
	"log"
)

// Sides is which interface is home and which the Isolated network.
type Sides func(ctx context.Context) (home, isolated string)

// Run is Linux's only.
func Run(ctx context.Context, sides Sides, logger *log.Logger) { <-ctx.Done() }
