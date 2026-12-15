-- A second, coarser traffic tier: five-minute buckets kept for thirty days.
--
-- net_traffic holds one-minute readings for 24 hours, which is right for
-- "what happened this afternoon" and wrong for a month -- 43,200 rows per
-- interface per month at that resolution, to draw a chart 600 pixels wide.
--
-- So the same approach RRD-style tools take: roll the fine tier up into a
-- coarse one as it ages, and keep each tier only as long as it is the best
-- answer for its range.
--
--     net_traffic       60s buckets    48 hours
--     net_traffic_5m     5m buckets    30 days
--
-- RATES, NOT COUNTERS, AND THIS IS THE DIFFERENCE FROM THE FINE TIER.
--
-- net_traffic stores cumulative counters and leaves the differencing to
-- whoever reads it, because a rate needs two points and a decision about
-- counter resets. That is the right call for raw readings.
--
-- A rollup cannot store counters: the average of five cumulative readings
-- is not a meaningful counter, and the bucket boundary is exactly where a
-- reset would hide. The rollup differences the readings it consumes --
-- where it can see both sides of every gap -- and stores the resulting
-- BYTES PER SECOND. By then the decision has been made once, with the
-- fine data still present to make it correctly.
--
-- Averages rather than peaks, with the peak kept beside them: a five-minute
-- average hides a ten-second burst entirely, and on a month view the burst
-- is often the thing somebody is looking for.
CREATE TABLE net_traffic_5m (
    id        INTEGER PRIMARY KEY,
    -- The bucket's START, floored to a five-minute boundary, so the same
    -- reading always lands in the same bucket no matter when the rollup runs.
    ts        INTEGER NOT NULL,
    interface TEXT    NOT NULL,
    -- Bytes per second, averaged across the bucket.
    in_avg    REAL    NOT NULL,
    out_avg   REAL    NOT NULL,
    -- Bytes per second at the busiest moment in the bucket.
    in_peak   REAL    NOT NULL,
    out_peak  REAL    NOT NULL
);

-- One bucket per interface per five minutes. A UNIQUE index rather than a
-- check in the code: the rollup can then INSERT OR REPLACE and re-running it
-- over a range it has already covered is harmless, which is what makes it
-- safe to run on a ticker that may fire twice after a clock change.
CREATE UNIQUE INDEX net_traffic_5m_iface_ts ON net_traffic_5m(interface, ts);
