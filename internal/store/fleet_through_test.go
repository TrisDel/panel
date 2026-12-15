package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

/* Panels seen through another (1.177.0): the nearest telling; a panel
 * paired with this one is not also "seen through"; where it answered
 * itself before where it was told of; and unpairing takes away what it
 * told of. */
func TestPanelsSeenThroughAnother(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	for _, p := range []Peer{{Fingerprint: "b", Cert: []byte{1}, Name: "router"}, {Fingerprint: "c", Cert: []byte{2}, Name: "nas"}} {
		if err := st.PutPeer(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	st.SetThrough(ctx, "b", []Through{{Fingerprint: "d", Cert: []byte{3}, Name: "tv", Address: "10.0.0.9:443", Hops: 2},
		{Fingerprint: "c", Cert: []byte{2}, Name: "nas", Hops: 1}})
	st.SetThrough(ctx, "c", []Through{{Fingerprint: "d", Cert: []byte{3}, Name: "tv", Address: "10.0.0.8:443", Hops: 1}})
	ps, err := st.ThroughPeers(ctx)
	if err != nil || len(ps) != 1 {
		t.Fatalf("%+v %v", ps, err)
	}
	if d := ps[0]; d.Fingerprint != "d" || d.Via != "c" || d.ViaName != "nas" || d.Hops != 2 || d.Address != "10.0.0.8:443" {
		t.Errorf("not the nearest telling, or paired ones among them: %+v", d)
	}
	st.FarSeen(ctx, "d", "192.168.1.9:443", `{"v":1}`, time.Now())
	if d, _ := st.ThroughPeer(ctx, "d"); d.Address != "192.168.1.9:443" || d.Facts != `{"v":1}` || d.LastSeen.IsZero() {
		t.Errorf("where it answered: %+v", d)
	}
	st.DeletePeer(ctx, "c")
	// Gone, not merely hidden: nothing is kept of a pairing that ended.
	var n int
	st.db.QueryRow(`SELECT COUNT(*) FROM fleet_through WHERE via = 'c'`).Scan(&n)
	if n != 0 {
		t.Errorf("%d rows kept from a panel unpaired", n)
	}
	if d, err := st.ThroughPeer(ctx, "d"); err != nil || d.Via != "b" || d.Hops != 3 {
		t.Errorf("after C went: %+v %v", d, err)
	}
	st.DeletePeer(ctx, "b")
	if ps, _ := st.ThroughPeers(ctx); len(ps) != 0 {
		t.Errorf("seen with no chain: %+v", ps)
	}
}
