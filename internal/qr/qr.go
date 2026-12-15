/* Package qr makes QR codes (1.145.0): the Wi-Fi's join code on the Wi-Fi
 * page and the household page. Byte mode, error correction level M,
 * versions 1-40, the mask with the lowest penalty -- the standard's
 * algorithm (ISO/IEC 18004), written after Project Nayuki's reference
 * implementation, and checked against another encoder module for module
 * and by decoding the pictures (qr_test.go). No dependencies. */
package qr

import (
	"errors"
	"fmt"
	"strings"
)

// Code is a QR code: Size modules a side, Dark[y][x].
type Code struct {
	Size    int
	Version int
	Mask    int
	Dark    [][]bool
}

// ErrTooLong is text more than a version 40 code holds.
var ErrTooLong = errors.New("qr: too long for a QR code")

// Level M (15% of the code may be lost): its codewords per block and blocks, by version.
var eccPerBlock = [41]int{-1, 10, 16, 26, 18, 24, 16, 18, 22, 22, 26, 30, 22, 22, 24, 24, 28, 28, 26, 26, 26, 26, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28, 28}
var eccBlocks = [41]int{-1, 1, 1, 1, 2, 2, 4, 4, 4, 5, 5, 5, 8, 9, 9, 10, 10, 11, 13, 14, 16, 17, 17, 18, 20, 21, 23, 25, 26, 28, 29, 31, 33, 35, 37, 38, 40, 43, 45, 47, 49}

const formatLevelM = 0 // the two bits level M is in the format information

func rawDataModules(ver int) int {
	n := (16*ver+128)*ver + 64
	if ver >= 2 {
		align := ver/7 + 2
		n -= (25*align-10)*align - 55
		if ver >= 7 {
			n -= 36
		}
	}
	return n
}

func dataCodewords(ver int) int {
	return rawDataModules(ver)/8 - eccPerBlock[ver]*eccBlocks[ver]
}

// Encode is the QR code for text, in the smallest version that holds it, with the best mask.
func Encode(text string) (*Code, error) { return encode([]byte(text), -1) }

func encode(data []byte, mask int) (*Code, error) {
	ver := 1
	for ; ver <= 40; ver++ {
		countBits := 8
		if ver >= 10 {
			countBits = 16
		}
		if 4+countBits+8*len(data) <= dataCodewords(ver)*8 {
			break
		}
	}
	if ver > 40 {
		return nil, ErrTooLong
	}
	// The bits: byte mode, the count, the bytes, a terminator, padding.
	var bits []bool
	put := func(v, n int) {
		for i := n - 1; i >= 0; i-- {
			bits = append(bits, (v>>uint(i))&1 == 1)
		}
	}
	put(4, 4)
	if ver >= 10 {
		put(len(data), 16)
	} else {
		put(len(data), 8)
	}
	for _, b := range data {
		put(int(b), 8)
	}
	capacity := dataCodewords(ver) * 8
	t := capacity - len(bits)
	if t > 4 {
		t = 4
	}
	put(0, t)
	put(0, (8-len(bits)%8)%8)
	for pad := 0xEC; len(bits) < capacity; pad ^= 0xEC ^ 0x11 {
		put(pad, 8)
	}
	cw := make([]byte, len(bits)/8)
	for i, b := range bits {
		if b {
			cw[i>>3] |= 1 << uint(7-i&7)
		}
	}
	c := newCode(ver)
	c.drawFunctions()
	c.drawCodewords(interleave(cw, ver))
	if mask < 0 {
		best, bestPenalty := 0, -1
		for m := 0; m < 8; m++ {
			c.applyMask(m)
			c.drawFormat(m)
			if p := c.penalty(); bestPenalty < 0 || p < bestPenalty {
				best, bestPenalty = m, p
			}
			c.applyMask(m) // undone: a mask is its own inverse
		}
		mask = best
	}
	c.Mask = mask
	c.applyMask(mask)
	c.drawFormat(mask)
	return &c.Code, nil
}

type builder struct {
	Code
	function [][]bool
}

func newCode(ver int) *builder {
	size := ver*4 + 17
	b := &builder{Code: Code{Size: size, Version: ver}}
	b.Dark = make([][]bool, size)
	b.function = make([][]bool, size)
	for i := range b.Dark {
		b.Dark[i] = make([]bool, size)
		b.function[i] = make([]bool, size)
	}
	return b
}

func (b *builder) set(x, y int, dark bool) {
	b.Dark[y][x] = dark
	b.function[y][x] = true
}

