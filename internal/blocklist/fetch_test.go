package blocklist

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

/* Against a real server rather than a stubbed transport.
 *
 * The things worth testing here are conditional requests, status handling
 * and the size cap -- all of which are the behaviour of net/http plus this
 * code, not of this code alone. A fake transport would test the parts I
 * wrote against my own idea of what a server does, which is the idea most
 * likely to be wrong.
 */

func TestFetchParsesWhatItDownloads(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Last-Modified", "Mon, 01 Jan 2026 00:00:00 GMT")
		w.Write([]byte("0.0.0.0 ads.example.com\n0.0.0.0 tracker.example.net\n"))
	}))
	defer srv.Close()

	got, err := Fetch(context.Background(), srv.Client(), srv.URL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Domains) != 2 {
		t.Fatalf("expected two domains, got %v", got.Domains)
	}
	// The validators have to come back, or the next fetch cannot be
	// conditional.
	if got.ETag != `"v1"` || got.Modified == "" {
		t.Fatalf("the validators were not returned: %+v", got)
	}
}

func TestAnUnchangedListIsNotDownloadedAgain(t *testing.T) {
	/* The reason the validators are stored at all. A published list
	 * changes daily at most and is fetched far more often; downloading ten
	 * megabytes to be told nothing changed is rude to whoever is hosting
	 * it for nothing.
	 */
	var sentETag string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sentETag = r.Header.Get("If-None-Match")
		if sentETag == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Write([]byte("ads.example.com\n"))
	}))
	defer srv.Close()

	got, err := Fetch(context.Background(), srv.Client(), srv.URL, `"v1"`, "")
	if err != nil {
		t.Fatal(err)
	}
	if sentETag != `"v1"` {
		t.Fatalf("the stored validator was not sent: %q", sentETag)
	}
	if !got.Unchanged {
		t.Fatal("a 304 was not reported as unchanged")
	}
	if len(got.Domains) != 0 {
		t.Fatal("nothing was downloaded, so there should be no domains")
	}
	/* And the validators must come back out, because a 304 need not carry
	 * them -- returning empty ones would make the next request
	 * unconditional and undo the whole point. */
	if got.ETag != `"v1"` {
		t.Fatalf("the validator was lost on a 304: %q", got.ETag)
	}
}

func TestAnErrorStatusIsReportedVerbatim(t *testing.T) {
	/* "HTTP 403" is the useful message: it points at the URL or the user
	 * agent, which is nearly always what a 403 on a blocklist is -- several
	 * large lists block unidentified clients. A generic "could not fetch"
	 * sends somebody to look at their network instead.
	 */
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	_, err := Fetch(context.Background(), srv.Client(), srv.URL, "", "")
	if err == nil || err.Error() != "HTTP 403" {
		t.Fatalf("expected HTTP 403, got %v", err)
	}
}

func TestTheFetcherIdentifiesItself(t *testing.T) {
	// A maintainer seeing a million requests from a blank user agent has
	// no way to tell what is asking or to get in touch about it.
	var ua string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ua = r.Header.Get("User-Agent")
		w.Write([]byte("ads.example.com\n"))
	}))
	defer srv.Close()

	if _, err := Fetch(context.Background(), srv.Client(), srv.URL, "", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ua, "panel") {
		t.Fatalf("the fetcher did not identify itself: %q", ua)
	}
}

func TestAListLargerThanTheCapIsRefused(t *testing.T) {
	/* Without a cap, a URL that streams indefinitely fills the appliance's
	 * disk -- and the appliance is a router with nobody watching it.
	 *
	 * Refused with its own error rather than truncated, because a
	 * truncated list parses cleanly: a blocklist quietly missing its last
	 * thousand names, with nothing anywhere saying so.
	 */
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		line := []byte("a-very-long-domain-name-for-padding.example.com\n")
		for written := 0; written < MaxBytes+len(line); written += len(line) {
			if _, err := w.Write(line); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	_, err := Fetch(context.Background(), srv.Client(), srv.URL, "", "")
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}
}

func TestAPageServedWithA200IsAFailure(t *testing.T) {
	/* The commonest silent failure for this kind of fetch: a login wall, a
	 * "list has moved" notice, or an HTML 404, all served with a 200.
	 *
	 * Treated as an error so the caller keeps the previous names.
	 * Accepting it would turn somebody else's server misconfiguration into
	 * this appliance quietly blocking nothing -- which is exactly the
	 * failure nobody notices.
	 */
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("<html><body>Not found</body></html>\n"))
	}))
	defer srv.Close()

	_, err := Fetch(context.Background(), srv.Client(), srv.URL, "", "")
	if err == nil {
		t.Fatal("an HTML error page was accepted as a blocklist")
	}
	if !strings.Contains(err.Error(), "no domains") {
		t.Fatalf("the reason should say what was wrong with it: %v", err)
	}
}

func TestACancelledContextStopsTheFetch(t *testing.T) {
	// A fetch that never returns holds its slot for ever; the caller must
	// be able to give up.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Fetch(ctx, srv.Client(), srv.URL, "", ""); err == nil {
		t.Fatal("a cancelled fetch returned successfully")
	}
}
