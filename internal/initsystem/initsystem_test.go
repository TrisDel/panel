package initsystem

import (
	"os"
	"path/filepath"
	"testing"
)

func withMarker(t *testing.T, path string) string {
	t.Helper()
	root := t.TempDir()
	if path != "" {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestDetectReadsTheRunningInit(t *testing.T) {
	cases := []struct {
		name, marker string
		want         Kind
	}{
		{"systemd is up", "run/systemd/system/.keep", Systemd},
		// OpenRC running is no longer recognised (1.145.10): no command, said so.
		{"openrc is up", "run/openrc/softlevel", Unknown},
		{"neither", "", Unknown},
	}
	for _, c := range cases {
		if got := Detect(withMarker(t, c.marker)); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

/* The marker is about what is RUNNING, not what is installed.
 *
 * A Debian root with every systemd package on disk, entered by chroot or
 * run by something else, must not report systemd -- the panel would then
 * hand `systemctl` to a machine where nothing answers it. /usr/bin/systemctl
 * existing is not the question.
 */
func TestInstalledButNotRunningIsNotDetected(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"usr/bin/systemctl", "lib/systemd/systemd", "etc/init.d/panel"} {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got := Detect(root); got != Unknown {
		t.Errorf("got %q from a root where nothing is running", got)
	}
}

func TestRestartCmdPerInit(t *testing.T) {
	if got := RestartCmd(Systemd, "dnsmasq"); len(got) != 3 ||
		got[0] != "systemctl" || got[1] != "restart" || got[2] != "dnsmasq" {
		t.Errorf("systemd: %v", got)
	}
}

/* Unknown must return nothing, not a guess.
 *
 * A wrong command fails at the one moment it is needed -- after an
 * upgrade has already replaced the binaries, when the panel is trying to
 * restart into the new version. A caller with no command
 * can say so; a caller with a wrong one cannot tell.
 */
func TestUnknownReturnsNoCommandRatherThanAGuess(t *testing.T) {
	if got := RestartCmd(Unknown, "panel"); got != nil {
		t.Errorf("got %v, want nil", got)
	}
}
