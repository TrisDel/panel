package server

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every module must put the caller's address on the actor it sends the broker.
//
// The lockout checks predict whether a candidate would still admit *this*
// caller. An actor without an address makes them answer "nothing can be
// predicted", which is uncertainty, and uncertainty is allowed through -- so
// the one protection standing between a mistake and a machine off the network
// switches itself off silently. That shipped in 0.33.1 for the interface
// editor: the form offered Review and apply having predicted nothing.
//
// Checked here rather than in each module because the failure is invisible at
// the call site: everything compiles, the verb runs, and the answer is merely
// useless.
func TestEveryModuleSendsTheCallersAddress(t *testing.T) {
	mains, err := filepath.Glob("../../../cmd/panel-mod-*/main.go")
	if err != nil || len(mains) == 0 {
		t.Fatalf("no module mains found: %v", err)
	}

	actorOf := regexp.MustCompile(`(?s)func actorOf\(.*?\n}`)
	for _, path := range mains {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		/* A module that never calls the broker has no actor to build.
		 *
		 * panel-mod-dns-linux is the first of those: it signals dnsmasq
		 * and reads /proc, neither of which needs privilege, so it holds
		 * no broker client at all. Requiring actorOf of it would mean
		 * writing an unused function to satisfy a test, which is how a
		 * test stops describing anything.
		 *
		 * Keyed on holding a broker client rather than on a list of
		 * module names: a list would need editing every time a module is
		 * added, and the edit that matters -- a module gaining broker
		 * calls -- is exactly the one somebody would forget. This way the
		 * requirement arrives with the client.
		 */
		if !strings.Contains(string(body), "broker.NewClient") {
			continue
		}

		fn := actorOf.FindString(string(body))
		if fn == "" {
			t.Errorf("%s calls the broker but has no actorOf", path)
			continue
		}
		if !strings.Contains(fn, "RemoteAddr:") {
			t.Errorf("%s builds an actor with no RemoteAddr, so any lockout check it "+
				"reaches cannot predict anything", path)
		}
		if !strings.Contains(fn, "X-Panel-Remote") {
			t.Errorf("%s does not read X-Panel-Remote, which is where the API puts it", path)
		}
	}
}
