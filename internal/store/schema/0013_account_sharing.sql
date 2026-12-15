-- Sharing accounts between paired panels (1.113.0; design/appliances.md,
-- decisions 81-88).
--
-- A pairing is "see" or "accounts" (decision 81). Every account and role
-- carries the version of its last change -- when, in milliseconds, and on
-- which panel (its fingerprint) -- and the version it replaced, so a
-- change made without having seen another can be told from one made
-- after it (decision 85). Zero is "never changed since this was added":
-- older than any change. A deleted account leaves a tombstone with the
-- version of its deletion (decision 84), so the deletion travels and an
-- old copy elsewhere does not bring it back.
--
-- ssh_keys is an administrator's keys, as the broker keeps them (a JSON
-- list of authorized_keys lines); NULL until read or set, so an account
-- whose keys were never read here does not send "none".
ALTER TABLE fleet_peers ADD COLUMN share TEXT NOT NULL DEFAULT 'see';

-- A code is for one thing: pairing ("pair"), or sharing accounts with one
-- panel already paired ("share:<its fingerprint>"). A code shown to pair
-- a new panel must not let one that only sees raise itself to sharing.
ALTER TABLE fleet_codes ADD COLUMN purpose TEXT NOT NULL DEFAULT 'pair';

ALTER TABLE users ADD COLUMN ver_at  INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN ver_by  TEXT    NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN base_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN base_by TEXT    NOT NULL DEFAULT '';
ALTER TABLE users ADD COLUMN ssh_keys TEXT;

ALTER TABLE roles ADD COLUMN ver_at  INTEGER NOT NULL DEFAULT 0;
ALTER TABLE roles ADD COLUMN ver_by  TEXT    NOT NULL DEFAULT '';
ALTER TABLE roles ADD COLUMN base_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE roles ADD COLUMN base_by TEXT    NOT NULL DEFAULT '';

CREATE TABLE account_tombstones (
    username TEXT PRIMARY KEY,
    ver_at   INTEGER NOT NULL,
    ver_by   TEXT    NOT NULL,
    base_at  INTEGER NOT NULL DEFAULT 0,
    base_by  TEXT    NOT NULL DEFAULT ''
);
