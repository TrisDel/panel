package secret

import (
	"encoding/hex"
	"testing"
)

// RFC 1320's test suite, and NT hashes known from elsewhere.
func TestMD4AndTheNTHash(t *testing.T) {
	for in, want := range map[string]string{
		"":                           "31d6cfe0d16ae931b73c59d7e0c089c0",
		"a":                          "bde52cb31de33e46245e05fbdbd6fb24",
		"abc":                        "a448017aaf21d8525fc10ae87aa6729d",
		"message digest":             "d9130a8164549fe818874806e1c7014b",
		"abcdefghijklmnopqrstuvwxyz": "d79e1c308aa5bbcdeea8ed63df412da9",
		"12345678901234567890123456789012345678901234567890123456789012345678901234567890": "e33b4ddc9c38f2199c3e7b164fcc0536",
	} {
		sum := md4([]byte(in))
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Errorf("md4(%q) = %s, want %s", in, got, want)
		}
	}
	for pw, want := range map[string]string{
		"password": "8846F7EAEE8FB117AD06BDD830B7586C",
		"":         "31D6CFE0D16AE931B73C59D7E0C089C0",
	} {
		if got := NTHash(pw); got != want {
			t.Errorf("NTHash(%q) = %s, want %s", pw, got, want)
		}
	}
	if !ValidNTHash(NTHash("x")) || ValidNTHash("8846F7EAEE8FB117AD06BDD830B7586") || ValidNTHash("Z846F7EAEE8FB117AD06BDD830B7586C") {
		t.Error("ValidNTHash")
	}
}
