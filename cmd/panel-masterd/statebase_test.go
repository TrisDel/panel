package main

import (
	"os"
	"path/filepath"
	"testing"
)

/* The modules' own directories (1.226.0): the old value every panel.conf
 * still carries is read as the new place, one of the operator's own is
 * kept, and the base is a passage, not a listing. */
func TestWhereTheModulesKeepThings(t *testing.T) {
	for in, want := range map[string]string{
		"":                   "/var/db/panel-mod",
		"/var/db/panel/mod":  "/var/db/panel-mod",
		"/var/db/panel/mod/": "/var/db/panel-mod",
		"/srv/panel-mod":     "/srv/panel-mod",
	} {
		if got := moduleStateBase(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	dir := filepath.Join(t.TempDir(), "panel-mod")
	if err := makePassage(dir); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		t.Fatalf("%v %v", st, err)
	}
}
