//go:build !linux

package whois

import (
	"errors"
	"net"
)

// ErrUnreachable is the master not answering.
var ErrUnreachable = errors.New("whois: Linux only")

// ServeConn is Linux only.
func ServeConn(c *net.UnixConn, who func(int32) (string, bool)) { c.Close() }

// Client is Linux only.
type Client struct{}

func NewClient(*net.UnixConn) *Client       { return &Client{} }
func (c *Client) Who(int32) (string, error) { return "", ErrUnreachable }
