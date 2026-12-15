-- Home's Activity card (1.100.0; design/appliances.md, decisions 41-43):
-- what happened, a line each -- a device seen for the first time, a cable
-- out, the way out lost, a sign-in, a change kept or undone, a VPN device
-- connecting.
--
-- Kept seven days (decision 42), pruned by panel-api. Not the audit trail,
-- which is append-only and kept for good: this is a feed for a person
-- passing Home, written by the panel from several sources, some of which
-- (the kernel's) have no audit record at all.
--
-- `dedupe` names a moment that may be offered twice -- the broker's
-- settlements are read again from the start after panel-api restarts -- so
-- the second offer is ignored. Empty for moments that come once.
CREATE TABLE activity (
    id      INTEGER PRIMARY KEY AUTOINCREMENT,
    ts      INTEGER NOT NULL,
    source  TEXT NOT NULL,          -- "net", "vpn", "core", "broker"
    kind    TEXT NOT NULL,          -- "device", "link", "address", "route", "signin", "change", "peer"
    level   TEXT NOT NULL,          -- "good", "warn", "bad"
    text    TEXT NOT NULL,
    detail  TEXT NOT NULL DEFAULT '',
    dedupe  TEXT
);
CREATE UNIQUE INDEX activity_dedupe ON activity(dedupe) WHERE dedupe IS NOT NULL;
CREATE INDEX activity_ts ON activity(ts);
