package server

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

/* Public keys for SSH access (1.93.0), checked here rather than trusted.
 *
 * A line in an authorized_keys file can carry options before the key --
 * command="...", from="...", environment="..." -- and a key file the panel
 * writes from what a browser sent is a place those must not reach. So a
 * line is exactly `type base64 [comment]`, the type is one sshd accepts,
 * the base64 decodes, and the type written INSIDE the key matches the one
 * in front of it. RSA below 2048 bits is refused, as OpenSSH itself does.
 *
 * There is no x/crypto/ssh in this module and no ssh-keygen on every
 * machine this runs on, so this reads the wire format directly: a key blob
 * is a sequence of uint32-length-prefixed strings, the first of which is
 * the type.
 */

var sshKeyTypes = map[string]bool{
	"ssh-ed25519":                        true,
	"ssh-rsa":                            true,
	"ecdsa-sha2-nistp256":                true,
	"ecdsa-sha2-nistp384":                true,
	"ecdsa-sha2-nistp521":                true,
	"sk-ssh-ed25519@openssh.com":         true,
	"sk-ecdsa-sha2-nistp256@openssh.com": true,
}

// PublicKey is one checked key, as the page shows it.
type PublicKey struct {
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"` // SHA256:..., as ssh-keygen -l prints it
	Comment     string `json:"comment,omitempty"`
	Line        string `json:"line"` // the line as written to the key file; a public key, safe to show
}

// parsePublicKey checks one authorized_keys line.
func parsePublicKey(line string) (PublicKey, error) {
	line = strings.TrimSpace(line)
	if line == "" {
		return PublicKey{}, errors.New("an empty line is not a key")
	}
	if strings.ContainsAny(line, "\r\n\x00") {
		return PublicKey{}, errors.New("a key is one line")
	}
	f := strings.Fields(line)
	if len(f) < 2 {
		return PublicKey{}, errors.New("a key is its type, then the key, then an optional comment")
	}
	typ, b64 := f[0], f[1]
	if !sshKeyTypes[typ] {
		if strings.Contains(typ, "=") || strings.Contains(typ, ",") {
			return PublicKey{}, errors.New("options before a key (command=, from=, ...) are not accepted")
		}
		return PublicKey{}, fmt.Errorf("%q is not a key type SSH accepts; paste the whole line from your .pub file", truncate(typ, 40))
	}
	blob, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return PublicKey{}, errors.New("the key part is not valid base64; was it cut short when copying?")
	}
	parts, err := sshStrings(blob)
	if err != nil || len(parts) == 0 {
		return PublicKey{}, errors.New("the key data is damaged")
	}
	if string(parts[0]) != typ {
		return PublicKey{}, fmt.Errorf("the key says it is %q but is labelled %q", truncate(string(parts[0]), 40), typ)
	}
	if typ == "ssh-rsa" {
		if len(parts) < 3 {
			return PublicKey{}, errors.New("the RSA key is incomplete")
		}
		if bits := new(big.Int).SetBytes(parts[2]).BitLen(); bits < 2048 {
			return PublicKey{}, fmt.Errorf("an RSA key of %d bits is too weak; use ed25519 or RSA of at least 2048 bits", bits)
		}
	}
	comment := strings.Join(f[2:], " ")
	for _, r := range comment {
		if r < 0x20 || r == 0x7f {
			return PublicKey{}, errors.New("the comment holds control characters")
		}
	}
	sum := sha256.Sum256(blob)
	k := PublicKey{
		Type:        typ,
		Fingerprint: "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]),
		Comment:     truncate(comment, 100),
	}
	k.Line = typ + " " + b64
	if k.Comment != "" {
		k.Line += " " + k.Comment
	}
	return k, nil
}

// sshStrings splits an SSH wire blob into its length-prefixed strings.
func sshStrings(b []byte) ([][]byte, error) {
	var out [][]byte
	for len(b) > 0 {
		if len(b) < 4 {
			return nil, errors.New("short")
		}
		n := binary.BigEndian.Uint32(b)
		b = b[4:]
		if uint64(n) > uint64(len(b)) {
			return nil, errors.New("short")
		}
		out = append(out, b[:n])
		b = b[n:]
	}
	return out, nil
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
