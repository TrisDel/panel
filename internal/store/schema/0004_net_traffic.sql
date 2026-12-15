-- Traffic history, for the dashboard's WAN throughput chart.
--
-- Written by panel-api's own housekeeping ticker, not by any module: net's
-- daemon is deliberately read-only (see internal/broker/server/net_verbs.go),
-- and the broker itself holds no database handle at all today. The api tier
-- already owns this database and already polls a module on its own schedule
-- (see Housekeeping's modules ticker), so it is also the tier that samples
-- net's counters and writes them here -- one more chore beside the ones it
-- already does, not a new kind of process getting write access to anything.
--
-- Cumulative counters are stored, not a computed rate: a rate needs two
-- points and a choice about what to do when a counter resets (an interface
-- flap, a reboot), and storing the raw reading leaves that choice to
-- whoever reads history back rather than baking one assumption into what
-- gets written forever.
CREATE TABLE net_traffic (
    id        INTEGER PRIMARY KEY,
    ts        INTEGER NOT NULL,
    interface TEXT    NOT NULL,
    bytes_in  INTEGER NOT NULL,
    bytes_out INTEGER NOT NULL
);
-- The one query this table exists for: an interface's readings in order,
-- newest first for pruning and oldest first for charting.
CREATE INDEX net_traffic_iface_ts ON net_traffic(interface, ts);
