-- Where a device belongs, as somebody sorted it (1.199.0; design/
-- appliances.md, decisions 401-405): home (trusted), isolated (a thing:
-- the internet and nothing of the home's), guest (a visitor's) or blocked.
-- A device with no row, and nobody it belongs to, is new: grey on the
-- Network page, under "New -- needs a look", until somebody says.
CREATE TABLE device_places (
    mac    TEXT    PRIMARY KEY,
    place  TEXT    NOT NULL,
    set_by TEXT    NOT NULL DEFAULT '',
    set_at INTEGER NOT NULL
);

-- A panel upgraded to this knew its devices already: they are home's, as
-- they were, set by nobody. A new panel's table is empty here, and each
-- device it finds is new.
INSERT INTO device_places (mac, place, set_by, set_at)
    SELECT mac, 'home', '', first_ts FROM net_device_seen;
