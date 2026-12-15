package store

import (
	"context"
	"testing"
)

func TestAuditTextSearch(t *testing.T) {
	s, _ := testStore(t)
	ctx := context.Background()

	for _, e := range []AuditEntry{
		{Actor: "robin", Action: "fw.commit", Target: "ruleset", Detail: "opened tcp/443"},
		{Actor: "jo", Action: "user.add", Target: "kim", Detail: "role operator"},
		{Actor: "robin", Action: "vpn.peer.set", Target: "laptop", Detail: "changed keepalive"},
		{Actor: "jo", Action: "dns.commit", Target: "resolver", Detail: "cache 100% full"},
	} {
		if err := s.Audit(ctx, e); err != nil {
			t.Fatal(err)
		}
	}

	find := func(text string) []AuditEntry {
		got, err := s.ListAudit(ctx, AuditQuery{Text: text})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	if n := len(find("keepalive")); n != 1 {
		t.Errorf("searching the detail found %d, want 1", n)
	}
	if n := len(find("robin")); n != 2 {
		t.Errorf("searching the actor found %d, want 2", n)
	}
	if n := len(find("commit")); n != 2 {
		t.Errorf("a partial action match found %d, want 2", n)
	}
	if n := len(find("laptop")); n != 1 {
		t.Errorf("searching the target found %d, want 1", n)
	}

	/* A percent sign is a LIKE wildcard. Without escaping, "100%" becomes
	 * "%100%%" and matches every row -- a search box that silently ignores
	 * part of what was typed. */
	if n := len(find("100%")); n != 1 {
		t.Errorf("searching for a literal percent found %d, want 1", n)
	}
	if n := len(find("%")); n != 1 {
		t.Errorf("a bare percent matched %d rows; it should match only the one containing one", n)
	}
	if n := len(find("nothing here")); n != 0 {
		t.Errorf("a miss found %d", n)
	}
}

func TestAuditPagesBackwards(t *testing.T) {
	/* The cursor, which the page needs to show more without re-reading
	 * what it already has. */
	s, _ := testStore(t)
	ctx := context.Background()
	for i := 0; i < 25; i++ {
		if err := s.Audit(ctx, AuditEntry{Actor: "t", Action: "test", Target: "x"}); err != nil {
			t.Fatal(err)
		}
	}

	first, err := s.ListAudit(ctx, AuditQuery{Limit: 10})
	if err != nil || len(first) != 10 {
		t.Fatalf("first page: %d entries, %v", len(first), err)
	}
	next, err := s.ListAudit(ctx, AuditQuery{Limit: 10, Before: first[len(first)-1].ID})
	if err != nil || len(next) != 10 {
		t.Fatalf("second page: %d entries, %v", len(next), err)
	}
	if next[0].ID >= first[len(first)-1].ID {
		t.Error("the second page overlaps the first")
	}
}
