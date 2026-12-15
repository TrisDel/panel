-- Sign-ins from outside, and codes used once (1.153.0; design/appliances.md,
-- decisions 248-249).
--
-- Failures from outside -- through the relay -- are counted and locked
-- apart from those at home, so somebody on the internet who fails five
-- times locks the account for the internet only, never for its owner at
-- home (248).
ALTER TABLE users ADD COLUMN outside_failed_logins INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN outside_locked_until INTEGER NOT NULL DEFAULT 0;
-- The time step of the last code accepted: a code is good once (249).
ALTER TABLE users ADD COLUMN totp_last_step INTEGER NOT NULL DEFAULT 0;
