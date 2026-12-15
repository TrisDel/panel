package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"panel/internal/blocklist"
	"panel/internal/broker/proto"
	"panel/internal/httpx"
	"panel/internal/store"
)

/* Blocklists live here rather than in the broker, and the split follows
 * the tiers rather than fighting them.
 *
 * Downloading a file and remembering what happened needs no privilege, and
 * the database is this tier's -- the broker has no store, deliberately.
 * Writing the rendered lists where dnsmasq reads them, and restarting it,
 * does need privilege and goes through the broker's commit path like every
 * other configuration change.
 */

/* defaultLists are the lists a fresh appliance knows about, off until
 * somebody turns them on.
 *
 * Off by default because blocking is a decision the owner makes. An
 * appliance that silently stops resolving names out of the box is
 * surprising in the worst way: something does not load, and nothing on the
 * machine volunteers that it was deliberate.
 *
 * Present by default because the alternative -- an empty page and a URL
 * field -- asks somebody to know which lists are reputable, and getting
 * that wrong means either no blocking or a list that breaks things.
 */
var defaultLists = []struct{ id, name, url string }{
	{
		id:   "stevenblack",
		name: "Steven Black \u2014 ads and tracking",
		url:  "https://raw.githubusercontent.com/StevenBlack/hosts/master/hosts",
	},
	{
		id:   "oisd-small",
		name: "OISD small",
		url:  "https://small.oisd.nl/domainswild",
	},
}

// BlocklistRefresh is how often lists are re-fetched.
//
// Daily: published lists change once a day at most, and the conditional
// request means an unchanged one costs a 304 rather than a download. More
// often would be asking somebody else's server for nothing; less often and
// a newly blocked domain takes a week to arrive.
const BlocklistRefresh = 24 * time.Hour

// blocklistIDRE constrains an id: it becomes a filename under the
// blocklist directory, so it must not contain a path separator or a dot
// that could climb out of it.
var blocklistIDRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// ensureDefaultBlocklists adds the default set on a machine that has none.
//
// Only when the table is empty. A person who has removed a default list
// has said something, and putting it back on every restart would be the
// panel arguing with them.
func (s *Server) ensureDefaultBlocklists(ctx context.Context) {
	lists, err := s.cfg.Store.Blocklists(ctx)
	if err != nil || len(lists) > 0 {
		return
	}
	for _, d := range defaultLists {
		if err := s.cfg.Store.AddBlocklist(ctx, d.id, d.name, d.url); err != nil {
			s.cfg.Logger.Printf("blocklists: could not add %s: %v", d.id, err)
			return
		}
		// Off, per the note above.
		if err := s.cfg.Store.SetBlocklistEnabled(ctx, d.id, false); err != nil {
			s.cfg.Logger.Printf("blocklists: could not disable %s: %v", d.id, err)
		}
	}
	s.cfg.Logger.Printf("blocklists: added %d default lists, all off", len(defaultLists))
}

func (s *Server) handleBlocklists(w http.ResponseWriter, r *http.Request) {
	lists, err := s.cfg.Store.Blocklists(r.Context())
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "store", "Could not read the blocklists.")
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{
		"lists": lists,
		// So the page can say when the next automatic fetch is due
		// without knowing the constant.
		"refresh_hours": int(BlocklistRefresh.Hours()),
	})
}

func (s *Server) handleAddBlocklist(w http.ResponseWriter, r *http.Request) {
	var a struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "bad_request", "Expected a name and a URL.")
		return
	}
	a.Name = strings.TrimSpace(a.Name)
	a.URL = strings.TrimSpace(a.URL)
	if a.Name == "" {
		httpx.Fail(w, http.StatusBadRequest, "bad_request", "The list needs a name.")
		return
	}
	/* http and https only. A file:// URL would have the panel read a
	 * local file as though it were a downloaded list, which is a way to
	 * turn "add a blocklist" into "read any file this process can" -- and
	 * the rendered result is visible on the page.
	 */
	if !strings.HasPrefix(a.URL, "http://") && !strings.HasPrefix(a.URL, "https://") {
		httpx.Fail(w, http.StatusBadRequest, "bad_request",
			"The URL must start with http:// or https://.")
		return
	}

	id := slugFor(a.Name)
	if id == "" {
		httpx.Fail(w, http.StatusBadRequest, "bad_request",
			"The name needs at least one letter or digit.")
		return
	}
	// Collisions get a suffix rather than an error: two lists called
	// "ads" is a reasonable thing to do and not worth refusing.
	existing, _ := s.cfg.Store.Blocklists(r.Context())
	taken := map[string]bool{}
	for _, b := range existing {
		taken[b.ID] = true
	}
	base := id
	for n := 2; taken[id]; n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}

	if err := s.cfg.Store.AddBlocklist(r.Context(), id, a.Name, a.URL); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "store", "Could not add the list.")
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"id": id})
}

