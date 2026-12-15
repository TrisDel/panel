package apps

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

/* The apps' AppArmor profile (1.192.1): Jellyfin died at its page on
 * Debian 13, its own signals refused under podman's profile stacked on
 * crun's. */

func TestTheAppsRunUnderThePanelsProfileWhereThereIsOne(t *testing.T) {
	p := UnitParams{Podman: "/usr/bin/podman", DataRoot: DataRoot, Folders: map[string]string{"media": "/srv/media"},
		UID: 990, GID: 990, AppArmor: AppArmorName}
	u, err := Jellyfin.UnitFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(u, " --security-opt=apparmor=panel-app ") || !strings.Contains(u, "\n# panel-apparmor: panel-app "+AppArmorRev+"\n") {
		t.Errorf("the unit:\n%s", u)
	}
	if in, _ := ReadUnit(u); in.AppArmor != AppArmorName || in.AppArmorRev != AppArmorRev {
		t.Errorf("read back: %q %q", in.AppArmor, in.AppArmorRev)
	}
	// None: nothing named, and nothing said.
	p.AppArmor = ""
	u, _ = Jellyfin.UnitFile(p)
	if strings.Contains(u, "apparmor") {
		t.Errorf("a machine without AppArmor:\n%s", u)
	}
	if in, _ := ReadUnit(u); in.AppArmor != "" {
		t.Errorf("read back: %q", in.AppArmor)
	}
	// Only the panel's own.
	p.AppArmor = "unconfined"
	if _, err := Jellyfin.RunArgs(p, "x"); err == nil {
		t.Error("an app run unconfined")
	}
}

func TestTheProfileIsPodmansWithTheStackedLabelAllowed(t *testing.T) {
	for _, want := range []string{
		"profile panel-app flags=(attach_disconnected,mediate_deleted) {",
		"#include <abstractions/base>",
		"signal (send,receive) peer=panel-app,\n",
		"signal (send,receive) peer=panel-app//&{crun,runc,podman},",
		// As the media machine's kernel named it (1.192.2).
		"signal (send,receive) peer={crun,runc,podman}//&panel-app,",
		"signal (receive) set=(int, quit, kill, term) peer={/usr/bin/,/usr/sbin/,}podman,",
		"deny mount,", "deny /sys/kernel/security/** rwklx,", "deny @{PROC}/sysrq-trigger rwklx,",
	} {
		if !strings.Contains(AppArmorProfile, want) {
			t.Errorf("no %q in the profile", want)
		}
	}
	// AppArmor's own parser, where it is: it compiles.
	parser, err := exec.LookPath("apparmor_parser")
	inc := os.Getenv("APPARMOR_INCLUDE") // its tunables and abstractions, unpacked elsewhere
	if inc == "" {
		inc = "/etc/apparmor.d"
	}
	if _, e := os.Stat(filepath.Join(inc, "tunables", "global")); err != nil || e != nil {
		t.Skip("no apparmor_parser and its includes here to compile it with")
	}
	f := filepath.Join(t.TempDir(), "panel-app")
	os.WriteFile(f, []byte(AppArmorProfile), 0o644)
	if out, err := exec.Command(parser, "-Q", "-K", "-I", inc, f).CombinedOutput(); err != nil {
		t.Errorf("apparmor_parser: %v\n%s", err, out)
	}
}

func TestTheProfileIsWrittenAndLoadedWhereAppArmorIsOn(t *testing.T) {
	dir := t.TempDir()
	sys := filepath.Join(dir, "sys")
	file := filepath.Join(dir, "apparmor.d", "panel-app")
	log := filepath.Join(dir, "asked")
	parser := filepath.Join(dir, "apparmor_parser")
	os.WriteFile(parser, []byte("#!/bin/sh\necho \"$*\" >> '"+log+"'\n[ -e '"+dir+"/fail' ] && { echo 'syntax error'; exit 1; }\nexit 0\n"), 0o755)
	ctx := context.Background()

	// Off: nothing written, nothing named.
	if name, err := EnsureAppArmor(ctx, sys, file, parser); name != "" || err != nil {
		t.Fatalf("off: %q %v", name, err)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("written where AppArmor is off")
	}
	os.MkdirAll(filepath.Join(sys, "module/apparmor/parameters"), 0o755)
	os.WriteFile(filepath.Join(sys, "module/apparmor/parameters/enabled"), []byte("Y\n"), 0o644)
	name, err := EnsureAppArmor(ctx, sys, file, parser)
	if name != AppArmorName || err != nil {
		t.Fatalf("on: %q %v", name, err)
	}
	if b, _ := os.ReadFile(file); string(b) != AppArmorProfile {
		t.Error("the profile is not what was written")
	}
	if b, _ := os.ReadFile(log); string(b) != "-r -W "+file+"\n" {
		t.Errorf("asked: %q", b)
	}
	// It does not load: said, and not named.
	os.WriteFile(filepath.Join(dir, "fail"), nil, 0o644)
	if name, err := EnsureAppArmor(ctx, sys, file, parser); name != "" || err == nil || !strings.Contains(err.Error(), "syntax error") {
		t.Errorf("a profile that does not load: %q %v", name, err)
	}
	// No parser.
	if _, err := EnsureAppArmor(ctx, sys, file, filepath.Join(dir, "none")); !errors.Is(err, ErrNoParser) {
		t.Errorf("no parser: %v", err)
	}
	// "N": off.
	os.WriteFile(filepath.Join(sys, "module/apparmor/parameters/enabled"), []byte("N\n"), 0o644)
	if AppArmorOn(sys) {
		t.Error("N read as on")
	}
}
