package secret

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/hex"
	"fmt"
)

// Token returns a cryptographically random opaque token, hex encoded.
func Token(nbytes int) (string, error) {
	b := make([]byte, nbytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("secret: entropy unavailable: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// Fingerprint is the value stored in the database in place of a bearer token.
// Compromise of a database backup must not hand over live sessions.
func Fingerprint(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// EqualConst compares two fingerprints without leaking timing information.
func EqualConst(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)
