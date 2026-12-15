package relsign

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"testing/fstest"
)

func TestAnIndexSignedByTheKeyIsTakenAndNothingElseIs(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	key, err := Parse(base64.StdEncoding.EncodeToString(pub) + "\n")
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte(`{"version":"1.174.0"}`)
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, msg))
	if err := Verify(key, msg, sig+"\n"); err != nil {
		t.Fatalf("a good signature: %v", err)
	}
	if err := Verify(key, []byte(`{"version":"1.175.0"}`), sig); err == nil || !strings.Contains(err.Error(), "not panel's") {
		t.Fatalf("a changed index: %v", err)
	}
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	if err := Verify(key, msg, base64.StdEncoding.EncodeToString(ed25519.Sign(other, msg))); err == nil {
		t.Fatal("another key's signature was taken")
	}
	for _, bad := range []string{"", "not base64!", base64.StdEncoding.EncodeToString([]byte("short"))} {
		if err := Verify(key, msg, bad); err == nil || !strings.Contains(err.Error(), "not a signature") {
			t.Fatalf("%q: %v", bad, err)
		}
	}
}

func TestAKeyIsThirtyTwoBytesOrNone(t *testing.T) {
	if _, err := Parse("  \n"); !errors.Is(err, ErrNoKey) {
		t.Fatalf("an empty key file: %v", err)
	}
	if _, err := Parse(base64.StdEncoding.EncodeToString(make([]byte, 31))); err == nil || errors.Is(err, ErrNoKey) {
		t.Fatalf("31 bytes: %v", err)
	}
	if _, err := Parse("%%%"); err == nil || errors.Is(err, ErrNoKey) {
		t.Fatalf("not base64: %v", err)
	}
	// This tree's own: none until the build machine writes one, or one that parses.
	if _, err := Key(); err != nil && !errors.Is(err, ErrNoKey) {
		t.Fatalf("release.pub: %v", err)
	}
	// Read from keys/release.pub; none there, none at all.
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	with := fstest.MapFS{"keys/release.pub": {Data: []byte(base64.StdEncoding.EncodeToString(pub) + "\n")}, "keys/README.md": {}}
	if k, err := Parse(embedded(with)); err != nil || !k.Equal(pub) {
		t.Fatalf("keys/release.pub: %v", err)
	}
	if _, err := Parse(embedded(fstest.MapFS{"keys/README.md": {}})); !errors.Is(err, ErrNoKey) {
		t.Fatalf("no keys/release.pub: %v", err)
	}
}

/* A list as scripts/site.mjs makes and signs it (latestIndex, signIndex),
 * with a key as scripts/release-key.mjs writes release.pub: Node's
 * Ed25519 and Go's agree, down to the newline at the end of each file. */
func TestAListSignedAsTheSiteSignsItIsTaken(t *testing.T) {
	key, err := Parse("3CmwX3z4/cGBv67RKap/i3s9N9w1J3TYK0hkrFwGwWg=\n")
	if err != nil {
		t.Fatal(err)
	}
	idx := []byte(`{"version":"1.174.0","files":{"amd64":{"file":"panel-1.174.0-linux-amd64.tar.gz","size":5,"sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}` + "\n")
	sig := "bCSGiP1/rGt6lsHanad61GdLwpMR4xBXOatyWNfkgaX5m0f7mI4K53E1i0fGRcbtII2MtCa2ftMS/uKZybugDQ==\n"
	if err := Verify(key, idx, sig); err != nil {
		t.Fatalf("the site's signature: %v", err)
	}
	if err := Verify(key, idx[:len(idx)-1], sig); err == nil {
		t.Fatal("the list without its last newline was taken")
	}
}
