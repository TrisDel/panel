package fleet

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"strings"

	"panel/internal/secret"
)

/* The pairing code (decision 33): ten characters, `K7QM-2XWD-9F`, valid
 * ten minutes, used once. From an alphabet with nothing that reads as
 * something else -- no 0/O, 1/I/L, 5/S, U/V -- so it can be read off one
 * screen and typed into another. 26 characters: about 47 bits. */
const codeAlphabet = "2346789ABCDEFGHJKMNPQRTWXY"

// CodeLen is the characters of a code, without its dashes.
const CodeLen = 10

// NewCode makes a code.
func NewCode() (string, error) {
	b := make([]byte, CodeLen)
	out := make([]byte, 0, CodeLen)
	for len(out) < CodeLen {
		if _, err := rand.Read(b); err != nil {
			return "", err
		}
		for _, x := range b {
			// Rejection sampling: 256 is not a multiple of 26.
			if int(x) >= 256-256%len(codeAlphabet) {
				continue
			}
			out = append(out, codeAlphabet[int(x)%len(codeAlphabet)])
			if len(out) == CodeLen {
				break
			}
		}
	}
	return string(out), nil
}

// Format is a code as it is shown: K7QM-2XWD-9F.
func Format(code string) string {
	c := Normalize(code)
	if len(c) != CodeLen {
		return c
	}
	return c[:4] + "-" + c[4:8] + "-" + c[8:]
}

/* Normalize is a code as typed made comparable: upper case, without the
 * dashes and spaces. A look-alike typed for a character (0 for Q, say)
 * is in no code, so it fails rather than being guessed at. */
func Normalize(s string) string {
	s = strings.ToUpper(s)
	var b strings.Builder
	for _, r := range s {
		if r == '-' || r == ' ' || r == '\t' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

/* The proof.
 *
 * The two devices meet over TLS, each presenting its identity. Neither can
 * check the other's yet: that is what pairing is for. The code is what
 * proves that the person who read it on one device typed it on the other.
 *
 * Each side sends HMAC(K, role | joiner's fingerprint | host's fingerprint),
 * where K is the code stretched with keying material exported from THIS TLS
 * session (RFC 5705) as salt. Both ends of one session compute the same
 * exporter; somebody in the middle holds two sessions, with two different
 * exporters, so a proof cannot be carried from one to the other. The
 * fingerprints name the keys to be pinned, so a proof is about those two
 * keys and no others. The role keeps one side's proof from being sent back
 * as the other's.
 *
 * Stretched (1.101.0, review): somebody who answers in the host's place
 * receives the joiner's proof and could try every code against it at
 * leisure -- 47 bits, a few GPU-hours at one HMAC each. At PairRounds of
 * PBKDF2 each, that is a hundred thousand times longer than the ten
 * minutes the code lives, and the real host is not waiting for it anyway:
 * the code is spent once used.
 */
const exporterLabel = "EXPORTER-panel-fleet-pair-v2"

// PairRounds is the PBKDF2 work per guess: well under a second on a Pi.
const PairRounds = 200000

// Exporter is this session's keying material for the proof.
func Exporter(cs tls.ConnectionState) ([]byte, error) {
	return cs.ExportKeyingMaterial(exporterLabel, nil, 32)
}

// PairKey is the code, stretched, for one session.
func PairKey(code string, exporter []byte) []byte {
	return secret.PBKDF2([]byte(Normalize(code)), append([]byte("panel-pair-v2|"), exporter...), PairRounds, 32, sha256.New)
}

// Proof is one side's proof ("joiner" or "host").
func Proof(key []byte, role, fpJoiner, fpHost string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("panel-pair-v2|" + role + "|" + fpJoiner + "|" + fpHost))
	return m.Sum(nil)
}

// CheckProof compares in constant time.
func CheckProof(key []byte, role, fpJoiner, fpHost string, got []byte) bool {
	return hmac.Equal(Proof(key, role, fpJoiner, fpHost), got)
}

// ServerName is the name a fleet connection asks for (SNI): the panel's
// port answers it with the identity rather than the web certificate.
const ServerName = "fleet.panel.invalid"
