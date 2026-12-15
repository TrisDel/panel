-- Backups to the NAS (1.183.0; design/appliances.md, decisions 366-369):
-- on the panel that sends them, when the last one was kept there, and what
-- it held (a digest of its contents, the time it was taken left out), so a
-- night with nothing changed sends nothing.
ALTER TABLE fleet_requests ADD COLUMN last_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE fleet_requests ADD COLUMN digest  TEXT    NOT NULL DEFAULT '';
