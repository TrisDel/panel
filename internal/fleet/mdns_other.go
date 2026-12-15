//go:build !linux

package fleet

import (
	"context"
	"errors"
	"net"
)

type udpSocket struct{}

func listen(ctx context.Context, m *MDNS) (*udpSocket, error) {
	return nil, errors.New("mdns: Linux only")
}
func (s *udpSocket) send(b []byte, dst *net.UDPAddr, ifindex int) error { return nil }
func (s *udpSocket) joined() []net.Interface                            { return nil }
func (s *udpSocket) close()                                             {}
