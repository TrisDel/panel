//go:build !linux

package server

import (
	"errors"
	"net"
)

func peerIdentity(*net.UnixConn, bool) (uint32, int32, string, error) {
	return 0, 0, "", errors.New("peer credentials are not available on this platform")
}

// peerUID fails closed on platforms where we cannot identify the caller.
// The broker refuses every connection rather than guessing.
func peerUID(*net.UnixConn) (uint32, error) {
	return 0, errors.New("peer credentials are not available on this platform")
}
