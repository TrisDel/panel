-- The panels this one is paired with, and the codes that pair them
-- (1.101.0; design/appliances.md, "The fleet" and decisions 32-35, 44-47).
--
-- A peer is its key: the fingerprint is the SHA-256 of its public key, and
-- the certificate is kept whole, since it is what every later connection is
-- checked against. Pairing is both ways (decision 44) and "see" only until
-- step 5, so there is no scope column yet: a row is a device this one sees
-- and that sees it.
--
-- Its name, address, version and last facts are what it said last; the
-- address is also corrected from what it announces on the network, since
-- a lease can change it.
CREATE TABLE fleet_peers (
    fingerprint TEXT PRIMARY KEY,
    cert        BLOB    NOT NULL,
    name        TEXT    NOT NULL DEFAULT '',
    address     TEXT    NOT NULL DEFAULT '',   -- host:port
    paired_at   INTEGER NOT NULL,
    paired_by   TEXT    NOT NULL DEFAULT '',
    last_seen   INTEGER NOT NULL DEFAULT 0,    -- last answer, Unix seconds
    facts       TEXT    NOT NULL DEFAULT '',   -- its last facts, JSON
    facts_at    INTEGER NOT NULL DEFAULT 0
);

-- A code shown on this panel, waiting to be typed on another (decision 33):
-- valid ten minutes, used once, spent after twenty wrong proofs in all --
-- and panel-api allows each address three, so one device on the network
-- cannot spend it for everybody. Kept here
-- rather than in panel-api's memory so `panelctl pair code` can make one
-- (decision 46).
CREATE TABLE fleet_codes (
    code      TEXT PRIMARY KEY,
    expires   INTEGER NOT NULL,                -- Unix seconds
    tries     INTEGER NOT NULL DEFAULT 20,
    made_by   TEXT    NOT NULL DEFAULT ''
);

-- Reading the Panels page: the roles that read the machine. Pairing and
-- revoking (core.fleet.pair) are an administrator's, who holds '**'.
INSERT INTO role_grants (role_id, pattern)
SELECT id, 'core.fleet.read' FROM roles WHERE name IN ('operator', 'auditor');
