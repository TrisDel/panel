package dnsmasqconf

import "testing"

/* A path rendered into the file cannot carry a second directive (1.92.1).
 * The broker also owns these two, so this is the renderer holding the line
 * on its own for whoever calls it. */
func TestRenderedPathsCannotCarryADirective(t *testing.T) {
	for _, bad := range []string{
		"/var/db/panel/blocklists\ndhcp-script=/bin/sh",
		"/var/db/panel/blocklists,*.conf\nconf-file=/etc/shadow",
		"relative/path", "/with space", "",
	} {
		c := Default("eth1", "192.168.50.1")
		c.BlocklistDir = bad
		c.LogFacility = bad
		if bad == "" {
			continue // empty leaves the directive out, which is allowed
		}
		probs := c.Validate()
		fields := map[string]bool{}
		for _, p := range probs {
			fields[p.Field] = true
		}
		if !fields["blocklist_dir"] || !fields["log_facility"] {
			t.Errorf("%q was accepted as a path: %v", bad, probs)
		}
	}
	if probs := Default("eth1", "192.168.50.1").Validate(); len(probs) > 0 {
		t.Fatalf("the default does not validate: %v", probs)
	}
}
