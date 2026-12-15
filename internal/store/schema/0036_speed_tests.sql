-- Wi-Fi speed tests (1.220.0; the operator, 2 December 2026: "I mean
-- from wifi client to panel on speedtest"): between one device and this
-- panel, never the internet, with where the device was at that moment --
-- its access point (or the panel's own Wi-Fi, or a cable), network, band
-- and signal -- so rooms can be compared. The device's name is kept as it
-- was called then. The last 100 are kept.
CREATE TABLE speed_tests (
    id        INTEGER PRIMARY KEY AUTOINCREMENT,
    at        INTEGER NOT NULL,
    mac       TEXT    NOT NULL DEFAULT '',
    device    TEXT    NOT NULL DEFAULT '',
    via       TEXT    NOT NULL DEFAULT '',
    network   TEXT    NOT NULL DEFAULT '',
    band      TEXT    NOT NULL DEFAULT '',
    signal    INTEGER NOT NULL DEFAULT 0,
    cable     INTEGER NOT NULL DEFAULT 0,
    down_kbit INTEGER NOT NULL,
    up_kbit   INTEGER NOT NULL,
    ping_ms   INTEGER NOT NULL DEFAULT 0,
    app       INTEGER NOT NULL DEFAULT 0,
    by_user   TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX speed_tests_mac ON speed_tests (mac);
