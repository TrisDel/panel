package owners

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"
)

/* Keeper holds the list for panel-api: the copy on disk read at start,
 * fetched again when it is due (a week after the last good fetch, a day
 * after a failed one), and what happened last, for the page to say.
 *
 * On disk in Dir: the list as downloaded (ip2asn.tsv.gz) and a small file
 * of how its fetches went (ip2asn.json). A new download is written beside
 * the old, read whole, and only then put in its place: a list that does
 * not read leaves the old one answering. */
type Keeper struct {
	Dir    string
	URL    string
	Client *http.Client

	mu    sync.Mutex
	table *Table
	state State
}

// State is how fetching has gone.
type State struct {
	ETag      string    `json:"etag,omitempty"`
	Modified  string    `json:"modified,omitempty"`
	LastTry   time.Time `json:"last_try,omitempty"`
	LastOK    time.Time `json:"last_ok,omitempty"`
	LastError string    `json:"last_error,omitempty"`
	Ranges    int       `json:"ranges"`
}

const (
	listFile  = "ip2asn.tsv.gz"
	stateFile = "ip2asn.json"
)

// Open reads what is on disk; nothing there is not an error, only an empty list until the first fetch.
func (k *Keeper) Open() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if b, err := os.ReadFile(filepath.Join(k.Dir, stateFile)); err == nil {
		json.Unmarshal(b, &k.state)
	}
	t, err := Load(filepath.Join(k.Dir, listFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	k.table = t
	k.state.Ranges = t.Len()
	return nil
}

// Lookup is who holds a, from the list in hand.
func (k *Keeper) Lookup(a netip.Addr) (Owner, bool) {
	k.mu.Lock()
	t := k.table
	k.mu.Unlock()
	return t.Lookup(a)
}

// Now is how fetching has gone, and how many ranges are in hand.
func (k *Keeper) Now() State {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.state
}

// Due says whether to fetch now.
func (k *Keeper) Due(now time.Time) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.state.LastTry.IsZero() {
		return true
	}
	if k.state.LastError != "" || k.table == nil {
		return now.Sub(k.state.LastTry) >= RetryAfter
	}
	return now.Sub(k.state.LastOK) >= Refresh
}

/* Fetch downloads the list if it changed, reads it, and puts it in place.
 * The error is also kept in the state; the old list stays in hand. */
func (k *Keeper) Fetch(ctx context.Context, now time.Time) error {
	k.mu.Lock()
	st := k.state
	k.mu.Unlock()
	err := k.fetch(ctx, &st)
	st.LastTry = now
	if err != nil {
		st.LastError = err.Error()
	} else {
		st.LastError, st.LastOK = "", now
	}
	k.mu.Lock()
	if k.table != nil {
		st.Ranges = k.table.Len()
	}
	k.state = st
	k.mu.Unlock()
	if b, merr := json.MarshalIndent(st, "", "  "); merr == nil {
		os.WriteFile(filepath.Join(k.Dir, stateFile), b, 0o640)
	}
	return err
}

func (k *Keeper) fetch(ctx context.Context, st *State) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	url := k.URL
	if url == "" {
		url = URL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "panel-owners/1")
	k.mu.Lock()
	have := k.table != nil
	k.mu.Unlock()
	if have && st.ETag != "" {
		req.Header.Set("If-None-Match", st.ETag)
	}
	if have && st.Modified != "" {
		req.Header.Set("If-Modified-Since", st.Modified)
	}
	client := k.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && have {
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if err := os.MkdirAll(k.Dir, 0o750); err != nil {
		return err
	}
	tmp := filepath.Join(k.Dir, listFile+".new")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, MaxBytes+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if n > MaxBytes {
		os.Remove(tmp)
		return errors.New("the owner list is larger than this panel will download")
	}
	/* The table in use is let go before the new one is read (1.189.0):
	 * both at once, with the reading's own working memory, was the panel's
	 * largest moment, once a week. Lookups find nothing for the few seconds
	 * the reading takes. The list it came from is still on disk, and is
	 * read again if the new one cannot be. */
	k.mu.Lock()
	k.table = nil
	k.mu.Unlock()
	t, err := Load(tmp)
	if err != nil {
		os.Remove(tmp)
		if old, oerr := Load(filepath.Join(k.Dir, listFile)); oerr == nil {
			k.mu.Lock()
			k.table = old
			k.mu.Unlock()
		}
		return err
	}
	if err := os.Rename(tmp, filepath.Join(k.Dir, listFile)); err != nil {
		os.Remove(tmp)
		return err
	}
	st.ETag, st.Modified = resp.Header.Get("ETag"), resp.Header.Get("Last-Modified")
	k.mu.Lock()
	k.table = t
	k.mu.Unlock()
	return nil
}
