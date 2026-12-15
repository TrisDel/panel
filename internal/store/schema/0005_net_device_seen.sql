-- Device last-seen, for the clients page.
--
-- The kernel's neighbour table is the panel's only source of presence, and
-- it forgets: an entry expires and is evicted once a device stops
-- answering, so a laptop asleep for an hour vanishes from /clients
-- entirely. "Not in the kernel's table right now" is a narrower claim than
-- "not on the network", and without somewhere to write it down the panel
-- cannot tell the difference between a device that just left and one that
-- was never here.
--
-- This is one row per device, updated in place -- not an append-only log
-- like net_traffic. The question it answers is "when did the panel last
-- see this MAC", which has exactly one current answer per device, so
-- there is no history to accumulate and no retention window to prune
-- against. A device seen once and never again keeps its row, which is the
-- point: that row is the entire reason the page can say "last seen
-- yesterday" instead of showing nothing.
--
-- Written by panel-api, not by the net module, for the reason
-- 0004_net_traffic.sql already records: net is deliberately read-only and
-- the broker holds no database handle. panel-api already owns this
-- database and already polls modules on its own schedule.
--
-- Keyed on the hardware address, matching linuxnetinfo.Client -- see that
-- type's doc comment for why a device is its MAC and not its IP, and for
-- the known limit (two hosts sharing a MAC read as one device).
CREATE TABLE net_device_seen (
    mac       TEXT PRIMARY KEY,
    first_ts  INTEGER NOT NULL,
    last_ts   INTEGER NOT NULL,
    -- The most recent address and interface the device answered on, so a
    -- device absent from the neighbour table can still be shown with the
    -- address it last held rather than as a bare MAC. Not a history: it is
    -- overwritten each time the device is seen.
    last_addr TEXT NOT NULL DEFAULT '',
    last_iface TEXT NOT NULL DEFAULT ''
);
-- The one query beyond the primary-key lookup: listing devices by
-- recency, which is the order a clients page wants.
CREATE INDEX net_device_seen_last ON net_device_seen(last_ts DESC);
