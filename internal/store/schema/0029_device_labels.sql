-- A device's name and kind as somebody gave them (1.197.0; design/
-- appliances.md, decision 390): "Anna's iPhone", a phone -- in place of
-- what the device calls itself and what the panel guesses it is. By its
-- hardware address, as device_owner is. Kept on this panel: its devices
-- are this network's.
CREATE TABLE device_labels (
    mac    TEXT    PRIMARY KEY,
    name   TEXT    NOT NULL DEFAULT '',
    kind   TEXT    NOT NULL DEFAULT '',
    set_by TEXT    NOT NULL DEFAULT '',
    set_at INTEGER NOT NULL
);
