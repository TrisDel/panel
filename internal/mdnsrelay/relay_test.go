package mdnsrelay

import (
	"bytes"
	"testing"
)

// name is a DNS name's wire form.
func name(labels ...string) []byte {
	var b []byte
	for _, l := range labels {
		b = append(b, byte(len(l)))
		b = append(b, l...)
	}
	return append(b, 0)
}

// query is a home phone's question for _googlecast._tcp.local, QU set,
// with a known answer and an additional record naming the phone.
func query() []byte {
	p := []byte{0x12, 0x34, 0, 0, 0, 2, 0, 1, 0, 0, 0, 1}
	p = append(p, name("_googlecast", "_tcp", "local")...)
	p = append(p, 0, 12, 0x80, 1) // PTR, IN with QU
	p = append(p, 0xc0, 12+12+1)  // _tcp.local, by pointer back into the first
	p = append(p, 0, 12, 0x80, 1)
	ans := append(name("sams-iphone", "local"), 0, 1, 0, 1, 0, 0, 0, 120, 0, 4, 192, 168, 1, 23)
	p = append(p, ans...)
	p = append(p, ans...)
	return p
}

func TestAHomeQuestionGoesInCutDown(t *testing.T) {
	out, way := Relay(query(), true)
	if way != ToIsolated {
		t.Fatalf("way %v", way)
	}
	if !bytes.Equal(out[:12], []byte{0, 0, 0, 0, 0, 2, 0, 0, 0, 0, 0, 0}) {
		t.Fatalf("header % x", out[:12])
	}
	if bytes.Contains(out, []byte("sams-iphone")) || bytes.Contains(out, []byte{192, 168, 1, 23}) {
		t.Fatal("the home's own records went in with the question")
	}
	if !bytes.Contains(out, []byte("_googlecast")) {
		t.Fatal("the question was lost")
	}
	for i := 0; i+3 < len(out); i++ {
		if out[i] == 0 && out[i+1] == 12 && out[i+2]&0x80 != 0 {
			t.Fatal("unicast-response still asked for")
		}
	}
	if q := query(); q[0] != 0x12 {
		t.Fatal("the packet read was changed")
	}
}

func TestOnlyTheRightWaysAreRelayed(t *testing.T) {
	resp := []byte{0, 0, 0x84, 0, 0, 0, 0, 1, 0, 0, 0, 0}
	resp = append(resp, name("Living-Room-TV", "_googlecast", "_tcp", "local")...)
	resp = append(resp, 0, 1, 0x80, 1, 0, 0, 0, 120, 0, 4, 192, 168, 15, 101)
	if out, way := Relay(resp, false); way != ToHome || !bytes.Equal(out, resp) {
		t.Fatalf("an isolated answer: %v", way)
	}
	if _, way := Relay(resp, true); way != Drop {
		t.Fatal("a home answer went into Isolated")
	}
	if _, way := Relay(query(), false); way != Drop {
		t.Fatal("an isolated device's question reached home")
	}
	empty := []byte{0, 0, 0x84, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	if _, way := Relay(empty, false); way != Drop {
		t.Fatal("an empty answer relayed")
	}
}

func TestBadQuestionsAreDropped(t *testing.T) {
	for what, p := range map[string][]byte{
		"short":            {0, 0, 0, 0, 0, 1},
		"no questions":     {0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		"truncated name":   append([]byte{0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0}, 5, 'a', 'b'),
		"forward pointer":  append([]byte{0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0}, 0xc0, 40, 0, 12, 0, 1),
		"self pointer":     append([]byte{0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0}, 0xc0, 12, 0, 12, 0, 1),
		"no type or class": append([]byte{0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0}, name("a")...),
		"not a query":      append([]byte{0, 0, 0x28, 0, 0, 1, 0, 0, 0, 0, 0, 0}, append(name("a"), 0, 1, 0, 1)...),
		"too big":          make([]byte, MaxPacket+1),
	} {
		if _, way := Relay(p, true); way != Drop {
			t.Errorf("%s: relayed", what)
		}
	}
}
