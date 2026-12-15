-- What one panel asks of another (1.180.0; design/appliances.md, decisions
-- 352-358): a fixed address and a name from the router, first. A row is a
-- request as this panel knows it: one it was asked ('in'), or one it asked
-- ('out'). The id is the asker's, the same on both panels.
CREATE TABLE fleet_requests (
    id          TEXT    NOT NULL,
    direction   TEXT    NOT NULL,                 -- 'in' or 'out'
    peer        TEXT    NOT NULL,                 -- the other panel's key
    peer_name   TEXT    NOT NULL DEFAULT '',
    kind        TEXT    NOT NULL,                 -- 'address'
    name        TEXT    NOT NULL DEFAULT '',      -- the name asked for
    address     TEXT    NOT NULL DEFAULT '',      -- the address it is to keep
    mac         TEXT    NOT NULL DEFAULT '',      -- whose, as the router sees it
    state       TEXT    NOT NULL,                 -- waiting, applying, done, refused
    problem     TEXT    NOT NULL DEFAULT '',
    made_by     TEXT    NOT NULL DEFAULT '',      -- who asked, on the asking panel
    decided_by  TEXT    NOT NULL DEFAULT '',
    made_at     INTEGER NOT NULL,
    decided_at  INTEGER NOT NULL DEFAULT 0,
    token       TEXT    NOT NULL DEFAULT '',      -- the change made, while it waits to be kept
    closed      INTEGER NOT NULL DEFAULT 0,       -- put away on the Fleet page
    PRIMARY KEY (id, direction)
);
