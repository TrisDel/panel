package qr

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

/* The codes are Project Nayuki's reference encoder's (qrcodegen) module
 * for module, the mask it chooses included, and python-qrcode's for each
 * mask forced; every one was read back by a decoder (zxing-cpp) from its
 * picture -- 450 codes, checked once with the scripts in CHANGELOG 1.145.0,
 * and pinned here by each matrix's fingerprint. Text 1 is a Wi-Fi join
 * code; text 8 (300 bytes) is version 13, text 9 (1460 bytes) version 32: version
 * information, a 16-bit count, blocks of two lengths, the one version
 * whose alignment step is not the formula's. */
var golden = []struct {
	text, mask, version, chosen int
	sum                         string
}{
	{0, -1, 1, 5, "e8ab680854e4019c"},
	{1, -1, 3, 3, "2469f2ffd302e8a1"},
	{1, 0, 3, 0, "3d4e44343709dafb"},
	{1, 1, 3, 1, "5b195f2add2aff56"},
	{1, 2, 3, 2, "6dcd9cfcb90367a6"},
	{1, 3, 3, 3, "2469f2ffd302e8a1"},
	{1, 4, 3, 4, "58632cd42fbe8427"},
	{1, 5, 3, 5, "933a013bed306b20"},
	{1, 6, 3, 6, "4dffc4fc86fa001b"},
	{1, 7, 3, 7, "3b8a465dcb42f15e"},
	{2, -1, 1, 2, "af5d013c3827d452"},
	{3, -1, 3, 0, "a732c7ef1a532463"},
	{4, -1, 4, 2, "27703a5dbdc4e83c"},
	{5, -1, 7, 2, "f5d4236e39feff61"},
	{6, -1, 10, 2, "912c1dec118120c4"},
	{7, -1, 12, 1, "a4ac92c333a346e6"},
	{8, -1, 13, 2, "393388e4b12651d4"},
	{9, -1, 32, 2, "4463680ecac402b8"},
	{9, 0, 32, 0, "0cb1b2e83fde563b"},
	{9, 1, 32, 1, "9c099af24e62804c"},
	{9, 2, 32, 2, "4463680ecac402b8"},
	{9, 3, 32, 3, "9bc4424db04836a0"},
	{9, 4, 32, 4, "e17cc792b447da57"},
	{9, 5, 32, 5, "df56849f33d48bda"},
	{9, 6, 32, 6, "872077818c1767d0"},
	{9, 7, 32, 7, "15cf066505026707"},
	{10, -1, 2, 3, "1a3bf651756b69b2"},
	{11, -1, 5, 7, "421b9869b63ae7e2"},
	{12, -1, 7, 0, "b3627a82b5cdafc5"},
	{13, -1, 9, 4, "653bfd6c9caaf73a"},
	{14, -1, 10, 0, "1edb24314cfc72ae"},
	{15, -1, 4, 1, "cf424aa8461a7fb0"},
	{16, -1, 6, 4, "9eb4ca72365e6b67"},
	{17, -1, 8, 0, "fa262ec844a0c62c"},
	{18, -1, 9, 3, "50929e8bf8e93248"},
	{19, -1, 10, 2, "1b5b9dfc851234b4"},
	{20, -1, 5, 2, "ab13f55ae868b723"},
	{21, -1, 7, 3, "1d8fdd3f5d5e3b33"},
	{22, -1, 8, 3, "f48558d45fa4a515"},
	{23, -1, 10, 2, "a4689f2414e85229"},
	{24, -1, 3, 3, "e24b2ba28e8a50ee"},
	{25, -1, 6, 2, "e11c2644be7a4cfa"},
	{26, -1, 8, 1, "3e4e9c86a9c22eda"},
	{27, -1, 9, 0, "a05341760bf1b0cd"},
	{28, -1, 10, 1, "23cd1665292ece4b"},
	{29, -1, 5, 1, "d6837123c6ceeb9c"},
	{30, -1, 6, 2, "e001b886c3fc56e7"},
	{31, -1, 8, 1, "95d8d8d1c22df1cd"},
	{32, -1, 9, 2, "5933f0854dddd96e"},
	{33, -1, 2, 2, "93931f48e0028ff1"},
	{34, -1, 5, 4, "fe8d095a99ab9284"},
	{35, -1, 7, 4, "aa9a563b01a80d50"},
	{36, -1, 9, 3, "bff79b356ccc654c"},
	{37, -1, 10, 1, "5114ca2d3c8f8a09"},
	{38, -1, 4, 3, "d0944d89cd45f06e"},
	{39, -1, 6, 2, "f1e29a659a0cace1"},
	{40, -1, 8, 0, "a95f969e407a8b9a"},
	{41, -1, 9, 1, "9873895624eda776"},
	{42, -1, 10, 4, "b6dd275e8211c9f3"},
	{43, -1, 5, 3, "36c81c0ff6366ce4"},
	{44, -1, 7, 4, "21fe9242d14dbccc"},
	{45, -1, 8, 2, "3f3475de7a2a5a58"},
	{46, -1, 10, 2, "b31c14076ad5d7bc"},
	{47, -1, 3, 2, "68688643f8a122f1"},
	{48, -1, 6, 4, "4da9b95c9445833c"},
	{49, -1, 8, 3, "0da0e03a21c442bf"},
}

// The balance of dark and light: 10 a step of 5% past the first, rounded up.
func TestBalance(t *testing.T) {
	for _, c := range [][3]int{{220, 441, 0}, {100, 441, 50}, {0, 441, 90}, {441, 441, 90}, {199, 441, 0}, {243, 441, 10}} {
		if got := balancePenalty(c[0], c[1]); got != c[2] {
			t.Errorf("%d of %d dark: %d, not %d", c[0], c[1], got, c[2])
		}
	}
}

func TestTheCodesAreTheStandards(t *testing.T) {
	texts := dumpTexts()
	for _, g := range golden {
		c, err := encode([]byte(texts[g.text]), g.mask)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(strings.Join(c.Rows(), "\n")))
		if got := hex.EncodeToString(sum[:])[:16]; got != g.sum || c.Version != g.version || c.Mask != g.chosen {
			t.Errorf("text %d mask %d: version %d mask %d %s, not version %d mask %d %s", g.text, g.mask, c.Version, c.Mask, got, g.version, g.chosen, g.sum)
		}
	}
	if _, err := Encode(strings.Repeat("x", 2400)); err != ErrTooLong {
		t.Errorf("too long: %v", err)
	}
	c, _ := Encode("WIFI:T:WPA;S:Thuis;P:correct horse;;")
	svg := c.SVG(4)
	if !strings.HasPrefix(svg, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 37 37" width="148" height="148"`) || !strings.Contains(svg, "M4 4h1v1h-1z") {
		t.Errorf("the picture: %.200s", svg)
	}
}
