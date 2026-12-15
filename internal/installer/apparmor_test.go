package installer

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/apps"
)

// No test here reads the machine's AppArmor, nor loads a profile into it.
func init() { defaultSys = "/nonexistent-sys-for-tests" }

/* An app's unit names the panel's AppArmor profile where the machine has
 * AppArmor (1.192.1), the profile loaded first; where it cannot be loaded
 * the app runs as before, and it is said. */
func TestAnAppsUnitNamesThePanelsProfileWhereAppArmorIsOn(t *testing.T) {
	a := testApp(t)
	lib := filepath.Join(testLibrary(t), "Films")
	dir := t.TempDir()
	systemctl := filepath.Join(dir, "systemctl")
	os.WriteFile(systemctl, []byte("#!/bin/sh\n[ \"$1\" = is-active ] && exit 3\nexit 0\n"), 0o755)
	sys := filepath.Join(dir, "sys")
	os.MkdirAll(filepath.Join(sys, "module/apparmor/parameters"), 0o755)
	os.WriteFile(filepath.Join(sys, "module/apparmor/parameters/enabled"), []byte("Y\n"), 0o644)
	parser := filepath.Join(dir, "apparmor_parser")
	os.WriteFile(parser, []byte("#!/bin/sh\n[ -e '"+dir+"/fail' ] && { echo 'no'; exit 1; }\necho \"$*\" > '"+dir+"/loaded'\n"), 0o755)
	profile := filepath.Join(dir, "apparmor.d", "panel-app")
	l := NewLocal(Config{Logger: log.New(io.Discard, "", 0), Apps: AppConfig{
		UnitDir: filepath.Join(dir, "units"), DataRoot: filepath.Join(dir, "apps"),
		Systemctl: systemctl, Account: "nobody", Sys: sys, AppArmorFile: profile, AppArmorParser: parser,
		Lookup: func(id string) (apps.App, bool) { return a, id == a.ID },
	}})
	os.MkdirAll(filepath.Join(dir, "units"), 0o755)
	unit := func() apps.Installed {
		b, _ := os.ReadFile(filepath.Join(dir, "units", a.Unit()))
		in, _ := apps.ReadUnit(string(b))
		return in
	}
	if out, err := l.App(context.Background(), AppRequest{Op: "setup", App: a.ID, Folders: fold(lib)}, nil); err != nil {
		t.Fatalf("%v (%s)", err, out)
	}
	if unit().AppArmor != apps.AppArmorName {
		t.Errorf("the unit does not name the profile: %+v", unit())
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "loaded")); string(b) != "-r -W "+profile+"\n" {
		t.Errorf("loaded with: %q", b)
	}
	// Not loadable: as before, and said.
	os.WriteFile(filepath.Join(dir, "fail"), nil, 0o644)
	out, err := l.App(context.Background(), AppRequest{Op: "setup", App: a.ID, Keep: true}, nil)
	if err != nil || unit().AppArmor != "" || !strings.Contains(out, "not under the panel's AppArmor profile") {
		t.Errorf("a profile that would not load: %v %q %+v", err, out, unit())
	}
}
