package proto

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	in := Request{ID: "abc", Verb: "core.ping", Actor: Actor{User: "admin", UserID: 1}}
	if err := WriteFrame(&buf, in); err != nil {
		t.Fatal(err)
	}
	var out Request
	if err := ReadFrame(&buf, &out); err != nil {
		t.Fatal(err)
	}
	if out.Verb != in.Verb || out.Actor.User != in.Actor.User {
		t.Fatalf("round trip lost data: %+v", out)
	}
}

// A caller must not be able to make the broker allocate arbitrarily by
// claiming a huge frame.
func TestOversizedFrameRefusedBeforeAllocation(t *testing.T) {
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], MaxFrame+1)
	r := bytes.NewReader(hdr[:])

	var out Request
	if err := ReadFrame(r, &out); err != ErrFrameTooLarge {
		t.Fatalf("expected ErrFrameTooLarge, got %v", err)
	}
}

func TestWriteRefusesOversizedPayload(t *testing.T) {
	var buf bytes.Buffer
	big := Request{ID: "x", Verb: "core.ping", Args: []byte(`"` + strings.Repeat("a", MaxFrame) + `"`)}
	if err := WriteFrame(&buf, big); err != ErrFrameTooLarge {
		t.Fatalf("expected ErrFrameTooLarge, got %v", err)
	}
}

func TestTruncatedFrameIsAnError(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteFrame(&buf, Request{ID: "abc", Verb: "core.ping"}); err != nil {
		t.Fatal(err)
	}
	truncated := bytes.NewReader(buf.Bytes()[:6])
	var out Request
	if err := ReadFrame(truncated, &out); err == nil {
		t.Fatal("a truncated frame must not decode as valid")
	}
}
