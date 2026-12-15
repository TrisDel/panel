package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"panel/internal/store"
)

// The image's `PermitRootLogin yes` goes back to Debian's default, and a
// file without it is left byte for byte as it was.
func TestTheImagesRootLoginLineIsPutBack(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sshd_config")
	image := "Include /etc/ssh/sshd_config.d/*.conf\n\n#LoginGraceTime 2m\nPermitRootLogin yes\n#StrictModes yes\n"
	os.WriteFile(p, []byte(image), 0o644)
	if err := restoreSSHRootDefault(p); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	if strings.Contains(string(got), "PermitRootLogin yes") {
		t.Fatalf("still permits root:\n%s", got)
	}
	if !strings.Contains(string(got), "#PermitRootLogin prohibit-password") ||
		!strings.Contains(string(got), "#StrictModes yes") {
		t.Errorf("the rest of the file was not kept:\n%s", got)
	}

	stock := "#PermitRootLogin prohibit-password\n# the setting of \"PermitRootLogin prohibit-password\".\n"
	os.WriteFile(p, []byte(stock), 0o600)
	os.Chmod(p, 0o600)
	restoreSSHRootDefault(p)
	if got, _ := os.ReadFile(p); string(got) != stock {
		t.Errorf("a stock file was changed:\n%s", got)
	}
	if info, _ := os.Stat(p); info.Mode().Perm() != 0o600 {
		t.Errorf("the file's mode changed to %o", info.Mode().Perm())
	}
}

// The install plan counts root's keys to say whether ssh survives it.
func TestAuthorizedKeysAreCounted(t *testing.T) {
	p := filepath.Join(t.TempDir(), "authorized_keys")
	if authorizedKeys(p) != 0 {
		t.Error("a missing file has keys")
	}
	os.WriteFile(p, []byte("# a comment\n\nssh-ed25519 AAAA one\n  ssh-rsa AAAA two\n"), 0o600)
	if n := authorizedKeys(p); n != 2 {
		t.Errorf("counted %d keys, want 2", n)
	}
}

/* The way back in for a lost phone (1.152.1): its second factor taken
 * away, and said; one with none is told so. */
func TestTotpRemoveTakesTheSecondFactorAway(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "panel.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	if _, err := st.CreateUser(ctx, "robin", "", "a long password 1", []string{"admin"}); err != nil {
		t.Fatal(err)
	}
	if err := userCmd(ctx, st, []string{"totp-remove", "robin"}); err == nil || !strings.Contains(err.Error(), "no second factor") {
		t.Errorf("one with none: %v", err)
	}
	u, _ := st.ListUsers(ctx)
	st.EnrolTOTP(ctx, u[0].ID, "JBSWY3DPEHPK3PXP")
	if err := userCmd(ctx, st, []string{"totp-remove", "robin"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetUser(ctx, u[0].ID); got.TOTPEnabled {
		t.Error("still on")
	}
}
