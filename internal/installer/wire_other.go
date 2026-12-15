//go:build !linux

package installer

import (
	"errors"
	"net"
)

func peerCred(*net.UnixConn) (int32, uint32, error) {
	return 0, 0, errors.New("the installer is Linux only")
}
