-- Panels seen through another (1.177.0; design/appliances.md, decisions
-- 334-336). A paired panel says which panels it sees -- those paired with
-- it, and those it sees through others in turn -- and this one sees them
-- too, "see" and nothing more.
--
-- A row is one panel as one paired panel (via) told of it, with its key, so
-- it can be met and pinned as a paired one is, and how many panels away it
-- is from here. Each paired panel's rows are replaced whole at each telling;
-- unpairing it takes them away, which is how an introduction ends with the
-- chain (336). A panel told of by two is seen through the nearer.
CREATE TABLE fleet_through (
    fingerprint TEXT    NOT NULL,
    via         TEXT    NOT NULL,              -- the paired panel that told of it
    cert        BLOB    NOT NULL,
    name        TEXT    NOT NULL DEFAULT '',
    address     TEXT    NOT NULL DEFAULT '',   -- where via reaches it: host:port, or relay:<name>
    hops        INTEGER NOT NULL,              -- 2: paired with a panel paired with this one
    PRIMARY KEY (fingerprint, via)
);

-- What a panel seen through another last said, and where it last answered
-- this one directly: kept apart from the rows above, which are replaced at
-- every telling.
CREATE TABLE fleet_far (
    fingerprint TEXT PRIMARY KEY,
    address     TEXT    NOT NULL DEFAULT '',
    last_seen   INTEGER NOT NULL DEFAULT 0,
    facts       TEXT    NOT NULL DEFAULT '',
    facts_at    INTEGER NOT NULL DEFAULT 0
);
