package store

import (
	"context"
	"errors"
	"testing"
)

func TestBlocklistRoundTrip(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()

	// Nothing yet is an empty slice, not nil -- a page mapping over it on
	// a fresh install should get an empty table, not a type error.
	got, err := st.Blocklists(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("expected an empty list, got %#v", got)
	}

	if err := st.AddBlocklist(ctx, "sb", "Steven Black", "https://example.test/hosts"); err != nil {
		t.Fatal(err)
	}
	got, err = st.Blocklists(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("expected one list, got %d", len(got))
	}
	b := got[0]
	if b.ID != "sb" || b.Name != "Steven Black" || !b.Enabled {
		t.Fatalf("stored wrong: %+v", b)
	}
	// Never fetched: no timestamps, no error, no names.
	if !b.LastTry.IsZero() || !b.LastOK.IsZero() || b.LastError != "" || b.Names != 0 {
		t.Fatalf("a list that has never been fetched should say so: %+v", b)
	}
}

func TestAFailedFetchDoesNotEraseTheNames(t *testing.T) {
	/* The behaviour the mockup shows and the reason RecordFetch is shaped
	 * as it is: a list whose fetch failed with HTTP 403 while its names
	 * are still loaded and still blocking.
	 *
	 * Writing names=0 on a failure would put "0 names" beside "could not
	 * fetch", which says the blocking has stopped when it has not -- and
	 * somebody reading that would go looking for an outage that is not
	 * happening.
	 */
	st, _ := testStore(t)
	ctx := context.Background()
	if err := st.AddBlocklist(ctx, "sb", "Steven Black", "https://example.test/hosts"); err != nil {
		t.Fatal(err)
	}

	if err := st.RecordFetch(ctx, "sb", 9214, "\"abc\"", "Mon, 01 Jan 2026 00:00:00 GMT", nil); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordFetch(ctx, "sb", 0, "", "", errors.New("HTTP 403")); err != nil {
		t.Fatal(err)
	}

	b, err := st.Blocklist(ctx, "sb")
	if err != nil {
		t.Fatal(err)
	}
	if b.Names != 9214 {
		t.Fatalf("a failed fetch reduced the name count to %d", b.Names)
	}
	if b.LastError != "HTTP 403" {
		t.Fatalf("the failure was not recorded: %+v", b)
	}
	if b.LastOK.IsZero() {
		t.Fatal("the earlier successful fetch was forgotten")
	}
	if !b.LastTry.After(b.LastOK) && !b.LastTry.Equal(b.LastOK) {
		t.Fatalf("last_try should be at or after last_ok: try=%v ok=%v", b.LastTry, b.LastOK)
	}
	/* And the validators must survive too: clearing them would make the
	 * next attempt an unconditional download of a list that has probably
	 * not changed. */
	if b.ETag == "" {
		t.Fatal("the failed fetch cleared the etag, so the next one cannot be conditional")
	}
}

func TestASuccessfulFetchClearsTheError(t *testing.T) {
	// A list that failed and then recovered must stop reporting the
	// failure, or the page shows an outage that has been over for a day.
	st, _ := testStore(t)
	ctx := context.Background()
	st.AddBlocklist(ctx, "sb", "Steven Black", "https://example.test/hosts")
	st.RecordFetch(ctx, "sb", 0, "", "", errors.New("HTTP 403"))
	st.RecordFetch(ctx, "sb", 100, "", "", nil)

	b, _ := st.Blocklist(ctx, "sb")
	if b.LastError != "" {
		t.Fatalf("the old failure is still reported: %q", b.LastError)
	}
	if b.Names != 100 {
		t.Fatalf("the new count was not stored: %d", b.Names)
	}
}

func TestUnchangedIsNeitherSuccessNorFailure(t *testing.T) {
	/* A 304 means the list is current and nothing was downloaded. Counting
	 * it as a successful fetch would be right about the outcome and wrong
	 * about the names -- none were counted, so writing a count would write
	 * zero over a good one.
	 */
	st, _ := testStore(t)
	ctx := context.Background()
	st.AddBlocklist(ctx, "sb", "Steven Black", "https://example.test/hosts")
	st.RecordFetch(ctx, "sb", 500, "\"v1\"", "", nil)
	st.RecordUnchanged(ctx, "sb")

	b, _ := st.Blocklist(ctx, "sb")
	if b.Names != 500 {
		t.Fatalf("a 304 changed the name count to %d", b.Names)
	}
	if b.LastError != "" {
		t.Fatalf("a 304 is not a failure: %q", b.LastError)
	}
	if b.LastOK.IsZero() {
		t.Fatal("a 304 means the list is current, so last_ok should have moved")
	}
	if b.ETag != "\"v1\"" {
		t.Fatalf("the validator was lost: %q", b.ETag)
	}
}

func TestDisablingKeepsTheList(t *testing.T) {
	// Turning a list off is a decision somebody may reverse. Losing the
	// URL would make the off switch a delete with extra steps.
	st, _ := testStore(t)
	ctx := context.Background()
	st.AddBlocklist(ctx, "sb", "Steven Black", "https://example.test/hosts")
	if err := st.SetBlocklistEnabled(ctx, "sb", false); err != nil {
		t.Fatal(err)
	}
	b, err := st.Blocklist(ctx, "sb")
	if err != nil {
		t.Fatal(err)
	}
	if b.Enabled {
		t.Fatal("the list is still enabled")
	}
	if b.URL == "" {
		t.Fatal("the URL was lost, so it cannot be turned back on")
	}
}

func TestRemoveAndMissing(t *testing.T) {
	st, _ := testStore(t)
	ctx := context.Background()
	st.AddBlocklist(ctx, "sb", "Steven Black", "https://example.test/hosts")
	if err := st.RemoveBlocklist(ctx, "sb"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Blocklist(ctx, "sb"); !errors.Is(err, ErrNoBlocklist) {
		t.Fatalf("expected ErrNoBlocklist, got %v", err)
	}
}

func TestListsKeepTheOrderTheyWereAdded(t *testing.T) {
	/* Ordered by when they were added rather than by name: the page shows
	 * a set somebody has built up, and one that reorders itself when a
	 * list is renamed is harder to keep track of.
	 */
	st, _ := testStore(t)
	ctx := context.Background()
	st.AddBlocklist(ctx, "zeta", "Zeta", "https://example.test/z")
	st.AddBlocklist(ctx, "alpha", "Alpha", "https://example.test/a")

	got, _ := st.Blocklists(ctx)
	if len(got) != 2 || got[0].ID != "zeta" {
		t.Fatalf("expected insertion order, got %v", []string{got[0].ID, got[1].ID})
	}
}