func alignmentPositions(ver int) []int {
	if ver == 1 {
		return nil
	}
	n := ver/7 + 2
	step := (ver*4 + n*2 + 1) / (n*2 - 2) * 2
	if ver == 32 {
		step = 26
	}
	out := make([]int, n)
	out[0] = 6
	for i, pos := n-1, ver*4+17-7; i >= 1; i, pos = i-1, pos-step {
		out[i] = pos
	}
	return out
}

func (b *builder) drawFunctions() {
	n := b.Size
	for i := 0; i < n; i++ {
		b.set(6, i, i%2 == 0)
		b.set(i, 6, i%2 == 0)
	}
	for _, p := range [][2]int{{3, 3}, {n - 4, 3}, {3, n - 4}} {
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				x, y := p[0]+dx, p[1]+dy
				if x < 0 || x >= n || y < 0 || y >= n {
					continue
				}
				d := max(abs(dx), abs(dy))
				b.set(x, y, d != 2 && d != 4)
			}
		}
	}
	pos := alignmentPositions(b.Version)
	last := len(pos) - 1
	for i := range pos {
		for j := range pos {
			if (i == 0 && j == 0) || (i == 0 && j == last) || (i == last && j == 0) {
				continue
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					b.set(pos[i]+dx, pos[j]+dy, max(abs(dx), abs(dy)) != 1)
				}
			}
		}
	}
	b.drawFormat(0)
	if b.Version >= 7 {
		rem := b.Version
		for i := 0; i < 12; i++ {
			rem = (rem << 1) ^ ((rem >> 11) * 0x1F25)
		}
		bits := b.Version<<12 | rem
		for i := 0; i < 18; i++ {
			dark := (bits>>uint(i))&1 == 1
			x, y := n-11+i%3, i/3
			b.set(x, y, dark)
			b.set(y, x, dark)
		}
	}
}

func (b *builder) drawFormat(mask int) {
	data := formatLevelM<<3 | mask
	rem := data
	for i := 0; i < 10; i++ {
		rem = (rem << 1) ^ ((rem >> 9) * 0x537)
	}
	bits := (data<<10 | rem) ^ 0x5412
	bit := func(i int) bool { return (bits>>uint(i))&1 == 1 }
	n := b.Size
	for i := 0; i <= 5; i++ {
		b.set(8, i, bit(i))
	}
	b.set(8, 7, bit(6))
	b.set(8, 8, bit(7))
	b.set(7, 8, bit(8))
	for i := 9; i < 15; i++ {
		b.set(14-i, 8, bit(i))
	}
	for i := 0; i < 8; i++ {
		b.set(n-1-i, 8, bit(i))
	}
	for i := 8; i < 15; i++ {
		b.set(8, n-15+i, bit(i))
	}
	b.set(8, n-8, true)
}

// interleave adds each block's error correction and interleaves the blocks.
func interleave(data []byte, ver int) []byte {
	blocks, eccLen := eccBlocks[ver], eccPerBlock[ver]
	raw := rawDataModules(ver) / 8
	short := blocks - raw%blocks
	shortLen := raw / blocks
	div := rsDivisor(eccLen)
	var bs [][]byte
	k := 0
	for i := 0; i < blocks; i++ {
		n := shortLen - eccLen
		if i >= short {
			n++
		}
		dat := append([]byte(nil), data[k:k+n]...)
		k += n
		ecc := rsRemainder(dat, div)
		if i < short {
			dat = append(dat, 0)
		}
		bs = append(bs, append(dat, ecc...))
	}
	var out []byte
	for i := range bs[0] {
		for j, blk := range bs {
			if i != shortLen-eccLen || j >= short {
				out = append(out, blk[i])
			}
		}
	}
	return out
}

func gfMul(x, y byte) byte {
	var z int
	for i := 7; i >= 0; i-- {
		z = (z << 1) ^ ((z >> 7) * 0x11D)
		z ^= int((y>>uint(i))&1) * int(x)
	}
	return byte(z)
}

func rsDivisor(degree int) []byte {
	res := make([]byte, degree)
	res[degree-1] = 1
	root := byte(1)
	for i := 0; i < degree; i++ {
		for j := range res {
			res[j] = gfMul(res[j], root)
			if j+1 < len(res) {
				res[j] ^= res[j+1]
			}
		}
		root = gfMul(root, 0x02)
	}
	return res
}

