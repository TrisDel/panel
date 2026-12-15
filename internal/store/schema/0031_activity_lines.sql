-- What a firewall change added and took away (1.199.6), for the Activity
-- page: a JSON list of lines, "+ ..." and "- ...", the broker's own
-- (Settlement.Changes). Empty for every other moment.
ALTER TABLE activity ADD COLUMN lines TEXT NOT NULL DEFAULT '';
