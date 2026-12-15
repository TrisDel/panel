-- A phone's address for push notifications (1.214.0): the Expo push token
-- the panel app gets from iOS through Expo, "" while it has none. Kept as
-- it is (it is an address, not a secret that lets anyone in); cleared when
-- Expo says the app is gone from the phone, and with the phone.
ALTER TABLE phones ADD COLUMN push_token TEXT NOT NULL DEFAULT '';
