package main

import (
	"strings"
	"testing"
)

/* A module whose account is not there is left out, said, and the broker
 * starts (1.147.0): the master makes each module's account, and one it
 * could not make stops that module, not the panel. The web tier's
 * account missing still stops it -- nothing would work. */
func TestAModuleWithNoAccountIsLeftOut(t *testing.T) {
	got, skipped, err := parseCallers([]string{"root:core", "_panel-nosuch-x:net", "0:sys"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Module != "core" || got[1].Module != "sys" {
		t.Errorf("callers %+v", got)
	}
	if len(skipped) != 1 || !strings.Contains(skipped[0], "module net cannot reach the broker") {
		t.Errorf("skipped %v", skipped)
	}
	if _, _, err := parseCallers([]string{"_panel-nosuch-x:core"}); err == nil {
		t.Error("the web tier's account missing was let through")
	}
	if _, _, err := parseCallers([]string{"root:net:/nonexistent/panel-mod-net"}); err == nil {
		t.Error("a binary that is not there was let through")
	}
}
