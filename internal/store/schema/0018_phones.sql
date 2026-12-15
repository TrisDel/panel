-- Phones (1.130.0; design/appliances.md, decisions 169-174).
--
-- A phone signed in to with an account is paired by it: it is given a
-- token of its own, once, and keeps it in its keychain. The token is
-- swapped for an ordinary session whenever the app needs one, so the
-- rest of the panel sees a session like any other. Only a fingerprint
-- of the token is kept, as for sessions: a copy of this database is not
-- a drawer of phones.
--
-- Kept on this panel, not shared with the panels it shares accounts
-- with: a phone is paired with the panel it signed in to, and reaches
-- the others through it.
CREATE TABLE phones (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       TEXT    NOT NULL,
    token_fp   TEXT    NOT NULL UNIQUE,
    created_at INTEGER NOT NULL,
    last_seen  INTEGER NOT NULL,
    last_addr  TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX phones_user ON phones(user_id);

-- Which phone a session was made for, so revoking a phone ends its
-- sessions as well as its token. NULL for a browser's.
ALTER TABLE sessions ADD COLUMN phone_id INTEGER REFERENCES phones(id) ON DELETE CASCADE;
