/* Package relsign checks that a release index was signed by whoever
 * builds panel (1.174.0; design/appliances.md, decision 321).
 *
 * A panel fetches new versions from the download site by itself
 * (decisions 319-322), so the checksum a release carries -- which proves
 * an upload was not damaged on its way -- is no longer enough: whoever
 * can write to the bucket could otherwise update every panel. The site
 * publishes latest.json, naming each architecture's release with its size
 * and SHA-256, and latest.json.sig, an Ed25519 signature of those exact
 * bytes. The key that signs it stays on the build machine; its public
 * half is release.pub, built into every program from this tree.
 *
 * keys/release.pub is not there until `node scripts/release-key.mjs new`
 * writes it on the build machine; a panel built without it has no key and
 * fetches nothing, and says so. An upload by hand is checked as it always
 * was. It lives in keys/ beside a README, and is left out of the tarballs
 * the tree travels in, so unpacking one cannot empty it (1.174.1).
 */
package relsign

import (
	"crypto/ed25519"
	"embed"
	"encoding/base64"
	"errors"
	"io/fs"
	"strings"
)

//go:embed keys
var keys embed.FS

// embedded is keys/release.pub as built in: empty when there is none.
func embedded(f fs.FS) string {
	b, _ := fs.ReadFile(f, "keys/release.pub")
	return string(b)
}

// ErrNoKey is a build without a signing key.
var ErrNoKey = errors.New("this build of panel carries no signing key, so it fetches nothing by itself")

// Parse reads a public key as release.pub holds it: the 32 bytes, in base64.
func Parse(text string) (ed25519.PublicKey, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, ErrNoKey
	}
	b, err := base64.StdEncoding.DecodeString(text)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("the signing key built into this panel is not a key")
	}
	return ed25519.PublicKey(b), nil
}

// Key is the key built into this program.
func Key() (ed25519.PublicKey, error) { return Parse(embedded(keys)) }

// Verify says whether sig, the base64 of a signature as latest.json.sig
// holds it, is key's of msg.
func Verify(key ed25519.PublicKey, msg []byte, sig string) error {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sig))
	if err != nil || len(b) != ed25519.SignatureSize {
		return errors.New("its signature is not a signature")
	}
	if !ed25519.Verify(key, msg, b) {
		return errors.New("its signature is not panel's: it was not signed by the key this panel trusts")
	}
	return nil
}
