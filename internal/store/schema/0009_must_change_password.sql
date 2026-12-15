-- An account that must choose a new password before it may do anything
-- else (1.92.2).
--
-- Set for an account whose password is still the one the live image
-- publishes (`panel`): by panel-api at every start, and by `panelctl
-- install` for the live image's own password. Cleared by setting any new
-- password. While set, a session can read who it is, sign out, and change
-- its password, and nothing more.
ALTER TABLE users ADD COLUMN must_change_pw INTEGER NOT NULL DEFAULT 0;
