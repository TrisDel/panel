package server

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
)

func TestOnlyCommentsChangedIsNotFooled(t *testing.T) {
	/* Skipping the confirm window is a shortcut past the mechanism that
	 * gets somebody back in after a locking change. It must therefore
	 * refuse everything that is not genuinely comment-only -- the caller
	 * does not get to assert its own harmlessness, which is exactly the
	 * claim a bug or an attacker would make.
	 */
	const installed = "[Interface]\nAddress = 10.9.0.1/24\nListenPort = 51820\n\n" +
		"[Peer] # laptop\nPublicKey = AAAA\nAllowedIPs = 10.9.0.2/32\n"

	for _, tc := range []struct {
		name string
		next string
		want bool
	}{
		{"a rename, which is a comment", "[Interface]\nAddress = 10.9.0.1/24\nListenPort = 51820\n\n" +
			"[Peer] # Hetzner\nPublicKey = AAAA\nAllowedIPs = 10.9.0.2/32\n", true},
		{"identical", installed, true},
		{"whitespace and blank lines only", "[Interface]\n\nAddress = 10.9.0.1/24\n  ListenPort = 51820\n\n" +
			"[Peer]   # laptop\nPublicKey = AAAA\nAllowedIPs = 10.9.0.2/32\n\n", true},

		{"a changed port", "[Interface]\nAddress = 10.9.0.1/24\nListenPort = 51821\n\n" +
			"[Peer] # laptop\nPublicKey = AAAA\nAllowedIPs = 10.9.0.2/32\n", false},
		{"a changed address", "[Interface]\nAddress = 10.9.9.1/24\nListenPort = 51820\n\n" +
			"[Peer] # laptop\nPublicKey = AAAA\nAllowedIPs = 10.9.0.2/32\n", false},
		{"a new peer", installed + "\n[Peer] # phone\nPublicKey = BBBB\nAllowedIPs = 10.9.0.3/32\n", false},
		{"a removed peer", "[Interface]\nAddress = 10.9.0.1/24\nListenPort = 51820\n", false},
		{"a key changed behind a comment", "[Interface]\nAddress = 10.9.0.1/24\nListenPort = 51820\n\n" +
			"[Peer] # laptop\nPublicKey = ZZZZ\nAllowedIPs = 10.9.0.2/32\n", false},
		{"everything commented out", "# [Interface]\n# Address = 10.9.0.1/24\n", false},
	} {
		dir := t.TempDir()
		conf := filepath.Join(dir, "wg0.conf")
		if err := os.WriteFile(conf, []byte(installed), 0o600); err != nil {
			t.Fatal(err)
		}
		mgr, err := NewCommitManager(CommitConfig{
			Name: "vpn", ConfPath: conf, StateDir: dir,
			Logger: log.New(io.Discard, "", 0),
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := onlyCommentsChanged(mgr, tc.next); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestOnlyCommentsChangedRefusesWhenItCannotTell(t *testing.T) {
	/* Conservative in the direction that matters. A false negative costs
	 * somebody a countdown they did not need; a false positive installs a
	 * locking change with no way back.
	 */
	if onlyCommentsChanged(nil, "anything") {
		t.Error("a nil manager was treated as a comment-only change")
	}

	dir := t.TempDir()
	mgr, err := NewCommitManager(CommitConfig{
		Name: "vpn", ConfPath: filepath.Join(dir, "absent.conf"), StateDir: dir,
		Logger: log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if onlyCommentsChanged(mgr, "[Interface]\nAddress = 10.9.0.1/24\n") {
		t.Error("with nothing installed, a first commit skipped its confirm window")
	}
}

func TestACommentOnlyCommitLeavesNothingPending(t *testing.T) {
	/* The whole point, tested at the level that decides it.
	 *
	 * `Window: 0` does NOT mean "no window" -- CommitWith reads zero as
	 * "use the default" and arms sixty seconds. That is what shipped at
	 * 1.44.2: the comparison worked, the escape hatch did not exist, and
	 * the user was still asked to confirm a rename.
	 */
	dir := t.TempDir()
	conf := filepath.Join(dir, "wg0.conf")
	const installed = "[Interface]\nAddress = 10.9.0.1/24\n\n# laptop\n[Peer]\nPublicKey = AAAA\n"
	if err := os.WriteFile(conf, []byte(installed), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr, err := NewCommitManager(CommitConfig{
		Name: "vpn", ConfPath: conf, StateDir: dir,
		/* wg-quick has no check mode, which is why the real VPN manager
		 * is built this way too -- see the note on the apply handler. */
		NoValidator: true,
		/* `true` as the loader: this test is about what the manager
		 * records, not about wg-quick. A real one would need root and a
		 * kernel interface, neither of which decides the question here. */
		ApplyCmd: []string{"true"},
		Logger:   log.New(io.Discard, "", 0),
	})
	if err != nil {
		t.Fatal(err)
	}

	const renamed = "[Interface]\nAddress = 10.9.0.1/24\n\n# Hetzner\n[Peer]\nPublicKey = AAAA\n"
	if !onlyCommentsChanged(mgr, renamed) {
		t.Fatal("a rename was not recognised as a comment-only change")
	}

	if _, err := mgr.CommitWith(renamed, CommitOpts{
		NoConfirm: true, Actor: "robin", Note: "renamed a device",
	}); err != nil {
		t.Fatalf("the commit failed: %v", err)
	}

	if p := mgr.Pending(); p != nil {
		t.Fatalf("a comment-only change left a commit awaiting confirmation until %v", p.Deadline)
	}

	got, err := os.ReadFile(conf)
	if err != nil || string(got) != renamed {
		t.Fatalf("the rename was not installed: %v", err)
	}
}

func TestAZeroWindowIsStillTheDefaultWindow(t *testing.T) {
	/* Pinning the behaviour that caused the bug, so the next person to
	 * reach for `Window: 0` as a shortcut finds out here rather than from
	 * a user. */
	dir := t.TempDir()
	conf := filepath.Join(dir, "wg0.conf")
	os.WriteFile(conf, []byte("[Interface]\nAddress = 10.9.0.1/24\n"), 0o600)
	mgr, _ := NewCommitManager(CommitConfig{
		Name: "vpn", ConfPath: conf, StateDir: dir,
		/* wg-quick has no check mode, which is why the real VPN manager
		 * is built this way too -- see the note on the apply handler. */
		NoValidator: true,
		/* `true` as the loader: this test is about what the manager
		 * records, not about wg-quick. A real one would need root and a
		 * kernel interface, neither of which decides the question here. */
		ApplyCmd: []string{"true"},
		Logger:   log.New(io.Discard, "", 0),
	})
	if _, err := mgr.CommitWith("[Interface]\nAddress = 10.9.0.2/24\n", CommitOpts{
		Window: 0, Actor: "robin",
	}); err != nil {
		t.Fatal(err)
	}
	if mgr.Pending() == nil {
		t.Error("Window: 0 skipped the confirm window; NoConfirm is no longer needed and this " +
			"test and the flag should both go")
	}
}
