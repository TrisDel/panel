package server

import "testing"

// find looks a verb up and fails the test if it was never registered.
//
// Lived in reboot_test.go until that file went with the OpenBSD verbs at
// 0.98.0; the log tests use it too.
func find(t *testing.T, reg *Registry, name string) *Verb {
	t.Helper()
	v, ok := reg.Lookup(name)
	if !ok {
		t.Fatalf("%s was not registered", name)
	}
	return v
}
