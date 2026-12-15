-- Whether a second factor proved a session or a phone (1.151.1;
-- design/appliances.md, decision 244): from outside, through the relay,
-- only those are let in. 0 for everything made before this: such a
-- session still works at home, and from outside is asked to sign in
-- again.
ALTER TABLE sessions ADD COLUMN second_factor INTEGER NOT NULL DEFAULT 0;
ALTER TABLE phones ADD COLUMN second_factor INTEGER NOT NULL DEFAULT 0;
