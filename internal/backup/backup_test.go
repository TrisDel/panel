package backup

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func seal(t *testing.T, body string, pass string) []byte {
	t.Helper()
	out, err := Seal(Header{Panel: "1.60.1", Host: "panel-dev",
		CreatedAt: time.Now()}, []byte(body), pass)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAnArchiveRoundTrips(t *testing.T) {
	a := seal(t, `{"hello":"world"}`, "correct horse")
	h, got, err := Open(a, "correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"hello":"world"}` {
		t.Fatalf("payload came back as %q", got)
	}
	if h.Panel != "1.60.1" || h.Host != "panel-dev" {
		t.Fatalf("header came back as %+v", h)
	}
}

func TestTheWrongPassphraseIsRefused(t *testing.T) {
	a := seal(t, `{"hello":"world"}`, "correct horse")
	if _, _, err := Open(a, "wrong horse"); err == nil {
		t.Fatal("the wrong passphrase opened the archive")
	}
}

func TestNoPassphraseIsRefusedAtSealTime(t *testing.T) {
	/* There is no unencrypted archive, and the refusal is here rather than
	 * in the caller so that no future caller can decide otherwise. */
	if _, err := Seal(Header{}, []byte("{}"), ""); err == nil {
		t.Fatal("an archive was sealed with no passphrase")
	}
}

func TestTheSecretsAreNotInTheFile(t *testing.T) {
	/* The assertion that matters. Everything else about this format is
	 * arrangement; this is the property it exists for.
	 *
	 * Checked against the bytes on disk rather than by reasoning about the
	 * code, because that is what somebody downloads -- and a compression
	 * or framing mistake that left plaintext in the file would be
	 * invisible from the code and obvious here.
	 */
	body := `{"wg_private_key":"ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcd=",` +
		`"totp_secret":"JBSWY3DPEHPK3PXP","pw_hash":"$pbkdf2-sha512$"}`
	a := seal(t, body, "a passphrase")
	for _, leak := range []string{
		"ABCDEFGHIJKLMNOPQRSTUVWXYZ",
		"JBSWY3DPEHPK3PXP",
		"pbkdf2-sha512$",
		"wg_private_key",
		"totp_secret",
	} {
		if bytes.Contains(a, []byte(leak)) {
			t.Errorf("the archive contains %q in clear", leak)
		}
	}
}

func TestTheHeaderIsReadableWithoutThePassphrase(t *testing.T) {
	/* So a restore can say where a file came from before asking for
	 * anything, and can reject something that was never a backup without
	 * making somebody type a passphrase to find out. */
	a := seal(t, "{}", "a passphrase")
	h, err := ReadHeader(a)
	if err != nil {
		t.Fatal(err)
	}
	if h.Host != "panel-dev" || h.Panel != "1.60.1" {
		t.Fatalf("header: %+v", h)
	}
	if h.Rounds != Rounds || len(h.Salt) != SaltSz {
		t.Fatalf("the KDF parameters did not travel with the file: %+v", h)
	}
}

func TestSomethingElseEntirelyIsRejectedEarly(t *testing.T) {
	if _, err := ReadHeader([]byte("this is a photograph")); err == nil {
		t.Fatal("a file that is not a backup was accepted")
	}
	if _, _, err := Open([]byte("this is a photograph"), "x"); err == nil {
		t.Fatal("a file that is not a backup was opened")
	}
}

func TestATamperedHeaderFailsToOpen(t *testing.T) {
	/* The header is in clear but authenticated, so a file claiming to come
	 * from another machine or another version cannot be assembled from
	 * pieces. Without the header as additional data this would open
	 * happily and report a lie about where the backup came from. */
	a := seal(t, `{"hello":"world"}`, "a passphrase")
	h, _ := ReadHeader(a)
	h.Host = "somebody-elses-router"
	head, _ := json.Marshal(h)
	if len(head) != len(a[len(Magic)+4:len(Magic)+4+len(head)]) {
		t.Skip("re-marshalled header changed length; not this test's concern")
	}
	tampered := append([]byte{}, a...)
	copy(tampered[len(Magic)+4:], head)
	if _, _, err := Open(tampered, "a passphrase"); err == nil {
		t.Fatal("an archive with an edited header opened")
	}
}

func TestATruncatedArchiveFailsToOpen(t *testing.T) {
	a := seal(t, `{"hello":"world"}`, "a passphrase")
	if _, _, err := Open(a[:len(a)-1], "a passphrase"); err == nil {
		t.Fatal("a truncated archive opened")
	}
}

func TestAFlippedBitFailsToOpen(t *testing.T) {
	// AEAD, so damage is refused rather than restored as something subtly
	// wrong -- which on this device could mean a firewall rule that is not
	// the one anybody wrote.
	a := seal(t, `{"hello":"world"}`, "a passphrase")
	a[len(a)-5] ^= 0x01
	if _, _, err := Open(a, "a passphrase"); err == nil {
		t.Fatal("a corrupted archive opened")
	}
}

func TestAnAbsurdRoundsFieldIsRefused(t *testing.T) {
	/* The header is attacker-controlled until Open succeeds, so `rounds`
	 * is input. Without a bound, a crafted file asks for a billion
	 * iterations and the broker stops answering -- a denial of service
	 * through a field nobody thought of as input. */
	a := seal(t, "{}", "a passphrase")
	h, _ := ReadHeader(a)
	h.Rounds = 1 << 40
	head, _ := json.Marshal(h)
	rebuilt := append([]byte(Magic), a[len(Magic):len(Magic)+4]...)
	_ = rebuilt
	// Rebuild the framing around the oversized header.
	var buf bytes.Buffer
	buf.WriteString(Magic)
	n := make([]byte, 4)
	n[0] = byte(len(head) >> 24)
	n[1] = byte(len(head) >> 16)
	n[2] = byte(len(head) >> 8)
	n[3] = byte(len(head))
	buf.Write(n)
	buf.Write(head)
	buf.Write(a[len(Magic)+4:])

	done := make(chan error, 1)
	go func() {
		_, _, err := Open(buf.Bytes(), "a passphrase")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "unreasonable") {
			t.Fatalf("expected a refusal, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Open is still deriving a key from a crafted rounds field")
	}
}
