-- The internet's outages (1.190.0; design/appliances.md, decision 378):
-- each stretch of a minute or more in which neither public address answered
-- the line's echoes. Kept a year: what somebody shows their provider.
--
-- start_ts is unique: panel-api reads the last few minutes of rounds again
-- when it starts, and an outage found twice is one outage.
CREATE TABLE internet_outages (
    id            INTEGER PRIMARY KEY,
    start_ts      INTEGER NOT NULL UNIQUE,
    end_ts        INTEGER NOT NULL,
    rounds        INTEGER NOT NULL,
    gateway_asked INTEGER NOT NULL,
    gateway_up    INTEGER NOT NULL,
    -- 1: the watching stopped before the internet came back; end_ts is the last round that saw it down.
    cut           INTEGER NOT NULL DEFAULT 0
);
