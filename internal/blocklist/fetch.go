package blocklist

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

/* MaxBytes caps a single download.
 *
 * The largest widely used blocklists are a few megabytes; 32 is generous
 * and still bounded. Without a cap, a URL that streams indefinitely -- a
 * misconfigured server, a captive portal, or a host that has been replaced
 * by something hostile -- fills the appliance's disk or memory, and the
 * appliance is a router with no attendant.
 */
const MaxBytes = 32 << 20

// FetchTimeout bounds one attempt end to end.
//
// Generous, because these are large files from servers that are sometimes
// slow, and a list that takes a minute is still worth having. Bounded,
// because a fetch that never returns holds its slot for ever.
const FetchTimeout = 2 * time.Minute

// Result is what one fetch produced.
type Result struct {
	// Domains is empty when Unchanged is true -- nothing was downloaded.
	Domains []string
	// Unchanged means the server answered 304: the list is current and
	// the copy on disk still stands. Distinct from a fetch that returned
	// the same names, which cannot be told apart from a change.
	Unchanged bool
	// ETag and Modified are the validators to send next time.
	ETag     string
	Modified string
}

/* ErrTooLarge is returned when a download exceeds MaxBytes.
 *
 * Its own error because the page should say so: "too large" points at the
 * URL, where "unexpected EOF" -- which is what a truncated read looks like
 * otherwise -- points at the network and sends somebody looking in the
 * wrong place.
 */
var ErrTooLarge = errors.New("the list is larger than this panel will download")

/* Fetch downloads a list and parses it.
 *
 * etag and modified come from the last good fetch and are sent back, so an
 * unchanged list costs a 304 rather than a download. Published lists change
 * daily at most and are fetched far more often than that; re-downloading
 * ten megabytes to be told nothing has changed is rude to whoever is
 * hosting it for nothing.
 *
 * The caller supplies the client so a test can substitute one and so the
 * timeout is visible at the call site rather than buried here.
 */
func Fetch(ctx context.Context, client *http.Client, url, etag, modified string) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Result{}, err
	}
	/* Identifying, because a blocklist maintainer seeing a million
	 * requests from a blank user agent has no way to tell what is asking
	 * or to get in touch about it. Several large lists have blocked
	 * unidentified clients for exactly that reason -- which is very
	 * likely what an HTTP 403 on a list means.
	 */
	req.Header.Set("User-Agent", "panel-blocklist/1")
	req.Header.Set("Accept", "text/plain, */*")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if modified != "" {
		req.Header.Set("If-Modified-Since", modified)
	}

	resp, err := client.Do(req)
	if err != nil {
		return Result{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		/* The validators are returned unchanged rather than read from this
		 * response: a 304 need not carry them, and storing an empty one
		 * would make the next request unconditional. */
		return Result{Unchanged: true, ETag: etag, Modified: modified}, nil
	}
	if resp.StatusCode != http.StatusOK {
		// The status is the useful part and the page shows it verbatim --
		// "HTTP 403" tells somebody to look at the URL or the user agent,
		// which is nearly always what it is.
		return Result{}, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	/* Read one byte past the cap so the difference between "exactly at the
	 * limit" and "over it" is visible. A LimitReader alone stops silently
	 * at the boundary and the result is a truncated list that parses
	 * cleanly -- a blocklist missing its last thousand names, with nothing
	 * anywhere saying so.
	 */
	/* Parsed as it arrives (1.189.0), not read whole and copied into a
	 * string first: that held the download twice over beside the names.
	 * The count still sees one byte past the cap. */
	cr := &countingReader{r: io.LimitReader(resp.Body, MaxBytes+1)}
	domains, err := ParseErr(cr)
	if cr.n > MaxBytes {
		return Result{}, ErrTooLarge
	}
	if err != nil {
		return Result{}, err
	}
	if len(domains) == 0 {
		/* A fetch that worked and produced nothing usable is almost always
		 * an error page served with a 200 -- a login wall, a "list moved"
		 * notice, an HTML 404. Treated as a failure so the previous names
		 * survive: replacing a working list with an empty one would turn
		 * somebody else's server misconfiguration into this appliance
		 * quietly blocking nothing.
		 */
		return Result{}, errors.New("the download contained no domains")
	}

	return Result{
		Domains:  domains,
		ETag:     resp.Header.Get("ETag"),
		Modified: resp.Header.Get("Last-Modified"),
	}, nil
}

// countingReader counts what passes through it.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
