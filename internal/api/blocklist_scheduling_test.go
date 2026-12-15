package api

import (
	"testing"
	"time"

	"panel/internal/store"
)

func TestOnlyEnabledListsAreFetched(t *testing.T) {
	// A list turned off is a decision. Fetching it anyway would download
	// somebody else's file for no reason and make the off switch look
	// like it had not worked.
	now := time.Now()
	lists := []store.Blocklist{
		{ID: "on", Enabled: true},
		{ID: "off", Enabled: false},
	}
	due := blocklistsDue(lists, now)
	if len(due) != 1 || due[0].ID != "on" {
		t.Fatalf("expected only the enabled list, got %v", ids(due))
	}
}

func TestAListNeverFetchedIsDue(t *testing.T) {
	lists := []store.Blocklist{{ID: "new", Enabled: true}}
	if len(blocklistsDue(lists, time.Now())) != 1 {
		t.Fatal("a list that has never been fetched should be due")
	}
}

func TestAFreshlyFetchedListIsNotDue(t *testing.T) {
	now := time.Now()
	lists := []store.Blocklist{{ID: "x", Enabled: true, LastTry: now.Add(-time.Hour)}}
	if len(blocklistsDue(lists, now)) != 0 {
		t.Fatal("a list fetched an hour ago should not be due")
	}
}

func TestAFailingListIsRetriedDailyNotConstantly(t *testing.T) {
	/* Due is judged on last_try, not last_ok. A list that has been failing
	 * for a week has no last_ok at all, or an old one -- and using that
	 * would make it due on every tick, so a dead URL would be requested
	 * every hour for ever.
	 */
	now := time.Now()
	failing := store.Blocklist{
		ID: "broken", Enabled: true,
		LastTry:   now.Add(-2 * time.Hour),
		LastOK:    now.Add(-7 * 24 * time.Hour),
		LastError: "HTTP 403",
	}
	if len(blocklistsDue([]store.Blocklist{failing}, now)) != 0 {
		t.Fatal("a list that failed two hours ago should wait, not be retried at once")
	}
	failing.LastTry = now.Add(-25 * time.Hour)
	if len(blocklistsDue([]store.Blocklist{failing}, now)) != 1 {
		t.Fatal("a list last tried yesterday should be due again")
	}
}

func TestSlugsAreSafeAsFilenames(t *testing.T) {
	/* The id becomes a filename in the blocklist directory, so a name
	 * containing a slash or dots must not produce one that climbs out of
	 * it.
	 */
	for _, c := range []struct{ in, want string }{
		{"Steven Black — ads", "steven-black-ads"},
		{"OISD small", "oisd-small"},
		{"../../etc/passwd", "etc-passwd"},
		{"a/b/c", "a-b-c"},
		{"...", ""},
		{"", ""},
		{"!!!", ""},
	} {
		if got := slugFor(c.in); got != c.want {
			t.Errorf("slugFor(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	for _, bad := range []string{"../../etc/passwd", "a/b", "x.conf"} {
		got := slugFor(bad)
		if got != "" && (len(got) == 0 || got != sanitised(got)) {
			t.Errorf("slugFor(%q) produced %q, which is not a safe filename", bad, got)
		}
	}
}

// sanitised is what a safe id looks like: lowercase, digits and hyphens.
func sanitised(s string) string {
	out := []rune{}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			out = append(out, r)
		}
	}
	return string(out)
}

func ids(list []store.Blocklist) []string {
	out := []string{}
	for _, b := range list {
		out = append(out, b.ID)
	}
	return out
}
