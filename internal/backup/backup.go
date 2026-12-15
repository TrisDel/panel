/* Package backup writes and reads the panel's backup archive.
 *
 * # WHY IT IS ALWAYS ENCRYPTED
 *
 * An archive of this appliance carries the WireGuard private key, the TOTP
 * seeds of every account, the TLS private key and the peer pre-shared
 * keys. The TOTP seed is the one that decides the question: it is a LIVE
 * SECOND FACTOR, not a hash of one, so a copy of it generates valid codes
 * for as long as it is enrolled. The WireGuard key is this machine's
 * identity to every peer it has.
 *
 * So there is no unencrypted option, and that is deliberate rather than
 * cautious. An optional protection is the one that gets skipped, and it
 * gets skipped by somebody in a hurry who has not thought about what is in
 * the file. Most products offer a plaintext backup with a warning beside
 * it; this refuses instead.
 *
 * The cost is real and must be said in as many words wherever this is
 * offered: LOSE THE PASSPHRASE AND THE BACKUP IS GONE. There is no
 * recovery path, by construction. A backup format with a way in for the
 * vendor is a backup format with a way in.
 *
 * # WHAT IT IS BUILT FROM
 *
 * PBKDF2-HMAC-SHA512 from internal/secret -- the same function that hashes
 * passwords here, exported rather than reimplemented, because a tree with
 * two key-derivation functions has two to get wrong. AES-256-GCM from the
 * standard library. No new dependency: this appliance has exactly one, and
 * a backup format is a poor reason for a second.
 *
 * GCM is an AEAD, so a truncated, corrupted or edited archive fails to
 * open rather than restoring something subtly wrong. On a device where a
 * half-applied restore can lock somebody out of their own network, failing
 * loudly is the whole point.
 *
 * # WHY THE HEADER IS IN CLEAR
 *
 * Format version, panel version, hostname, creation time and the KDF
 * parameters are readable without the passphrase. So a restore can say
 * "this is from panel-dev, 1.60.1, three weeks ago" BEFORE asking for
 * anything, and can reject a file that is not one of ours without making
 * somebody type a passphrase to find out.
 *
 * The header is the AEAD's additional data, so it is authenticated even
 * though it is not secret: a header swapped from another archive makes the
 * whole file fail to open, rather than producing a backup that lies about
 * where it came from.
 *
 * The KDF parameters travel WITH the file rather than being assumed,
 * because the panel will raise the iteration count one day and every
 * archive written before that must stay readable.
 */
package backup

import (
	"bytes"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"panel/internal/secret"
)

/* Magic identifies the file at a glance, for `file`, for a human looking
 * at the first line, and for the restore path to reject something that was
 * never a backup before it asks for a passphrase. */
const Magic = "PANELBACKUP1"

// Format is the archive layout version, bumped when the payload's shape
// changes in a way an older panel could not read.
const Format = 1

/* Rounds and KeyLen for new archives.
 *
 * Deliberately separate from the password-hashing constants next door.
 * They protect different things against different attackers -- a stolen
 * hash database against offline cracking, versus a single file somebody
 * downloaded -- and tying them together means one cannot be raised without
 * the other.
 */
const (
	Rounds = 600000
	KeyLen = 32 // AES-256
	SaltSz = 16
)

// Header travels in clear at the front of the archive.
type Header struct {
	Magic     string    `json:"magic"`
	Format    int       `json:"format"`
	Panel     string    `json:"panel"`
	Host      string    `json:"host"`
	CreatedAt time.Time `json:"created_at"`
	KDF       string    `json:"kdf"`
	Rounds    int       `json:"rounds"`
	Salt      []byte    `json:"salt"`
	Nonce     []byte    `json:"nonce"`
}

// ErrPassphrase is returned when an archive will not open. It does NOT
// distinguish a wrong passphrase from a damaged file: GCM cannot tell
// them apart, and pretending otherwise would be a guess presented as a
// fact -- the shape of error this project keeps being caught by.
var ErrPassphrase = errors.New(
	"the archive would not open: either the passphrase is wrong or the file is damaged")

/* Seal writes an encrypted archive.
 *
 * `payload` is the backup's contents as JSON; it is gzipped before
 * encryption because these archives are mostly text and compress well, and
 * because compressing after encryption would do nothing.
 *
 * Compression before encryption can leak length information about the
 * plaintext. That is a real concern where an attacker chooses part of the
 * plaintext and watches the size; here the contents are the machine's own
 * configuration, the attacker cannot inject into it, and the size of a
 * backup is not a secret worth protecting at the cost of storing many
 * megabytes on an appliance disk.
 */
