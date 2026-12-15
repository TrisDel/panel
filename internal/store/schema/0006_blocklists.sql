-- Blocklists the panel fetches and feeds to the resolver.
--
-- The domains themselves are not here. A list is tens of thousands of
-- names, the resolver reads them from a file on disk, and storing a second
-- copy in SQLite would mean two things that can disagree about what is
-- being blocked. What is stored is what the panel needs to decide *when to
-- fetch* and what to tell somebody about a list: where it came from, how
-- it went last time, and how many names it produced.
CREATE TABLE blocklists (
    -- A monotonic sequence, which is what actually orders the page.
    --
    -- added_ts below is seconds, and lists added in the same second -- the
    -- default set on a fresh install, all at once -- are indistinguishable
    -- by it. Ordering then falls to whatever tiebreaker is chosen, which
    -- is alphabetical by id and therefore arbitrary. A person who adds a
    -- list expects it at the end, not sorted into the middle.
    seq         INTEGER PRIMARY KEY AUTOINCREMENT,
    id          TEXT NOT NULL UNIQUE,
    name        TEXT NOT NULL,
    url         TEXT NOT NULL,
    enabled     INTEGER NOT NULL DEFAULT 1,

    -- The last attempt, whether or not it worked.
    last_try_ts INTEGER,
    -- The last attempt that produced a usable list. Separate from
    -- last_try_ts because the interesting sentence is "fetched six hours
    -- ago, and the attempt twenty minutes ago failed" -- one timestamp
    -- cannot say that.
    last_ok_ts  INTEGER,
    -- Why the last attempt failed, empty when it did not. The mockup shows
    -- "Could not fetch - HTTP 403" against a list whose names are still
    -- loaded, which is exactly the state this pair of columns describes.
    last_error  TEXT NOT NULL DEFAULT '',

    -- How many names the last good fetch produced. Kept so the page can
    -- show it without reading the rendered file, and so a fetch that
    -- returns far fewer names than last time is visible.
    names       INTEGER NOT NULL DEFAULT 0,

    -- The HTTP validators from the last good fetch, sent back on the next
    -- one. A published blocklist changes daily at most, and re-downloading
    -- ten megabytes to be told nothing changed is rude to whoever is
    -- hosting it for nothing.
    etag        TEXT NOT NULL DEFAULT '',
    modified    TEXT NOT NULL DEFAULT '',

    added_ts    INTEGER NOT NULL
);
