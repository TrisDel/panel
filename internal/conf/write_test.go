package conf

import (
	"os"
	"path/filepath"
	"testing"
)

/* panel.conf carries more explanation than settings -- it is documentation
 * that happens to be executable. A writer that reformatted it would destroy
 * the reason anybody can understand their own router, so these tests are
 * mostly about what must NOT change.
 */

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "panel.conf")
	if err := os.WriteFile(p, []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
	return p
}

func load(t *testing.T, path string) *Conf {
	t.Helper()
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAnExistingKeyIsReplacedWhereItIs(t *testing.T) {
	p := write(t, `# The uplink.
#
# Stated rather than guessed, because guessing wrong costs the machine.
wan_iface = eth0
lan_iface = eth1

# Something after it.
db = /var/db/panel/panel.db
`)
	if err := load(t, p).SetKeys(map[string]string{"wan_iface": "enp2s0"}); err != nil {
		t.Fatal(err)
	}
	want := `# The uplink.
#
# Stated rather than guessed, because guessing wrong costs the machine.
wan_iface = enp2s0
lan_iface = eth1

# Something after it.
db = /var/db/panel/panel.db
`
	if got := read(t, p); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestAnAbsentKeyIsAppended(t *testing.T) {
	p := write(t, "db = /var/db/panel/panel.db\n")
	if err := load(t, p).SetKeys(map[string]string{"wan_iface": "enp2s0"}); err != nil {
		t.Fatal(err)
	}
	want := "db = /var/db/panel/panel.db\nwan_iface = enp2s0\n"
	if got := read(t, p); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

/* A COMMENTED-OUT KEY IS NOT A KEY.
 *
 * panel.conf documents its defaults as commented examples. Matching those
 * would uncomment a line the operator never set -- a behaviour change that
 * looks like an edit to a comment, which is the worst way for one to
 * arrive.
 */
func TestACommentedKeyIsNotMatched(t *testing.T) {
	p := write(t, `# wan_iface = eth0
# The line above is an example, not a setting.
db = /x
`)
	if err := load(t, p).SetKeys(map[string]string{"wan_iface": "enp2s0"}); err != nil {
		t.Fatal(err)
	}
	want := `# wan_iface = eth0
# The line above is an example, not a setting.
db = /x
wan_iface = enp2s0
`
	if got := read(t, p); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// Leading whitespace is legal in this file and must still be recognised as
// an assignment, or the key gets appended a second time and the file then
// sets it twice.
func TestAnIndentedKeyIsMatched(t *testing.T) {
	p := write(t, "\twan_iface = eth0\n")
	if err := load(t, p).SetKeys(map[string]string{"wan_iface": "enp2s0"}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, p); got != "wan_iface = enp2s0\n" {
		t.Errorf("got %q", got)
	}
}

// A key whose name is a prefix of another must not match it: setting
// `wan_iface` must not touch `wan_iface_backup`.
func TestAPrefixOfAnotherKeyIsNotMatched(t *testing.T) {
	p := write(t, "wan_iface_backup = eth9\n")
	if err := load(t, p).SetKeys(map[string]string{"wan_iface": "enp2s0"}); err != nil {
		t.Fatal(err)
	}
	want := "wan_iface_backup = eth9\nwan_iface = enp2s0\n"
	if got := read(t, p); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Several keys at once, appended in a stable order: two appliances
// configured the same way should produce the same file, so a diff between
// them means something.
func TestSeveralKeysAppendInAStableOrder(t *testing.T) {
	p := write(t, "db = /x\n")
	if err := load(t, p).SetKeys(map[string]string{
		"wan_iface": "enp2s0", "lan_iface": "enp3s0", "lan_addr": "192.168.8.1",
	}); err != nil {
		t.Fatal(err)
	}
	want := "db = /x\nlan_addr = 192.168.8.1\nlan_iface = enp3s0\nwan_iface = enp2s0\n"
	if got := read(t, p); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestTheResultIsReadableByLoad(t *testing.T) {
	p := write(t, "db = /x\n")
	if err := load(t, p).SetKeys(map[string]string{"wan_iface": "enp2s0"}); err != nil {
		t.Fatal(err)
	}
	if got := load(t, p).Str("wan_iface", ""); got != "enp2s0" {
		t.Errorf("reloaded as %q", got)
	}
}

// A file with no trailing newline is a thing an editor can leave behind,
// and appending to it must not join two settings onto one line.
func TestAFileWithNoTrailingNewline(t *testing.T) {
	p := write(t, "db = /x")
	if err := load(t, p).SetKeys(map[string]string{"wan_iface": "enp2s0"}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, p); got != "db = /x\nwan_iface = enp2s0\n" {
		t.Errorf("got %q", got)
	}
}

func TestAnUnusableKeyNameIsRefused(t *testing.T) {
	p := write(t, "db = /x\n")
	for _, bad := range []string{"", "Wan", "wan iface", "wan-iface", "1wan", "wan\niface"} {
		if err := load(t, p).SetKeys(map[string]string{bad: "x"}); err == nil {
			t.Errorf("%q was accepted as a key name", bad)
		}
	}
	if got := read(t, p); got != "db = /x\n" {
		t.Errorf("the file was touched by a refused write: %q", got)
	}
}
