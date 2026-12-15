-- Each line of the Activity card opens what it is about (1.120.0; the
-- operator's answer of 2 October): an audit entry ("audit/123"), a page
-- ("m/net", "panels"). Empty: the panel works it out from the kind.
ALTER TABLE activity ADD COLUMN link TEXT NOT NULL DEFAULT '';
