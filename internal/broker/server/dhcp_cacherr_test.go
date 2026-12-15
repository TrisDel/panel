package server

import (
	"os/exec"
	"testing"

	"panel/internal/dnsmasqconf"
)

/* cache-rr only where dnsmasq takes it (1.123.0): an older one refuses
 * the whole file over a directive it does not know. */
func TestDnsmasqCachesRRFromItsVersion(t *testing.T) {
	for out, want := range map[string]bool{
		"Dnsmasq version 2.91  Copyright (c) 2000-2025 Simon Kelley\n": true,
		"Dnsmasq version 2.90  Copyright":                              true,
		"Dnsmasq version 2.89  Copyright":                              false,
		"Dnsmasq version 2.9  Copyright":                               false,
		"Dnsmasq version 3.0  Copyright":                               true,
		"Dnsmasq version 2.100":                                        true,
		"something else entirely":                                      false,
		"":                                                             false,
	} {
		if got := dnsmasqAtLeast(out, 2, 90); got != want {
			t.Errorf("%q: %v, want %v", out, got, want)
		}
	}
	if dnsmasqCachesRR("/nonexistent/dnsmasq") {
		t.Error("a dnsmasq that cannot be asked was taken to cache HTTPS lookups")
	}
	// The broker's answer goes into every model, and is not a change to store.
	var c dnsmasqconf.Config
	cfg := DHCPConfig{CacheRR: true, CacheRRKnown: true}
	ownBrokerFields(&c, cfg)
	if !c.CacheRR {
		t.Error("the broker's cache-rr answer did not reach the model")
	}
	cfg.CacheRR = false
	ownBrokerFields(&c, cfg)
	if c.CacheRR {
		t.Error("cache-rr stayed on for a dnsmasq that cannot")
	}
}

/* fast-dns-retry only where dnsmasq takes it (1.126.0), asked of the
 * binary; and in every model the broker renders. */
func TestFastRetryWhereDnsmasqTakesIt(t *testing.T) {
	if dnsmasqTakes("/nonexistent/dnsmasq", "--fast-dns-retry=500") {
		t.Error("a dnsmasq that cannot be asked was taken to retry by itself")
	}
	if bin, err := exec.LookPath("dnsmasq"); err == nil {
		if dnsmasqTakes(bin, "--no-such-option-at-all") {
			t.Error("the check takes an option dnsmasq does not have")
		}
		if out, _ := exec.Command(bin, "--version").Output(); dnsmasqAtLeast(string(out), 2, 91) && !dnsmasqTakes(bin, "--fast-dns-retry=500") {
			t.Error("this dnsmasq (2.91+) takes fast-dns-retry, and the check said no")
		}
	}
	var c dnsmasqconf.Config
	ownBrokerFields(&c, DHCPConfig{FastRetry: true, FastRetryKnown: true})
	if !c.FastRetry {
		t.Error("the broker's fast-dns-retry answer did not reach the model")
	}
	ownBrokerFields(&c, DHCPConfig{})
	if c.FastRetry {
		t.Error("fast-dns-retry stayed on for a dnsmasq that cannot")
	}
}
