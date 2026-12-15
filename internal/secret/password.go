// Package secret holds the panel's credential primitives: password hashing,
// TOTP, and token generation.
//
// Passwords are hashed with PBKDF2-HMAC-SHA512, implemented on the standard
// library. That was the development fallback while OpenBSD was the target --
// production used bcrypt through crypt_newhash(3) in libc -- and it is the only
// scheme since that platform was removed at 0.98.0.
//
// Verification dispatches on the stored prefix, so a hash in a format this
// build does not produce is refused with ErrUnsupported rather than
// misread.
package secret

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"hash"
	"strconv"
	"strings"
)

var (
	ErrMismatch     = errors.New("secret: password does not match")
	ErrUnsupported  = errors.New("secret: hash format not supported on this platform")
	ErrWeakPassword = errors.New("password is too short")

	/* How short a password may be, which is one character.
	 *
	 * It was twelve. Length is the operator's decision: this panel is run by
	 * somebody administering their own machine, who can judge what it is
	 * exposed to better than a constant here can, and a minimum they did not
	 * choose is a rule to work around rather than a protection.
	 *
	 * Empty is still refused, because an empty password is not a short one --
	 * it is a field nobody filled in. Every way of setting one here reads from
	 * a pipe or a terminal, both of which produce an empty string when
	 * something went wrong upstream, and accepting that would turn a failed
	 * read into an account anybody can use.
	 */
	MinPasswordRunes = 1
)

const (
	pbkdf2Prefix = "$pbkdf2-sha512$"
	pbkdf2Rounds = 210000
	pbkdf2KeyLen = 64
	pbkdf2SaltSz = 16
)

// NewHash hashes a plaintext password using the platform default scheme.
func NewHash(password string) (string, error) {
	if n := len([]rune(password)); n < MinPasswordRunes {
		if n == 0 {
			return "", fmt.Errorf("%w: nothing was supplied", ErrWeakPassword)
		}
		return "", fmt.Errorf("%w: needs at least %d character, got %d",
			ErrWeakPassword, MinPasswordRunes, n)
	}
	return newHashNative(password)
}

// CheckPass verifies password against a stored hash.
func CheckPass(password, stored string) error {
	switch {
	case strings.HasPrefix(stored, pbkdf2Prefix):
		return pbkdf2Check(password, stored)
	default:
		return ErrUnsupported
	}
}

// NeedsRehash reports whether a stored hash uses a weaker scheme than the
// platform default, so it can be upgraded on the next successful login.
func NeedsRehash(stored string) bool { return needsRehashNative(stored) }

func pbkdf2Hash(password string) (string, error) {
	salt := make([]byte, pbkdf2SaltSz)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk := pbkdf2Key([]byte(password), salt, pbkdf2Rounds, pbkdf2KeyLen, sha512.New)
	enc := base64.RawStdEncoding.EncodeToString
	return fmt.Sprintf("%s%d$%s$%s", pbkdf2Prefix, pbkdf2Rounds, enc(salt), enc(dk)), nil
}

func pbkdf2Check(password, stored string) error {
	body := strings.TrimPrefix(stored, pbkdf2Prefix)
	parts := strings.Split(body, "$")
	if len(parts) != 3 {
		return ErrUnsupported
	}
	rounds, err := strconv.Atoi(parts[0])
	if err != nil || rounds < 1000 {
		return ErrUnsupported
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[1])
	if err != nil {
		return ErrUnsupported
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return ErrUnsupported
	}
	got := pbkdf2Key([]byte(password), salt, rounds, len(want), sha512.New)
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return ErrMismatch
	}
	return nil
}

// PBKDF2 is RFC 8018 PBKDF2, for other callers than passwords (the fleet's
// pairing code, 1.101.0).
func PBKDF2(password, salt []byte, iter, keyLen int, h func() hash.Hash) []byte {
	return pbkdf2Key(password, salt, iter, keyLen, h)
}

// pbkdf2Key is RFC 8018 PBKDF2. Implemented here so the tree keeps its
// no-third-party-crypto property.
func pbkdf2Key(password, salt []byte, iter, keyLen int, h func() hash.Hash) []byte {
	prf := hmac.New(h, password)
	hashLen := prf.Size()
	blocks := (keyLen + hashLen - 1) / hashLen

	var buf [4]byte
	dk := make([]byte, 0, blocks*hashLen)
	u := make([]byte, hashLen)

	for block := 1; block <= blocks; block++ {
		prf.Reset()
		prf.Write(salt)
		buf[0] = byte(block >> 24)
		buf[1] = byte(block >> 16)
		buf[2] = byte(block >> 8)
		buf[3] = byte(block)
		prf.Write(buf[:])
		dk = prf.Sum(dk)
		t := dk[len(dk)-hashLen:]
		copy(u, t)

		for n := 2; n <= iter; n++ {
			prf.Reset()
			prf.Write(u)
			u = u[:0]
			u = prf.Sum(u)
			for i := range u {
				t[i] ^= u[i]
			}
		}
	}
	return dk[:keyLen]
}

/* DeriveKey stretches a passphrase into a key, for the backup archive.
 *
 * The same PBKDF2-HMAC-SHA512 that hashes passwords here, exported so the
 * backup format does not carry a second implementation of it. A tree with
 * two key-derivation functions has two to get wrong, and this one is
 * already the one that gets reviewed.
 *
 * The caller chooses rounds rather than inheriting pbkdf2Rounds, and
 * records its choice in the archive header: a backup has to stay readable
 * after the panel raises the cost for new passwords, so the number that
 * made a given file must travel with that file.
 */
func DeriveKey(passphrase string, salt []byte, rounds, keyLen int) []byte {
	return pbkdf2Key([]byte(passphrase), salt, rounds, keyLen, sha512.New)
}
