package secret

import (
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestPasswordRoundTrip(t *testing.T) {
	const pw = "correct-horse-battery-staple"
	h, err := NewHash(pw)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckPass(pw, h); err != nil {
		t.Fatalf("correct password rejected: %v", err)
	}
	if err := CheckPass(pw+"x", h); err == nil {
		t.Fatal("wrong password accepted")
	}
	if h2, _ := NewHash(pw); h2 == h {
		t.Fatal("two hashes of the same password must differ; the salt is not being used")
	}
}

// An empty password is refused; a short one is not.
//
// The minimum was twelve. Length is the operator's decision -- somebody
// administering their own machine can judge what it is exposed to better than
// a constant here, and a minimum they did not choose is a rule to work around.
//
// Empty stays refused because it is not a short password, it is a field nobody
// filled in. Every way of setting one reads from a pipe or a terminal, both of
// which give an empty string when something failed upstream, and accepting
// that turns a failed read into an account anybody can use.
func TestAnEmptyPasswordIsRefusedAndAShortOneIsNot(t *testing.T) {
	if _, err := NewHash(""); !errors.Is(err, ErrWeakPassword) {
		t.Fatalf(`NewHash(""): expected ErrWeakPassword, got %v`, err)
	}
	// And it says which of the two it is, because "too short" about an empty
	// field sends somebody looking for a length rule that is not there.
	_, err := NewHash("")
	if !strings.Contains(err.Error(), "nothing was supplied") {
		t.Errorf("the message does not distinguish empty from short: %v", err)
	}

	for _, pw := range []string{"a", "panel", "short"} {
		if _, err := NewHash(pw); err != nil {
			t.Errorf("NewHash(%q) was refused: %v", pw, err)
		}
	}

	// And what is set can be checked back, whatever its length.
	h, err := NewHash("panel")
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckPass("panel", h); err != nil {
		t.Errorf("a short password did not verify: %v", err)
	}
	if err := CheckPass("panels", h); err == nil {
		t.Error("the wrong password verified")
	}
}

// PBKDF2 vectors from RFC 6070 (SHA-1 there; these are the SHA-512 equivalents
// widely used for cross-checking implementations).
func TestPBKDF2KnownAnswer(t *testing.T) {
	got := pbkdf2Key([]byte("password"), []byte("salt"), 1, 64, sha512New)
	want := "867f70cf1ade02cff3752599a3a53dc4af34c7a669815ae5d513554e1c8cf252" +
		"c02d470a285a0501bad999bfe943c08f050235d7d68b1da55e63f73b60a57fce"
	if hex.EncodeToString(got) != want {
		t.Errorf("pbkdf2(1 iteration) = %s\nwant %s", hex.EncodeToString(got), want)
	}
}

// TOTP vector from RFC 6238 appendix B, truncated to 6 digits.
func TestTOTPKnownAnswer(t *testing.T) {
	// "12345678901234567890" base32 encoded.
	const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	at := time.Unix(59, 0)
	if !CheckTOTP(secret, "287082", at) {
		t.Error("RFC 6238 vector at t=59 should validate")
	}
	// As an authenticator copies it (1.153.1): with a space, or a dash.
	for _, pasted := range []string{"287 082", " 287-082 ", "287\t082"} {
		if !CheckTOTP(secret, pasted, at) {
			t.Errorf("%q refused", pasted)
		}
	}
	if CheckTOTP(secret, "287 08", at) || CheckTOTP(secret, "2870821", at) {
		t.Error("a code of the wrong length accepted")
	}
	if CheckTOTP(secret, "000000", at) {
		t.Error("a wrong code should not validate")
	}
	// One step either side is tolerated for clock drift; two is not.
	if !CheckTOTP(secret, "287082", at.Add(TOTPStep)) {
		t.Error("one step of drift should be tolerated")
	}
	if CheckTOTP(secret, "287082", at.Add(5*TOTPStep)) {
		t.Error("five steps of drift must not be tolerated")
	}
}

func TestFingerprintIsNotReversible(t *testing.T) {
	tok, err := Token(32)
	if err != nil {
		t.Fatal(err)
	}
	fp := Fingerprint(tok)
	if fp == tok {
		t.Fatal("the stored fingerprint must not equal the bearer token")
	}
	if !EqualConst(fp, Fingerprint(tok)) {
		t.Fatal("fingerprinting must be deterministic")
	}
}