// slugFor turns a name into an id that is safe as a filename.
func slugFor(name string) string {
	var b strings.Builder
	last := byte('-')
	for i := 0; i < len(name) && b.Len() < 32; i++ {
		c := name[i]
		switch {
		case c >= 'A' && c <= 'Z':
			c += 'a' - 'A'
			fallthrough
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			b.WriteByte(c)
			last = c
		default:
			if last != '-' {
				b.WriteByte('-')
				last = '-'
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if !blocklistIDRE.MatchString(out) {
		return ""
	}
	return out
}

func (s *Server) handleBlocklistAction(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !blocklistIDRE.MatchString(id) {
		httpx.Fail(w, http.StatusBadRequest, "bad_request", "That is not a list id.")
		return
	}
	var a struct {
		Action  string `json:"action"`
		Enabled *bool  `json:"enabled"`
	}
	json.NewDecoder(r.Body).Decode(&a)

	switch a.Action {
	case "remove":
		if err := s.cfg.Store.RemoveBlocklist(r.Context(), id); err != nil {
			httpx.Fail(w, http.StatusInternalServerError, "store", "Could not remove the list.")
			return
		}
		// The rendered file goes too, or its names stay blocked by a list
		// nothing lists any more -- and the resolver is told, or they stay
		// blocked anyway until something restarts it.
		os.Remove(s.blocklistFile(id))
		os.Remove(s.blocklistFile(id) + ".paused")
		s.reloadResolver(r.Context())
	case "enable":
		if a.Enabled == nil {
			httpx.Fail(w, http.StatusBadRequest, "bad_request", "enabled must be true or false.")
			return
		}
		if err := s.cfg.Store.SetBlocklistEnabled(r.Context(), id, *a.Enabled); err != nil {
			httpx.Fail(w, http.StatusInternalServerError, "store", "Could not change the list.")
			return
		}
		if *a.Enabled {
			/* Turned on: fetch it now rather than waiting for the ticker.
			 * Somebody who has just enabled a list expects it to start
			 * blocking, not to start blocking tomorrow. fetchOne reloads
			 * the resolver itself when it succeeds. */
			s.fetchOne(r.Context(), id)
		} else {
			/* Turned off: the file goes, so the names stop being blocked.
			 * The list itself is kept -- that is the difference between
			 * off and removed. */
			os.Remove(s.blocklistFile(id))
			os.Remove(s.blocklistFile(id) + ".paused")
			s.reloadResolver(r.Context())
		}
	case "refresh":
		s.fetchOne(r.Context(), id)
	default:
		httpx.Fail(w, http.StatusBadRequest, "bad_request",
			"action must be remove, enable or refresh.")
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleRefreshBlocklists fetches every enabled list now.
func (s *Server) handleRefreshBlocklists(w http.ResponseWriter, r *http.Request) {
	/* Synchronous, deliberately. Two or three lists take a few seconds and
	 * the page has just asked for them; answering immediately and leaving
	 * the work running means the page must poll to find out what happened,
	 * and a failure would arrive with nothing to attach it to.
	 */
	s.refreshBlocklists(r.Context())
	httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

// blocklistFile is where one list's rendered directives live.
func (s *Server) blocklistFile(id string) string {
	return filepath.Join(s.cfg.BlocklistDir, id+".conf")
}

/* refreshBlocklists fetches every enabled list and writes what it got.
 *
 * Each list is independent: one failing must not stop the others, and its
 * own previous file stays where it is. That is the behaviour the mockup
 * shows -- "the malware list returned HTTP 403 six hours ago, the other
 * three are still loaded, so blocking never stopped" -- and it falls out
 * of writing per list rather than rendering one combined file.
 */
func (s *Server) refreshBlocklists(ctx context.Context) {
	lists, err := s.cfg.Store.Blocklists(ctx)
	if err != nil {
		return
	}
	for _, b := range lists {
		if !b.Enabled {
			continue
		}
		s.fetchOne(ctx, b.ID)
	}
}

func (s *Server) fetchOne(ctx context.Context, id string) {
	b, err := s.cfg.Store.Blocklist(ctx, id)
	if err != nil {
		return
	}

	got, err := blocklist.Fetch(ctx, http.DefaultClient, b.URL, b.ETag, b.Modified)
	if err != nil {
		/* Recorded and left. The file from the last good fetch stays on
		 * disk and those names stay blocked -- see the note on
		 * RecordFetch. Removing it would turn a transient 403 into a hole
		 * in the blocking that nobody asked for. */
		s.cfg.Store.RecordFetch(ctx, id, 0, "", "", err)
		s.cfg.Logger.Printf("blocklists: %s: %v", id, err)
		return
	}
	if got.Unchanged {
		s.cfg.Store.RecordUnchanged(ctx, id)
		return
	}

	if err := os.MkdirAll(s.cfg.BlocklistDir, 0o755); err != nil {
		s.cfg.Store.RecordFetch(ctx, id, 0, "", "", storeErr(err, s.cfg.BlocklistDir))
		return
	}
	/* Written to a temporary file and renamed, because dnsmasq may read
	 * this at any moment -- a reload during a partial write would load
	 * half a list, and dnsmasq would not report anything wrong. Written
	 * as it is rendered (1.189.0), not built whole in memory first. */
	tmp := s.blocklistFile(id) + ".new"
	if err := writeBlocklist(tmp, b.Name, got.Domains); err != nil {
		os.Remove(tmp)
		s.cfg.Store.RecordFetch(ctx, id, 0, "", "", storeErr(err, s.cfg.BlocklistDir))
		return
	}
	/* Set aside while ads are let through (1.125.0, the household page):
	 * a list fetched in those fifteen minutes would otherwise start
	 * blocking again before they are up. */
	dst := s.blocklistFile(id)
	if s.adsPaused(ctx) {
		dst += ".paused"
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		s.cfg.Store.RecordFetch(ctx, id, 0, "", "", storeErr(err, s.cfg.BlocklistDir))
		return
	}

	s.cfg.Store.RecordFetch(ctx, id, len(got.Domains), got.ETag, got.Modified, nil)
	s.cfg.Logger.Printf("blocklists: %s: %d names", id, len(got.Domains))
	s.reloadResolver(ctx)
}

/* reloadResolver asks dnsmasq to re-read the blocklist directory.
 *
 * Without this a fetched list sits on disk doing nothing until something
 * else restarts the resolver -- which is how it was until 1.15.3: the
 * files were written correctly, the page reported the right name counts,
 * and not one of those names was actually blocked.
 *
 * SIGHUP rather than a restart. It does not re-read the main configuration
 * (measured at 1.12.0) but it does re-read conf-dir and clear the cache,
 * which is exactly what a blocklist change needs -- and it leaves DHCP
 * answering throughout. The cache clear is wanted rather than tolerated: a
 * name just added to a list would otherwise keep resolving until its TTL
 * ran out.
 *
 * Through the broker because signalling a root process is not something
 * this tier can do. Failures are logged and not returned: the fetch
 * succeeded and the names are on disk, so the honest report is that the
 * list updated and the resolver has not picked it up yet.
 */
func (s *Server) reloadResolver(ctx context.Context) {
	if s.cfg.Broker == nil {
		return
	}
	var out map[string]any
	err := s.cfg.Broker.Call(ctx, "dns.blocklist.reload", map[string]any{},
		proto.Actor{User: "panel", RemoteAddr: "local"}, &out)
	if err != nil {
		s.cfg.Logger.Printf("blocklists: could not ask the resolver to reload: %v", err)
		return
	}
	if ok, _ := out["ok"].(bool); !ok {
		s.cfg.Logger.Printf("blocklists: the resolver did not reload: %v", out["problem"])
	}
}

/* blocklistsDue reports the lists whose last attempt is older than the
 * refresh interval.
 *
 * On last_try rather than last_ok: a list that has been failing for a week
 * should be retried daily, not hammered every time the ticker fires.
 */
func blocklistsDue(lists []store.Blocklist, now time.Time) []store.Blocklist {
	var out []store.Blocklist
	for _, b := range lists {
		if !b.Enabled {
			continue
		}
		if b.LastTry.IsZero() || now.Sub(b.LastTry) >= BlocklistRefresh {
			out = append(out, b)
		}
	}
	return out
}

// refreshDueBlocklists is the housekeeping tick.
func (s *Server) refreshDueBlocklists(ctx context.Context) {
	lists, err := s.cfg.Store.Blocklists(ctx)
	if err != nil {
		return
	}
	for _, b := range blocklistsDue(lists, time.Now()) {
		s.fetchOne(ctx, b.ID)
	}
}

/* storeErr says what a filesystem failure actually means.
 *
 * The raw error is a Go path error -- "open /var/db/panel/blocklists/
 * x.conf.new: permission denied" -- shown on the page beside "Could not
 * fetch", which reads as a problem with the download. It is not: the
 * download worked and the panel cannot write what it got.
 *
 * That happened on a real machine. A directory created as root by a
 * version of the broker that no longer exists left panel-api unable to
 * write, and the page reported it faithfully in a way that pointed at the
 * network.
 */
func storeErr(err error, dir string) error {
	if errors.Is(err, fs.ErrPermission) {
		return fmt.Errorf("the list downloaded, but the panel cannot write to %s "+
			"-- it should belong to the account panel-api runs as", dir)
	}
	if errors.Is(err, syscall.ENOSPC) {
		return fmt.Errorf("the list downloaded, but there is no room left on the disk")
	}
	return fmt.Errorf("the list downloaded, but could not be saved: %w", err)
}

// writeBlocklist renders a list into path, which it creates or empties.
func writeBlocklist(path, name string, domains []string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if err := blocklist.RenderTo(f, name, domains); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
