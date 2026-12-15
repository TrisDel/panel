//go:build !linux

package dnswatch

import (
	"context"
	"errors"
)

// Listen is Linux's: a packet socket.
func Listen(ctx context.Context, names *Names) error {
	return errors.New("reading DNS answers needs Linux's packet sockets")
}
