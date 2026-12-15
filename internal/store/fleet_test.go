package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestPeersAndCodes(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	now := time.Now()

	if err := st.PutPeer(ctx, Peer{Fingerprint: "ab", Cert: []byte{1}, Name: "nas", Address: "10.0.0.5:443", PairedBy: "robin"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PeerSeen(ctx, "ab", "", "10.0.0.6:443", `{"x":1}`, now); err != nil {
		t.Fatal(err)
	}
	p, err := st.Peer(ctx, "ab")
	if err != nil || p.Name != "nas" || p.Address != "10.0.0.6:443" || p.Facts != `{"x":1}` || p.LastSeen.IsZero() {
		t.Errorf("%+v %v", p, err)
	}
	if gone, _ := st.DeletePeer(ctx, "ab"); !gone {
		t.Error("not forgotten")
	}
	if _, err := st.Peer(ctx, "ab"); err != ErrNoPeer {
		t.Error(err)
	}

	st.PutCode(ctx, "OLDCODE", "a", now)
	st.PutCode(ctx, "K7QM2XWD9F", "a", now)
	if c, _, ok, _ := st.CurrentCode(ctx, now); !ok || c != "K7QM2XWD9F" {
		t.Errorf("a new code does not end the old: %s", c)
	}
	for i := 0; i < CodeTries-1; i++ {
		st.MissCode(ctx, "K7QM2XWD9F")
	}
	if _, _, ok, _ := st.CurrentCode(ctx, now); !ok {
		t.Errorf("spent after %d misses", CodeTries-1)
	}
	st.MissCode(ctx, "K7QM2XWD9F")
	if _, _, ok, _ := st.CurrentCode(ctx, now); ok {
		t.Errorf("not spent after %d", CodeTries)
	}
	st.PutCode(ctx, "K7QM2XWD9F", "a", now)
	if _, _, ok, _ := st.CurrentCode(ctx, now.Add(11*time.Minute)); ok {
		t.Error("valid after ten minutes")
	}
}

// The expiry a code is made with is the one read back (1.110.1).
func TestACodesExpiryReadsBackTheSame(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Date(2026, 9, 30, 12, 0, 7, 482_000_000, time.UTC)
	exp, err := st.PutCode(context.Background(), "K7QM2XWD9F", "robin", now)
	if err != nil {
		t.Fatal(err)
	}
	_, got, ok, err := st.CurrentCode(context.Background(), now)
	if err != nil || !ok || !got.Equal(exp) {
		t.Errorf("made with %v, read back %v (%v %v)", exp, got, ok, err)
	}
}
