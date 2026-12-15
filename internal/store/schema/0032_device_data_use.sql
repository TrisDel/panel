-- Data use per device (1.206.0): what each device downloaded and uploaded
-- through the router, by its hardware address, a row a day (the machine's
-- local date, YYYY-MM-DD). A month is the sum of its days. Thirteen months
-- are kept.
CREATE TABLE device_data_use (
	day  TEXT NOT NULL,
	mac  TEXT NOT NULL,
	down INTEGER NOT NULL DEFAULT 0,
	up   INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (day, mac)
);
