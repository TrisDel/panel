package secret

import (
	"encoding/binary"
	"encoding/hex"
	"math/bits"
	"strings"
	"unicode/utf16"
)

/* NTHash is the hash SMB signs in with (1.115.0+, the NAS module's shares;
 * design/appliances.md, decision 101): MD4 of the password in UTF-16LE,
 * as upper-case hex -- what Samba's smbpasswd file holds.
 *
 * It is a weak hash, and whoever has it can sign in to the shares as the
 * account: it is kept as the TOTP secret is, in the panel's database, and
 * given to Samba alone. MD4 is written out here (RFC 1320) rather than
 * taken from golang.org/x/crypto, which this module does not otherwise
 * need. */
func NTHash(password string) string {
	u := utf16.Encode([]rune(password))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		binary.LittleEndian.PutUint16(b[2*i:], c)
	}
	sum := md4(b)
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

// ValidNTHash says whether s looks like an NT hash: 32 hex digits.
func ValidNTHash(s string) bool {
	if len(s) != 32 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func md4(msg []byte) [16]byte {
	a, b, c, d := uint32(0x67452301), uint32(0xefcdab89), uint32(0x98badcfe), uint32(0x10325476)
	// Padding: a 1 bit, zeros to 56 mod 64, the length in bits.
	n := len(msg)
	p := append(append([]byte{}, msg...), 0x80)
	for len(p)%64 != 56 {
		p = append(p, 0)
	}
	var l [8]byte
	binary.LittleEndian.PutUint64(l[:], uint64(n)*8)
	p = append(p, l[:]...)

	f := func(x, y, z uint32) uint32 { return (x & y) | (^x & z) }
	g := func(x, y, z uint32) uint32 { return (x & y) | (x & z) | (y & z) }
	h := func(x, y, z uint32) uint32 { return x ^ y ^ z }
	var x [16]uint32
	for off := 0; off < len(p); off += 64 {
		for i := range x {
			x[i] = binary.LittleEndian.Uint32(p[off+4*i:])
		}
		aa, bb, cc, dd := a, b, c, d
		r1 := []int{3, 7, 11, 19}
		for i := 0; i < 16; i++ {
			k := i
			switch i % 4 {
			case 0:
				a = bits.RotateLeft32(a+f(b, c, d)+x[k], r1[0])
			case 1:
				d = bits.RotateLeft32(d+f(a, b, c)+x[k], r1[1])
			case 2:
				c = bits.RotateLeft32(c+f(d, a, b)+x[k], r1[2])
			case 3:
				b = bits.RotateLeft32(b+f(c, d, a)+x[k], r1[3])
			}
		}
		r2 := []int{3, 5, 9, 13}
		for i := 0; i < 16; i++ {
			k := (i%4)*4 + i/4
			const k2 = 0x5a827999
			switch i % 4 {
			case 0:
				a = bits.RotateLeft32(a+g(b, c, d)+x[k]+k2, r2[0])
			case 1:
				d = bits.RotateLeft32(d+g(a, b, c)+x[k]+k2, r2[1])
			case 2:
				c = bits.RotateLeft32(c+g(d, a, b)+x[k]+k2, r2[2])
			case 3:
				b = bits.RotateLeft32(b+g(c, d, a)+x[k]+k2, r2[3])
			}
		}
		r3 := []int{3, 9, 11, 15}
		order := []int{0, 8, 4, 12, 2, 10, 6, 14, 1, 9, 5, 13, 3, 11, 7, 15}
		for i := 0; i < 16; i++ {
			k := order[i]
			const k3 = 0x6ed9eba1
			switch i % 4 {
			case 0:
				a = bits.RotateLeft32(a+h(b, c, d)+x[k]+k3, r3[0])
			case 1:
				d = bits.RotateLeft32(d+h(a, b, c)+x[k]+k3, r3[1])
			case 2:
				c = bits.RotateLeft32(c+h(d, a, b)+x[k]+k3, r3[2])
			case 3:
				b = bits.RotateLeft32(b+h(c, d, a)+x[k]+k3, r3[3])
			}
		}
		a, b, c, d = a+aa, b+bb, c+cc, d+dd
	}
	var out [16]byte
	binary.LittleEndian.PutUint32(out[0:], a)
	binary.LittleEndian.PutUint32(out[4:], b)
	binary.LittleEndian.PutUint32(out[8:], c)
	binary.LittleEndian.PutUint32(out[12:], d)
	return out
}
