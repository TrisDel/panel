package secret

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	TOTPDigits = 6
	TOTPStep   = 30 * time.Second
	// TOTPSkew is how many steps either side of now are accepted, to tolerate
	// clock drift on the admin's phone.
	TOTPSkew = 1
)

// NewTOTPSecret returns a fresh base32 secret suitable for authenticator apps.
func NewTOTPSecret() (string, error) {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return b32.EncodeToString(b), nil
}

// TOTPURI builds the otpauth:// URI an admin scans during enrolment.
func TOTPURI(issuer, account, secret string) string {
	label := url.PathEscape(issuer + ":" + account)
	q := url.Values{}
	q.Set("secret", secret)
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", fmt.Sprint(TOTPDigits))
	q.Set("period", fmt.Sprint(int(TOTPStep.Seconds())))
	return "otpauth://totp/" + label + "?" + q.Encode()
}

// CheckTOTP validates a submitted code against the secret at time now.
func CheckTOTP(secret, code string, now time.Time) bool {
	_, ok := CheckTOTPStep(secret, code, now)
	return ok
}

/* CheckTOTPStep is CheckTOTP, and the time step the code matched -- so a
 * code can be accepted once (1.153.0, decision 249): the caller keeps the
 * step and refuses one at or before it. */
func CheckTOTPStep(secret, code string, now time.Time) (int64, bool) {
	key, err := b32.DecodeString(strings.ToUpper(strings.TrimSpace(secret)))
	if err != nil || len(key) == 0 {
		return 0, false
	}
	/* As pasted, "123 456" or "123-456" (1.153.1): the digits alone; an
	 * authenticator copies its code with a space in the middle. */
	code = strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' || r == '\t' {
			return -1
		}
		return r
	}, code)
	if len(code) != TOTPDigits {
		return 0, false
	}
	counter := uint64(now.Unix()) / uint64(TOTPStep.Seconds())

	ok := false
	var step int64
	for d := -TOTPSkew; d <= TOTPSkew; d++ {
		at := int64(counter) + int64(d)
		want := hotp(key, uint64(at))
		// No early exit: every candidate is compared so the loop takes the
		// same time regardless of which step matched.
		if subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			ok, step = true, at
		}
	}
	return step, ok
}

func hotp(key []byte, counter uint64) string {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], counter)

	mac := hmac.New(sha1.New, key)
	mac.Write(buf[:])
	sum := mac.Sum(nil)

	off := sum[len(sum)-1] & 0x0f
	val := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff

	mod := uint32(1)
	for i := 0; i < TOTPDigits; i++ {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", TOTPDigits, val%mod)
}
