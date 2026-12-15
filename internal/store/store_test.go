package store

import "testing"

// The machine this runs on loses power, so a transaction reported as committed
// has to be on the disk rather than in a log waiting to be flushed.
//
// WAL survives a power cut at NORMAL too -- the database will not be corrupt --
// but the last few commits can be gone, which for this database means an audit
// entry or a role grant quietly not having happened.
func TestCommittedWorkIsFlushed(t *testing.T) {
	s, _ := testStore(t)

	var mode, sync string
	if err := s.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow("PRAGMA synchronous").Scan(&sync); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Errorf("journal_mode is %q, want wal", mode)
	}
	// 2 is FULL. NORMAL is 1 and does not flush the write-ahead log on commit.
	if sync != "2" {
		t.Errorf("synchronous is %q, want 2 (FULL): a commit that is not flushed "+
			"can be lost to a power cut with nothing saying so", sync)
	}
}
