package main

import (
	"testing"
	"time"

	"panel/internal/linuxnetinfo"
)

// A device quiet for a minute is asked whether it is still there, at most every two minutes (1.199.9).
func TestQuietDevicesAreAsked(t *testing.T) {
	now := time.Date(2026, 10, 27, 7, 0, 0, 0, time.UTC)
	var sent []string
	p := &prober{last: map[string]time.Time{}, now: func() time.Time { return now },
		send: func(addr, iface string) error { sent = append(sent, iface+" "+addr); return nil }}
	facts := []linuxnetinfo.Fact{{Interface: "eth1", Role: linuxnetinfo.Lan}, {Interface: "eth0", Role: linuxnetinfo.Wan}}
	neigh := []linuxnetinfo.Neighbor{
		{Addr: "192.168.1.20", Interface: "eth1", LLAddr: "aa:00:00:00:00:20", State: "STALE", ConfirmedSec: 3600}, // the phone, gone
		{Addr: "fe80::20", Interface: "eth1", LLAddr: "aa:00:00:00:00:20", State: "STALE", ConfirmedSec: 90},
		{Addr: "192.168.1.21", Interface: "eth1", LLAddr: "aa:00:00:00:00:21", State: "STALE", ConfirmedSec: 20},    // just quiet
		{Addr: "192.168.1.22", Interface: "eth1", LLAddr: "aa:00:00:00:00:22", State: "REACHABLE", ConfirmedSec: 5}, // here
		{Addr: "10.0.2.2", Interface: "eth0", LLAddr: "52:55:0a:00:02:02", State: "STALE", ConfirmedSec: 900},       // the uplink's gateway
	}
	p.probe(neigh, facts)
	if len(sent) != 2 || sent[0] != "eth1 192.168.1.20" || sent[1] != "eth1 fe80::20" {
		t.Fatalf("sent: %q", sent)
	}
	sent = nil
	now = now.Add(time.Minute)
	p.probe(neigh, facts)
	if len(sent) != 0 {
		t.Fatalf("asked again within two minutes: %q", sent)
	}
	now = now.Add(time.Minute + time.Second)
	p.probe(neigh[:1], facts)
	if len(sent) != 1 || len(p.last) != 1 {
		t.Fatalf("after two minutes: %q, remembered %d", sent, len(p.last))
	}
}
