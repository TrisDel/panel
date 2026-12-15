-- Whether a device follows its person's rules (1.216.0; the operator, 29
-- November 2026: Aiden's phone "would just switch to 5G"). A row is an
-- answer: free = 1, never limited with its person -- their bedtime, their
-- daily time (nor counted in it) and their pause leave it alone; free = 0,
-- limited with them. No row: limited, and a phone is asked about once.
-- By hardware address, as device_owner is, and kept when the device is
-- given to somebody else: a phone with mobile data still has it.
CREATE TABLE device_rules (
    mac    TEXT    PRIMARY KEY,
    free   INTEGER NOT NULL,
    set_by TEXT    NOT NULL DEFAULT '',
    set_at INTEGER NOT NULL
);

-- The room a device nobody owns is in (1.216.0): "Living room", "Home
-- office". Only a heading on the devices list; no rules of its own.
CREATE TABLE device_rooms (
    mac    TEXT    PRIMARY KEY,
    room   TEXT    NOT NULL,
    set_by TEXT    NOT NULL DEFAULT '',
    set_at INTEGER NOT NULL
);