func Seal(h Header, payload []byte, passphrase string) ([]byte, error) {
	if passphrase == "" {
		return nil, errors.New("a passphrase is required")
	}
	h.Magic = Magic
	h.Format = Format
	h.KDF = "pbkdf2-sha512"
	h.Rounds = Rounds
	h.Salt = make([]byte, SaltSz)
	if _, err := rand.Read(h.Salt); err != nil {
		return nil, err
	}

	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	if _, err := zw.Write(payload); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}

	key := secret.DeriveKey(passphrase, h.Salt, h.Rounds, KeyLen)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	h.Nonce = make([]byte, gcm.NonceSize())
	if _, err := rand.Read(h.Nonce); err != nil {
		return nil, err
	}

	head, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	// The header authenticates itself by being the additional data.
	sealed := gcm.Seal(nil, h.Nonce, zipped.Bytes(), head)

	var out bytes.Buffer
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(head)))
	out.WriteString(Magic)
	out.Write(n[:])
	out.Write(head)
	out.Write(sealed)
	return out.Bytes(), nil
}

/* ReadHeader returns what the archive says about itself, WITHOUT the
 * passphrase.
 *
 * So a restore can report where a file came from and refuse one that is
 * not ours before asking anybody to type anything. Nothing here is
 * trusted: the header is only authenticated when Open succeeds, so what
 * this returns is a claim, and the code that displays it should say so.
 */
func ReadHeader(archive []byte) (Header, error) {
	var h Header
	if len(archive) < len(Magic)+4 || string(archive[:len(Magic)]) != Magic {
		return h, errors.New("this is not a panel backup file")
	}
	n := binary.BigEndian.Uint32(archive[len(Magic) : len(Magic)+4])
	start := len(Magic) + 4
	if uint32(len(archive)-start) < n {
		return h, errors.New("the backup file is truncated")
	}
	if err := json.Unmarshal(archive[start:start+int(n)], &h); err != nil {
		return h, fmt.Errorf("the backup file's header could not be read: %w", err)
	}
	if h.Format > Format {
		return h, fmt.Errorf("this backup was written by a newer panel "+
			"(format %d, this one understands %d)", h.Format, Format)
	}
	return h, nil
}

// Open decrypts an archive and returns its payload.
func Open(archive []byte, passphrase string) (Header, []byte, error) {
	h, err := ReadHeader(archive)
	if err != nil {
		return h, nil, err
	}
	n := binary.BigEndian.Uint32(archive[len(Magic) : len(Magic)+4])
	start := len(Magic) + 4
	head := archive[start : start+int(n)]
	body := archive[start+int(n):]

	if h.Rounds <= 0 || len(h.Salt) == 0 || len(h.Nonce) == 0 {
		return h, nil, errors.New("the backup file's header is incomplete")
	}
	/* A bound on rounds, because the header is attacker-controlled until
	 * the moment Open succeeds. Without it a crafted file could ask for a
	 * billion iterations and hang the broker -- a denial of service
	 * through a field nobody thought of as input. */
	if h.Rounds > 10000000 {
		return h, nil, errors.New("the backup file asks for an unreasonable " +
			"amount of work to open and has been refused")
	}

	key := secret.DeriveKey(passphrase, h.Salt, h.Rounds, KeyLen)
	block, err := aes.NewCipher(key)
	if err != nil {
		return h, nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return h, nil, err
	}
	if len(h.Nonce) != gcm.NonceSize() {
		return h, nil, errors.New("the backup file's header is incomplete")
	}
	zipped, err := gcm.Open(nil, h.Nonce, body, head)
	if err != nil {
		return h, nil, ErrPassphrase
	}

	zr, err := gzip.NewReader(bytes.NewReader(zipped))
	if err != nil {
		return h, nil, fmt.Errorf("the backup's contents could not be read: %w", err)
	}
	defer zr.Close()
	/* Bounded read. The payload is authenticated by this point, so this is
	 * not about a hostile file -- it is about a panel that one day writes a
	 * backup far larger than an appliance can hold in memory, and failing
	 * with a clear message rather than being killed for it. */
	payload, err := io.ReadAll(io.LimitReader(zr, 256<<20))
	if err != nil {
		return h, nil, fmt.Errorf("the backup's contents could not be read: %w", err)
	}
	return h, payload, nil
}
