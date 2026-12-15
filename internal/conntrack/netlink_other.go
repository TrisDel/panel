//go:build !linux

package conntrack

import (
	"errors"
	"net/netip"
)

func countTable() (map[netip.Addr]int, error) { return nil, errors.New("netlink is Linux's") }

func dumpTable() ([]string, error) { return nil, errors.New("netlink is Linux's") }

func dumpFlowsTable() ([]Flow, error) { return nil, errors.New("netlink is Linux's") }
