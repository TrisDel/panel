-- A share from the NAS, asked for (1.182.0; design/appliances.md, decisions
-- 362-365): what the asking panel needs besides an address request's.
--
-- write:   whether it asked to write as well as read.
-- account: the share-only account the NAS gives it, the same each time.
-- secret:  on the asking panel, that account's password, to mount with;
--          on the NAS, only its NT hash -- the password never travels.
-- mount:   on the asking panel, where the share is mounted, once it is.
ALTER TABLE fleet_requests ADD COLUMN write   INTEGER NOT NULL DEFAULT 0;
ALTER TABLE fleet_requests ADD COLUMN account TEXT    NOT NULL DEFAULT '';
ALTER TABLE fleet_requests ADD COLUMN secret  TEXT    NOT NULL DEFAULT '';
ALTER TABLE fleet_requests ADD COLUMN mount   TEXT    NOT NULL DEFAULT '';