func rsRemainder(data, div []byte) []byte {
	res := make([]byte, len(div))
	for _, b := range data {
		factor := b ^ res[0]
		copy(res, res[1:])
		res[len(res)-1] = 0
		for i := range res {
			res[i] ^= gfMul(div[i], factor)
		}
	}
	return res
}

func (b *builder) drawCodewords(data []byte) {
	n := b.Size
	i := 0
	for right := n - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for vert := 0; vert < n; vert++ {
			for j := 0; j < 2; j++ {
				x := right - j
				y := vert
				if (right+1)&2 == 0 {
					y = n - 1 - vert
				}
				if !b.function[y][x] && i < len(data)*8 {
					b.Dark[y][x] = (data[i>>3]>>uint(7-i&7))&1 == 1
					i++
				}
			}
		}
	}
}

func (b *builder) applyMask(mask int) {
	for y := 0; y < b.Size; y++ {
		for x := 0; x < b.Size; x++ {
			var flip bool
			switch mask {
			case 0:
				flip = (x+y)%2 == 0
			case 1:
				flip = y%2 == 0
			case 2:
				flip = x%3 == 0
			case 3:
				flip = (x+y)%3 == 0
			case 4:
				flip = (x/3+y/2)%2 == 0
			case 5:
				flip = x*y%2+x*y%3 == 0
			case 6:
				flip = (x*y%2+x*y%3)%2 == 0
			case 7:
				flip = ((x+y)%2+x*y%3)%2 == 0
			}
			if flip && !b.function[y][x] {
				b.Dark[y][x] = !b.Dark[y][x]
			}
		}
	}
}

// penalty is the standard's score of how hard the code is to read: the mask with the least is used.
func (b *builder) penalty() int {
	n := b.Size
	score := 0
	line := func(at func(i int) bool) {
		run, runColor := 0, false
		var hist [7]int
		add := func(r int) {
			if hist[0] == 0 {
				r += n
			}
			copy(hist[1:], hist[:6])
			hist[0] = r
		}
		count := func() int {
			m := hist[1]
			core := m > 0 && hist[2] == m && hist[3] == m*3 && hist[4] == m && hist[5] == m
			c := 0
			if core && hist[0] >= m*4 && hist[6] >= m {
				c++
			}
			if core && hist[6] >= m*4 && hist[0] >= m {
				c++
			}
			return c
		}
		for i := 0; i < n; i++ {
			if at(i) == runColor {
				run++
				if run == 5 {
					score += 3
				} else if run > 5 {
					score++
				}
			} else {
				add(run)
				if !runColor {
					score += count() * 40
				}
				runColor, run = at(i), 1
			}
		}
		if runColor {
			add(run)
			run = 0
		}
		add(run + n)
		score += count() * 40
	}
	for y := 0; y < n; y++ {
		y := y
		line(func(x int) bool { return b.Dark[y][x] })
	}
	for x := 0; x < n; x++ {
		x := x
		line(func(y int) bool { return b.Dark[y][x] })
	}
	dark := 0
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			c := b.Dark[y][x]
			if c {
				dark++
			}
			if x < n-1 && y < n-1 && c == b.Dark[y][x+1] && c == b.Dark[y+1][x] && c == b.Dark[y+1][x+1] {
				score += 3
			}
		}
	}
	return score + balancePenalty(dark, n*n)
}

// balancePenalty is 10 for each 5% the dark modules are off half, past the first, rounded up.
func balancePenalty(dark, total int) int {
	k := (abs(dark*20-total*10)+total-1)/total - 1
	return k * 10
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

/* SVG is the code as a picture with its quiet zone, four modules wide;
 * scale is
 * pixels a module (the picture scales anyway). Black on white, in
 * either theme: a camera wants the contrast. */
func (c *Code) SVG(scale int) string {
	n := c.Size + 8
	var p strings.Builder
	for y := 0; y < c.Size; y++ {
		for x := 0; x < c.Size; x++ {
			if c.Dark[y][x] {
				fmt.Fprintf(&p, "M%d %dh1v1h-1z", x+4, y+4)
			}
		}
	}
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d" shape-rendering="crispEdges">`+
		`<rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="%s"/></svg>`, n, n, n*scale, n*scale, n, n, p.String())
}

// Rows is the code as strings of '1' and '0', for a page to draw and a test to compare.
func (c *Code) Rows() []string {
	out := make([]string, c.Size)
	for y, row := range c.Dark {
		var s strings.Builder
		for _, d := range row {
			if d {
				s.WriteByte('1')
			} else {
				s.WriteByte('0')
			}
		}
		out[y] = s.String()
	}
	return out
}
