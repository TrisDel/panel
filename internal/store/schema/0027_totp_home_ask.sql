-- A second factor asked at home too, per account (1.187.0; design/appliances.md,
-- decision 376).
--
-- A second factor is needed only from outside, through the relay (decision 247):
-- an account signs in from home with its password alone, unless this is set.
-- From outside the code is always asked (decision 244), whatever this says.
ALTER TABLE users ADD COLUMN totp_home_ask INTEGER NOT NULL DEFAULT 0;
