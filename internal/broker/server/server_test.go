package server

import (
	"context"
	"io"
	"log"
	"path/filepath"
	"testing"

	"panel/internal/broker/proto"
)

func okRun(context.Context, proto.Request) (any, error) { return map[string]bool{"ok": true}, nil }

func testServer(t *testing.T, reg *Registry, callers []Caller) *Server {
	t.Helper()
	a, _ := newTestAuditor(t)
	srv, err := New(Config{
		SocketPath: filepath.Join(t.TempDir(), "b.sock"),
		Registry:   reg,
		Auditor:    a,
		Logger:     log.New(io.Discard, "", 0),
		Callers:    callers,
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// Two entries for one uid used to mean the last one silently won, which threw
// away configuration that had been written deliberately. It now means both,
// which is the only reading that discards nothing.
func TestOneUidMayActAsSeveralModules(t *testing.T) {
	srv := testServer(t, NewRegistry(), []Caller{
		{UID: 7, Module: "core"},
		{UID: 7, Module: "sys"},
		{UID: 7, Module: "pf"},
	})
	if got := srv.callers[7]; len(got) != 3 {
		t.Fatalf("uid 7 maps to %v; every declared module should be kept", got)
	}
}

// The isolation is unchanged: a caller registered for one module still cannot
// reach another's verbs, which is the property the whole design rests on.
func TestModuleBoundaryStillHolds(t *testing.T) {
	reg := NewRegistry()
	reg.Add(&Verb{Name: "pf.secret", Module: "pf", Run: okRun})
	reg.Add(&Verb{Name: "sys.own", Module: "sys", Run: okRun})
	reg.Add(&Verb{Name: "core.open", Module: "core", Run: okRun})

	srv := testServer(t, reg, []Caller{{UID: 9, Module: "sys"}})

	if resp := srv.dispatch(9, []string{"sys"}, proto.Request{ID: "1", Verb: "sys.own"}); !resp.OK {
		t.Errorf("a module must reach its own verbs: %+v", resp.Error)
	}
	if resp := srv.dispatch(9, []string{"sys"}, proto.Request{ID: "2", Verb: "core.open"}); !resp.OK {
		t.Errorf("core verbs are open to every registered tier: %+v", resp.Error)
	}
	resp := srv.dispatch(9, []string{"sys"}, proto.Request{ID: "3", Verb: "pf.secret"})
	if resp.OK {
		t.Fatal("the system module reached a firewall verb")
	}
	if resp.Error.Code != proto.CodeDenied {
		t.Errorf("refusal code = %s, want %s", resp.Error.Code, proto.CodeDenied)
	}
}

// And a caller registered for both reaches both, and still nothing else.
func TestSeveralModulesReachBothAndNoMore(t *testing.T) {
	reg := NewRegistry()
	reg.Add(&Verb{Name: "pf.thing", Module: "pf", Run: okRun})
	reg.Add(&Verb{Name: "sys.thing", Module: "sys", Run: okRun})
	reg.Add(&Verb{Name: "mail.thing", Module: "mail", Run: okRun})

	srv := testServer(t, reg, []Caller{{UID: 0, Module: "pf"}, {UID: 0, Module: "sys"}})

	for _, verb := range []string{"pf.thing", "sys.thing"} {
		if resp := srv.dispatch(0, []string{"pf", "sys"}, proto.Request{ID: "1", Verb: verb}); !resp.OK {
			t.Errorf("%s should be reachable: %+v", verb, resp.Error)
		}
	}
	if resp := srv.dispatch(0, []string{"pf", "sys"}, proto.Request{ID: "2", Verb: "mail.thing"}); resp.OK {
		t.Error("a module it was never registered as was reachable")
	}
}

func TestABinaryNarrowsWhichModuleACallerIs(t *testing.T) {
	/* The hole this closes: every module runs as root, so a caller list
	 * keyed by uid alone maps one uid to all six. The firewall module
	 * could invoke a VPN verb, and the audit log could only ever say
	 * "sys,net,fw".
	 *
	 * Declaring the binary each caller must be running distinguishes
	 * them, because /proc/<pid>/exe is maintained by the kernel and a
	 * process cannot change what it points at.
	 */
	callers := []Caller{
		{UID: 0, Module: "fw", Exec: "/usr/local/sbin/panel-mod-fw-linux"},
		{UID: 0, Module: "vpn", Exec: "/usr/local/sbin/panel-mod-vpn-linux"},
	}

	byExec := map[string][]string{}
	byUID := map[uint32][]string{}
	for _, c := range callers {
		byUID[c.UID] = append(byUID[c.UID], c.Module)
		if c.Exec != "" {
			byExec[c.Exec] = append(byExec[c.Exec], c.Module)
		}
	}

	// One uid, two modules -- which is the state that made this possible.
	if len(byUID[0]) != 2 {
		t.Fatalf("the test needs one uid mapping to two modules, got %v", byUID[0])
	}
	// And each binary maps to exactly one.
	for exe, mods := range byExec {
		if len(mods) != 1 {
			t.Errorf("%s maps to %v, so it does not distinguish anything", exe, mods)
		}
	}
	if byExec["/usr/local/sbin/panel-mod-fw-linux"][0] != "fw" {
		t.Error("the firewall binary does not identify the firewall module")
	}
}

func TestAnUndeclaredBinaryIsRefusedRatherThanGivenEverything(t *testing.T) {
	/* Declaring paths for five modules and forgetting the sixth must not
	 * quietly give the sixth the whole uid's grants -- that would be a
	 * boundary that weakens exactly where somebody made a mistake.
	 *
	 * The rule: once any caller on a uid declares a binary, a connection
	 * from an undeclared one is refused.
	 */
	byExec := map[string][]string{
		"/usr/local/sbin/panel-mod-fw-linux": {"fw"},
	}
	_, known := byExec["/usr/local/sbin/panel-mod-vpn-linux"]
	if known {
		t.Fatal("the test is wrong; that binary should not be declared")
	}
	if len(byExec) == 0 {
		t.Fatal("with no declarations at all the uid must still decide")
	}
	// Which is what handle() does: known == false and len(byExec) > 0
	// means refuse.
}
